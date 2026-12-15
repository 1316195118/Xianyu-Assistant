package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
)

// refGroupCandidates 是联单候选的**参考实现**：保留最早那份「整店读进来、
// 全部打分、sort.SliceStable 全量排序后截断」的写法。
//
// 它的唯一用途是给优化后的流式/下推实现做差分对照。一旦两者输出不一致，
// 就说明优化改变了语义（候选少了、顺序变了、买卖侧过滤错了），
// 而这类回归在界面上表现为「想选的那条搜不出来」，很难靠手点发现。
func refGroupCandidates(shop int64, q, similar, side string, limit int) []candidateRow {
	grouped := map[int64]bool{}
	if sr, e := db.Query(`SELECT DISTINCT gi.item_id FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id WHERE g.shop_id=?`, shop); e == nil {
		for sr.Next() {
			var iid int64
			if sr.Scan(&iid) == nil {
				grouped[iid] = true
			}
		}
		sr.Close()
	}
	rows, err := db.Query(`SELECT `+itemCols+` FROM items WHERE shop_id=? ORDER BY
        COALESCE(NULLIF(sell_time,''), NULLIF(buy_time,''), '') DESC, id DESC`, shop)
	if err != nil {
		return nil
	}
	defer rows.Close()

	out := []candidateRow{}
	nq := normProduct(similar)
	qlow := strings.ToLower(q)
	for rows.Next() {
		it, e := scanItem(rows)
		if e != nil {
			continue
		}
		if it.DiscardedAt != "" || grouped[it.ID] {
			continue
		}
		role := "sell"
		if it.Kind == "purchase" {
			role = "buy"
		} else if it.Kind == "standalone" {
			role = "both"
		}
		if side == "buy" && role == "sell" {
			continue
		}
		if side == "sell" && role == "buy" {
			continue
		}
		score := 0.0
		reason := ""
		if q != "" {
			hay := strings.ToLower(strings.Join([]string{it.Product, it.BuyOrderNo, it.SellOrderNo,
				it.BuyCounterparty, it.SellCounterparty, it.Note}, " "))
			if strings.Contains(hay, qlow) {
				score = 100
				reason = "搜索命中"
			} else {
				continue
			}
		} else if similar != "" {
			np := itemProductNorm(it)
			if np == nq && nq != "" {
				score = 100
				reason = "同名"
			} else {
				score = similarity(nq, np) * 100
				if score < 55 {
					continue
				}
				reason = "相似推荐"
			}
		} else {
			score = 50
			reason = "最近录入"
		}
		out = append(out, candidateRow{it, round2(score), reason})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// callCandidates 实际调用 HTTP handler，返回解析好的候选列表。
func callCandidates(t *testing.T, path string) []candidateRow {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	w := httptest.NewRecorder()
	handleGroupCandidates(w, req)
	if w.Code != 200 {
		t.Fatalf("%s 返回 %d %s", path, w.Code, w.Body.String())
	}
	var body struct {
		Items []candidateRow `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s 响应解析失败: %v %s", path, err, w.Body.String())
	}
	return body.Items
}

// sameCandidates 逐条比较两份候选：id、得分、原因、顺序都必须一致。
func sameCandidates(ref, got []candidateRow) (string, bool) {
	if len(ref) != len(got) {
		return "候选条数不同", false
	}
	for i := range ref {
		a, b := ref[i], got[i]
		if a.Item.ID != b.Item.ID {
			return "第 " + itoa(int64(i)) + " 条记录不同", false
		}
		if a.Score != b.Score {
			return "第 " + itoa(int64(i)) + " 条得分不同", false
		}
		if a.Reason != b.Reason {
			return "第 " + itoa(int64(i)) + " 条原因不同", false
		}
	}
	return "", true
}

// seedCandidateCorpus 造一批刻意刁难的候选数据：
//   - 各种 kind（纯买、纯卖、带 parent 的卖单、两侧都填、两侧都空）
//   - 已弃单、已进联单的记录（必须被排除）
//   - 同名不同写法、长短差异极大的商品名（打相似度剪枝的边界）
//   - 大小写混合的订单号和昵称（打 LIKE / lower 的边界）
//   - 同一秒的多条记录（打稳定排序的同分次序）
func seedCandidateCorpus(t *testing.T) {
	t.Helper()
	when := "2026-06-01 09:00:00"
	type spec struct {
		product string
		parent  int64
		buy     bool
		sell    bool
		note    string
		src     string
	}
	specs := []spec{
		{"iPhone 15 Pro 256G", 0, true, false, "", ""},
		{"iphone 15 pro 256g", 0, true, false, "", ""},      // 大小写不同
		{"iPhone 15 Pro 256G 国行 全套", 0, true, false, "", ""},
		{"iPhone 15 Pro 256G（国行）", 0, true, false, "", ""},
		{"iPhone 15 Pro", 0, true, false, "", ""},
		{"MacBook Air M3", 0, true, false, "", ""},
		{"MacBook Air M3 13寸 8G+256G", 0, true, false, "", ""},
		{"iPad Air 5", 0, true, false, "买家急要", ""},
		{"iPad Air 5", 0, true, false, "备注 ABCDEF", ""},
		{"华为 Mate 60 Pro", 0, true, false, "", ""},
		{"华为 Mate 60 Pro+", 0, true, false, "", ""},
		{"小米手环", 0, true, false, "", ""},
		{"小米手环 8 NFC", 0, true, false, "", ""},
		{"随机长名字商品" + strings.Repeat("超长描述", 20), 0, true, false, "", ""},
		{"短", 0, true, false, "", ""},
		{"A", 0, true, false, "", ""},
		{"纯卖单 无成本", 0, false, true, "", ""},
		{"纯卖单 无成本", 0, false, true, "", ""},
		{"两侧都填 完整记录", 0, true, true, "", ""},
		{"两侧都空", 0, false, false, "", ""},
	}
	for _, sp := range specs {
		it := &Item{Product: sp.product, Note: sp.note, Source: sp.src}
		if sp.buy {
			it.BuyPrice = 100
			it.BuyOrderNo = "BUY-ORDER-ABC"
			it.BuyCounterparty = "卖家Nick"
			it.BuyTime = when
		}
		if sp.sell {
			it.SellPrice = 200
			it.SellNet = 198
			it.SellOrderNo = "SELL-order-xyz"
			it.SellCounterparty = "买家ABC"
			it.SellTime = when
		}
		if _, err := insertItem(it, defaultShopID, nowStr()); err != nil {
			t.Fatalf("插入候选 %q: %v", sp.product, err)
		}
	}
	// 带 parent 的卖单（Kind=sale，side=buy 时必须被排除）
	parent := insertShopItem(t, defaultShopID, "带父单的商品")
	if _, err := insertItem(&Item{
		Product: "带父单的商品", ParentID: parent, Quantity: 1,
		SellPrice: 300, SellNet: 297, SellTime: when,
	}, defaultShopID, nowStr()); err != nil {
		t.Fatalf("插入子卖单: %v", err)
	}
	// 一条已弃单：任何查询都不该出现
	discardedID, err := insertItem(&Item{
		Product: "iPhone 15 Pro 256G 弃单", BuyPrice: 1, BuyOrderNo: "D",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatalf("插入弃单: %v", err)
	}
	if _, err := db.Exec("UPDATE items SET discarded_at=? WHERE id=?", when, discardedID); err != nil {
		t.Fatalf("标记弃单: %v", err)
	}
	// 一条已进联单：任何查询都不该出现
	inGroup := insertShopItem(t, defaultShopID, "iPhone 15 Pro 256G 已在联单")
	w := doExtrasReq(newCandidateEnv(t), "POST", "/api/groups", map[string]interface{}{
		"title": "候选排除联单", "item_ids": []int64{inGroup},
	}, sessionCookieFor("admin", defaultShopID))
	if w.Code != 200 {
		t.Logf("建联单用于排除测试失败（不影响主断言）: %d %s", w.Code, w.Body.String())
	}
}

// newCandidateEnv 复用一个独立测试库，避免和外部 setup 冲突。
func newCandidateEnv(t *testing.T) http.Handler {
	t.Helper()
	// newExtrasEnv 已经建库并注册路由；重复调用会重开库，因此这里直接用全局 db。
	mux := http.NewServeMux()
	registerAPI(mux)
	return mux
}

// TestGroupCandidatesDifferential 优化的等价性证明：
// 对同一份数据、同一组参数，新实现必须和参考实现返回**完全一致**的候选
// （条数、顺序、记录、得分、原因全部相同）。
func TestGroupCandidatesDifferential(t *testing.T) {
	newExtrasEnv(t)
	seedCandidateCorpus(t)

	cases := []struct{ q, similar, side string }{
		{"", "", ""},                      // 空搜索：最近录入
		{"", "", "buy"},                    // 只要买进侧
		{"", "", "sell"},                   // 只要卖出侧
		{"iphone", "", ""},                 // ASCII 大小写
		{"IPHONE", "", ""},                 // 大写关键词
		{"iPhone 15", "", ""},              // 带空格
		{"苹果", "", ""},                     // 无命中
		{"BUY-ORDER-ABC", "", ""},          // 订单号
		{"buy-order-abc", "", ""},          // 订单号小写
		{"SELL-order-xyz", "", ""},         // 卖出订单号（大小写混合）
		{"卖家Nick", "", ""},                 // 卖家昵称
		{"买家abc", "", ""},                  // 买家昵称（大小写）
		{"备注 ABCD", "", ""},                // 备注
		{"Mate 60", "", ""},                // 中文+数字
		{"iphone", "", "buy"},              // 关键词 + 买卖侧
		{"iphone", "", "sell"},
		{"", "iPhone 15 Pro 256G", ""},     // 相似：含同名
		{"", "iPhone 15 Pro 256G", "buy"},  // 相似 + 侧过滤
		{"", "MacBook Air M3", ""},         // 相似：长短混杂
		{"", "小米手环", ""},                   // 相似：短名
		{"", "短", ""},                       // 相似：极短名（长度剪枝边界）
		{"", "A", ""},                      // 相似：单字符
		{"", "完全不存在的东西", ""},              // 相似：无命中
		{"", "华为 Mate 60 Pro+", ""},        // 相似：几乎同名
	}

	for _, c := range cases {
		c := c
		name := "q=" + c.q + "|similar=" + c.similar + "|side=" + c.side
		t.Run(name, func(t *testing.T) {
			ref := refGroupCandidates(defaultShopID, c.q, c.similar, c.side, 60)
			params := url.Values{}
			if c.q != "" {
				params.Set("q", c.q)
			}
			if c.similar != "" {
				params.Set("similar", c.similar)
			}
			if c.side != "" {
				params.Set("side", c.side)
			}
			path := "/api/groups/candidates"
			if len(params) > 0 {
				path += "?" + params.Encode()
			}
			got := callCandidates(t, path)
			if msg, ok := sameCandidates(ref, got); !ok {
				// 打印双方 id 便于定位
				refIDs := make([]int64, len(ref))
				gotIDs := make([]int64, len(got))
				for i := range ref {
					refIDs[i] = ref[i].Item.ID
				}
				for i := range got {
					gotIDs[i] = got[i].Item.ID
				}
				t.Fatalf("%s：参考 %v / 实际 %v", msg, refIDs, gotIDs)
			}
		})
	}
}

// TestGroupCandidatesRespectsLimit 候选上限不变量：
// 候选充足时必须返回正好 60 条，且是最新的那 60 条（顺序与整店排序一致）。
func TestGroupCandidatesRespectsLimit(t *testing.T) {
	newExtrasEnv(t)
	for i := 0; i < 150; i++ {
		if _, err := insertItem(&Item{
			Product: "限量候选 " + itoa(int64(i)), BuyPrice: 10,
			BuyOrderNo: "LIM-" + itoa(int64(i)),
			BuyTime:    "2026-06-0" + itoa(int64(i%9+1)) + " 10:00:00",
		}, defaultShopID, nowStr()); err != nil {
			t.Fatalf("插入: %v", err)
		}
	}
	got := callCandidates(t, "/api/groups/candidates")
	if len(got) != 60 {
		t.Fatalf("候选应正好 60 条，实际 %d", len(got))
	}
	// 未传 q/similar 时得分恒为 50、原因是「最近录入」
	for i, c := range got {
		if c.Score != 50 || c.Reason != "最近录入" {
			t.Fatalf("第 %d 条得分/原因异常: %v %q", i, c.Score, c.Reason)
		}
	}
	// 与参考实现一致
	ref := refGroupCandidates(defaultShopID, "", "", "", 60)
	if msg, ok := sameCandidates(ref, got); !ok {
		t.Fatalf("限量场景与参考实现不一致：%s", msg)
	}
}

// TestGroupCandidatesNeverLeakDiscardedOrGrouped 候选池的隐式不变量：
// 弃单和已进联单的记录永远不能出现在任何查询形态里（否则成本会被重复计入）。
func TestGroupCandidatesNeverLeakDiscardedOrGrouped(t *testing.T) {
	h := newExtrasEnv(t)
	setShopPassword(t, defaultShopID, "shop-pass")
	cookie := sessionCookieFor("admin", defaultShopID)

	// insertItem 不写 discarded_at（弃单要通过专门接口），这里直接落库置位。
	discarded, err := insertItem(&Item{
		Product: "应被排除的弃单", BuyPrice: 50, BuyOrderNo: "EX-1",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatalf("插入弃单: %v", err)
	}
	if _, err := db.Exec("UPDATE items SET discarded_at=? WHERE id=?", nowStr(), discarded); err != nil {
		t.Fatalf("标记弃单: %v", err)
	}
	grouped := insertShopItem(t, defaultShopID, "应被排除的联单成员")
	if w := doExtrasReq(h, "POST", "/api/groups", map[string]interface{}{
		"title": "排除联单", "item_ids": []int64{grouped},
	}, cookie); w.Code != 200 {
		t.Fatalf("建联单失败: %d %s", w.Code, w.Body.String())
	}

	paths := []string{
		"/api/groups/candidates",
		"/api/groups/candidates?side=buy",
		"/api/groups/candidates?q=" + url.QueryEscape("应被排除"),
		"/api/groups/candidates?similar=" + url.QueryEscape("应被排除的弃单"),
	}
	for _, p := range paths {
		for _, c := range callCandidates(t, p) {
			if c.Item.ID == discarded || c.Item.ID == grouped {
				t.Fatalf("%s 泄露了不该出现的记录 id=%d", p, c.Item.ID)
			}
		}
	}
}

// TestGroupCandidatesEmptyResultIsArray 空结果必须是数组而不是 null：
// 前端对 .items 直接做列表渲染，null 会让整块候选面板报错。
func TestGroupCandidatesEmptyResultIsArray(t *testing.T) {
	newExtrasEnv(t)
	req := httptest.NewRequest("GET", "/api/groups/candidates?q="+url.QueryEscape("绝对不存在的关键词zzz"), nil)
	w := httptest.NewRecorder()
	handleGroupCandidates(w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("空结果应序列化为 []，实际 %s", w.Body.String())
	}
}

// TestGroupCandidatesUsesItemIndex 锁定「候选资格」子查询的执行计划。
//
// 回归背景：一度把子查询写成 `NOT EXISTS (SELECT 1 FROM group_items gi
// JOIN link_groups g ...)`，SQLite 会从 link_groups 驱动，变成「每条候选
// 都扫一遍全店联单」，5000 组时相似搜索要 34 秒。改成按 item_id 探针后
// 2.4ms。这个测试用 EXPLAIN QUERY PLAN 直接断言索引名，防止再退化。
func TestGroupCandidatesUsesItemIndex(t *testing.T) {
	newExtrasEnv(t)
	where := candidateEligibleSQL("")
	sqlStr := `SELECT ` + itemCols + ` FROM items WHERE shop_id=? AND ` + where + ` LIMIT 1`
	rows, err := db.Query("EXPLAIN QUERY PLAN "+sqlStr, 1, 1)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var a, b, c int
		var detail string
		if e := rows.Scan(&a, &b, &c, &detail); e != nil {
			t.Fatalf("scan plan: %v", e)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("plan rows: %v", err)
	}
	plan := strings.Join(details, "\n")
	if !strings.Contains(plan, "idx_group_items_item") {
		t.Fatalf("候选资格子查询没有走 idx_group_items_item，执行计划退化为:\n%s", plan)
	}
	// 从 link_groups 驱动是那条慢路径的特征，出现即视为退化。
	if strings.Contains(plan, "SEARCH g USING COVERING INDEX idx_groups_shop") ||
		strings.Contains(plan, "SEARCH g USING INDEX idx_groups_shop") {
		t.Fatalf("候选资格子查询退化为按联单驱动，执行计划:\n%s", plan)
	}
}
