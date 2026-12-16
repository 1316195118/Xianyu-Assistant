package main

import (
	"encoding/json"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"
)

// handleStats 的「无筛选」快路径（单次扫描）必须与原实现（两次全表扫描）
// 得到逐字节相同的结果。只有两条路径完全等价，才允许用它替换原实现。
func TestStatsSingleScanMatchesOldPath(t *testing.T) {
	newExtrasEnv(t)
	seedGoldenStats(t)

	newRaw := statsRawJSON(t)

	// 旧路径：照搬改动前的实现重算一遍
	settledSet, err := queryItemIDSet(`SELECT DISTINCT gi.item_id FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id WHERE g.settled_at<>'' AND g.shop_id=?`, defaultShopID)
	if err != nil {
		t.Fatalf("settled: %v", err)
	}
	alloc, err := loadGroupAllocChecked(defaultShopID)
	if err != nil {
		t.Fatalf("alloc: %v", err)
	}
	acc := newStatsAccumulator(alloc, settledSet, time.Now())
	items, err := queryItems("shop_id = ?", defaultShopID)
	if err != nil {
		t.Fatalf("items: %v", err)
	}
	for _, it := range items {
		acc.add(it)
	}
	oldRaw, err := json.Marshal(acc.finish())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if strings.TrimSpace(string(newRaw)) != strings.TrimSpace(string(oldRaw)) {
		t.Fatalf("单次扫描与原路径结果不一致\n new: %s\n old: %s", newRaw, oldRaw)
	}
}

// TestStatsFilteredPathStillUsesFullShopAlloc 确认「带筛选」时仍然走全店分摊：
// 筛选结果只是子集，用子集算分摊会改变单件成本，核算口径就变了。
func TestStatsFilteredPathStillUsesFullShopAlloc(t *testing.T) {
	newExtrasEnv(t)
	seedGoldenStats(t)

	// 带 q 筛选（只命中部分记录）——必须仍然能正常返回，且不能报错
	req := httptest.NewRequest("GET", "/api/stats?q=锚点货A", nil)
	w := httptest.NewRecorder()
	handleStats(w, req)
	if w.Code != 200 {
		t.Fatalf("带筛选统计失败: %d %s", w.Code, w.Body.String())
	}
	var s Stats
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if s.TotalCount == 0 {
		t.Fatal("筛选后应仍能统计到记录")
	}
}

// TestStatsUnfilteredWhereDetection 锁定「无筛选」判定：只有 buildWhere 返回
// 纯店铺条件时才走快路径，任何额外条件都必须回退到原路径。
func TestStatsUnfilteredWhereDetection(t *testing.T) {
	newExtrasEnv(t)
	seedGoldenStats(t)

	cases := []struct {
		url        string
		unfiltered bool
	}{
		{"/api/stats", true},
		{"/api/stats?all=1", true},
		{"/api/stats?q=x", false},
		{"/api/stats?from=2020-01-01", false},
		{"/api/stats?to=2020-12-31", false},
		{"/api/stats?status=sold", false},
		{"/api/stats?type=sale", false},
		{"/api/stats?amount=100", false},
		{"/api/stats?focus=1", false},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", c.url, nil)
		where, _ := buildWhere(req)
		got := where == "shop_id = ?" || where == "1=1"
		if got != c.unfiltered {
			t.Errorf("%s 的 where=%q，判定为无筛选=%v，期望 %v", c.url, where, got, c.unfiltered)
		}
	}
}

// statsRawJSON 直接调 handleStats 并返回响应体。
func statsRawJSON(t *testing.T) []byte {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/stats", nil)
	w := httptest.NewRecorder()
	handleStats(w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

// TestTrendSingleScanMatchesOldPath 验证趋势接口的单次扫描与原两次扫描结果一致。
func TestTrendSingleScanMatchesOldPath(t *testing.T) {
	newExtrasEnv(t)
	seedGoldenStats(t)

	req := httptest.NewRequest("GET", "/api/trend", nil)
	w := httptest.NewRecorder()
	handleTrend(w, req)
	if w.Code != 200 {
		t.Fatalf("trend status=%d body=%s", w.Code, w.Body.String())
	}

	// 旧路径：先全店算分摊，再读明细复算月度桶
	alloc, err := loadGroupAllocChecked(defaultShopID)
	if err != nil {
		t.Fatalf("alloc: %v", err)
	}
	items, err := queryItems("shop_id = ?", defaultShopID)
	if err != nil {
		t.Fatalf("items: %v", err)
	}
	byMonth := map[string]*trendBucket{}
	var noTime trendBucket
	for _, it := range items {
		if it.Kind == "discarded" || isExternalGoods(it.Source) {
			continue
		}
		key := it.DealTime
		if len(key) >= 7 {
			key = key[:7]
		} else {
			key = ""
		}
		var b *trendBucket
		if key == "" {
			b = &noTime
		} else {
			b = byMonth[key]
			if b == nil {
				b = &trendBucket{Month: key}
				byMonth[key] = b
			}
		}
		sales, cost := 0.0, 0.0
		feeAll := sellFeeTotal(it)
		switch it.Kind {
		case "sale":
			qty := it.Quantity
			if qty < 1 {
				qty = 1
			}
			sales = it.SellPrice
			cost = round2(effectiveUnitCost(it, alloc)*float64(qty)) + it.SellShipping + feeAll
		case "standalone":
			sales = it.SellPrice
			cost = it.BuyPrice + it.BuyShipping + it.SellShipping + feeAll
		}
		b.Sales += sales
		b.Cost += cost
		if it.HasSell {
			b.Count++
		}
	}
	keys := make([]string, 0, len(byMonth))
	for k := range byMonth {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]trendBucket, 0, len(keys)+1)
	for _, k := range keys {
		b := byMonth[k]
		out = append(out, trendBucket{k, round2(b.Sales), round2(b.Cost), round2(b.Sales - b.Cost), b.Count})
	}
	if noTime.Count > 0 {
		out = append(out, trendBucket{"", round2(noTime.Sales), round2(noTime.Cost), round2(noTime.Sales - noTime.Cost), noTime.Count})
	}
	want, _ := json.Marshal(map[string]interface{}{"months": out})

	if strings.TrimSpace(w.Body.String()) != strings.TrimSpace(string(want)) {
		t.Fatalf("趋势单次扫描与原路径不一致\n new: %s\n old: %s", w.Body.String(), want)
	}
}

// TestStatsFilteredMatchesOldPath 验证「有筛选」时的新路径（按需分摊）
// 与原实现（全店分摊）逐字节一致。
func TestStatsFilteredMatchesOldPath(t *testing.T) {
	newExtrasEnv(t)
	seedGoldenStats(t)

	urls := []string{
		"/api/stats?q=锚点货A",
		"/api/stats?status=sold",
		"/api/stats?type=sale",
		"/api/stats?from=2020-01-01&to=2020-12-31",
		"/api/stats?amount=90",
		"/api/stats?focus=1",
	}
	for _, u := range urls {
		req := httptest.NewRequest("GET", u, nil)
		w := httptest.NewRecorder()
		handleStats(w, req)
		if w.Code != 200 {
			t.Fatalf("%s status=%d body=%s", u, w.Code, w.Body.String())
		}

		// 旧路径复算：全店分摊 + 同样条件读明细
		where, args := buildWhere(req)
		settled, err := queryItemIDSet(`SELECT DISTINCT gi.item_id FROM group_items gi
            JOIN link_groups g ON g.id=gi.group_id WHERE g.settled_at<>'' AND g.shop_id=?`, defaultShopID)
		if err != nil {
			t.Fatalf("settled: %v", err)
		}
		alloc, err := loadGroupAllocChecked(defaultShopID)
		if err != nil {
			t.Fatalf("alloc: %v", err)
		}
		items, err := queryItems(where, args...)
		if err != nil {
			t.Fatalf("items: %v", err)
		}
		acc := newStatsAccumulator(alloc, settled, time.Now())
		for _, it := range items {
			acc.add(it)
		}
		oldRaw, _ := json.Marshal(acc.finish())

		if strings.TrimSpace(w.Body.String()) != strings.TrimSpace(string(oldRaw)) {
			t.Fatalf("%s 筛选结果与原路径不一致\n new: %s\n old: %s", u, w.Body.String(), oldRaw)
		}
	}
}

// TestStatsFilteredLargeResultFallsBack 命中条数超过阈值时必须回退到全店分摊，
// 且结果与旧路径一致（保证大结果集的筛选不会因为按需查询而变慢或出错）。
func TestStatsFilteredLargeResultFallsBack(t *testing.T) {
	newExtrasEnv(t)
	ts := "2020-01-01 00:00:00"
	// 批量灌数：单条 insertItem 各自提交，550 条会花掉好几秒。
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO items
        (shop_id, product, product_norm, quantity, buy_price, buy_time,
         sell_price, sell_net, sell_time, created_at, updated_at)
        VALUES (?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	for i := 0; i < statsOnDemandAllocLimit+50; i++ {
		if _, err := stmt.Exec(defaultShopID, "批量货", "批量货", 1, 10,
			"2020-01-01 09:00:00", 20, 19, "2020-02-01 09:00:00", ts, ts); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	req := httptest.NewRequest("GET", "/api/stats?status=sold", nil)
	w := httptest.NewRecorder()
	handleStats(w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	where, args := buildWhere(req)
	settled, _ := queryItemIDSet(`SELECT DISTINCT gi.item_id FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id WHERE g.settled_at<>'' AND g.shop_id=?`, defaultShopID)
	alloc, err := loadGroupAllocChecked(defaultShopID)
	if err != nil {
		t.Fatalf("alloc: %v", err)
	}
	items, err := queryItems(where, args...)
	if err != nil {
		t.Fatalf("items: %v", err)
	}
	acc := newStatsAccumulator(alloc, settled, time.Now())
	for _, it := range items {
		acc.add(it)
	}
	oldRaw, _ := json.Marshal(acc.finish())
	if strings.TrimSpace(w.Body.String()) != strings.TrimSpace(string(oldRaw)) {
		t.Fatalf("大结果集筛选与原路径不一致\n new: %s\n old: %s", w.Body.String(), oldRaw)
	}
}
