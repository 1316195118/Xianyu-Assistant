package main

import (
	"encoding/json"
	"net/url"
	"testing"
)

// 月结快照的核心性质：
//  1. 快照一旦存下，后来补录历史单据也不会让它变（账已结，不许改）。
//  2. 变动解释的各分项之和必须严格等于总变化（否则解释是假的）。
//  3. 快照与实时实算在同一时点必须相等（口径不能分叉）。

func seedMonthData(t *testing.T, month string, sales []float64) {
	t.Helper()
	ts := month + "-10 10:00:00"
	for i, price := range sales {
		buyID, err := insertItem(&Item{
			Product: "月结货", BuyPrice: 100, BuyShipping: 5, Quantity: 1, BuyTime: ts,
		}, defaultShopID, ts)
		if err != nil {
			t.Fatalf("insert buy: %v", err)
		}
		if _, err := insertItem(&Item{
			Product: "月结货", ParentID: buyID, UnitCost: 105,
			SellPrice: price, SellNet: price - 10, SellFee: 10,
			Quantity: 1, SellTime: month + "-1" + string(rune('0'+i%9)) + " 12:00:00",
		}, defaultShopID, ts); err != nil {
			t.Fatalf("insert sale: %v", err)
		}
	}
}

func TestMonthlySnapshotSettleAndFreeze(t *testing.T) {
	h := newExtrasEnv(t)
	seedMonthData(t, "2026-03", []float64{300, 400})

	// 拍快照
	w := doExtrasReq(h, "POST", "/api/operations/monthly-snapshot", map[string]interface{}{
		"month": "2026-03", "note": "三月月结",
	})
	if w.Code != 200 {
		t.Fatalf("拍快照失败 status=%d body=%s", w.Code, w.Body.String())
	}
	var saved struct {
		OK       bool            `json:"ok"`
		Snapshot monthlySnapshot `json:"snapshot"`
	}
	json.Unmarshal(w.Body.Bytes(), &saved)
	if saved.Snapshot.Sales != 700 {
		t.Fatalf("销售额应为 700，实际 %v", saved.Snapshot.Sales)
	}
	if saved.Snapshot.SoldCount != 2 {
		t.Fatalf("成交单数应为 2，实际 %d", saved.Snapshot.SoldCount)
	}
	// 货品成本各 105，共 210；运费 0；手续费 20
	if saved.Snapshot.Goods != 210 {
		t.Fatalf("货品成本应为 210，实际 %v", saved.Snapshot.Goods)
	}
	if saved.Snapshot.Fee != 20 {
		t.Fatalf("手续费应为 20，实际 %v", saved.Snapshot.Fee)
	}
	wantProfit := round2(700 - 210 - 0 - 20)
	if saved.Snapshot.Profit != wantProfit {
		t.Fatalf("利润应为 %v，实际 %v", wantProfit, saved.Snapshot.Profit)
	}

	// 快照存下后，补录一笔三月的单据
	seedMonthData(t, "2026-03", []float64{1000})

	w = doExtrasReq(h, "GET", "/api/operations/monthly-snapshot?month=2026-03", nil)
	if w.Code != 200 {
		t.Fatalf("读快照失败 status=%d", w.Code)
	}
	var got struct {
		Month     string           `json:"month"`
		Snapshot  *monthlySnapshot `json:"snapshot"`
		Live      monthlySnapshot  `json:"live"`
		IsSettled bool             `json:"is_settled"`
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	if !got.IsSettled || got.Snapshot == nil {
		t.Fatalf("应显示为已结账: %s", w.Body.String())
	}
	// 关键断言：快照不能变
	if got.Snapshot.Sales != 700 || got.Snapshot.Profit != wantProfit {
		t.Fatalf("补录单据后快照被改动了: %+v", *got.Snapshot)
	}
	// 而实时实算必须已经变了
	if got.Live.Sales <= 700 {
		t.Fatalf("实算销售额应随补录增加，实际 %v", got.Live.Sales)
	}
}

func TestMonthlySnapshotDriversSumToDelta(t *testing.T) {
	h := newExtrasEnv(t)
	seedMonthData(t, "2026-03", []float64{300, 400})
	seedMonthData(t, "2026-04", []float64{500, 600, 700})

	w := doExtrasReq(h, "GET", "/api/operations/monthly-snapshot?month=2026-04", nil)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Drivers     []changeDriver  `json:"drivers"`
		ProfitDelta float64         `json:"profit_delta"`
		Live        monthlySnapshot `json:"live"`
		Prev        monthlySnapshot `json:"prev"`
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	if len(got.Drivers) == 0 {
		t.Fatalf("应有变动解释: %s", w.Body.String())
	}

	// 不变量 1：分项之和 == 总变化（允许 1 分钱的四舍五入差额条目）
	sum := 0.0
	for _, d := range got.Drivers {
		sum += d.Delta
	}
	if round2(sum-got.ProfitDelta) != 0 {
		t.Fatalf("分项之和 %v 与总变化 %v 不相等，解释不自洽:\n%+v", sum, got.ProfitDelta, got.Drivers)
	}

	// 不变量 2：总变化 == 本期利润 − 上期利润
	want := round2(got.Live.Profit - got.Prev.Profit)
	if got.ProfitDelta != want {
		t.Fatalf("总变化应为 %v，实际 %v", want, got.ProfitDelta)
	}

	// 不变量 3：销售额拆分（单量 + 单价）必须正好等于销售额变化
	var vol, price float64
	for _, d := range got.Drivers {
		switch d.Key {
		case "volume":
			vol = d.Delta
		case "price":
			price = d.Delta
		}
	}
	dSales := round2(got.Live.Sales - got.Prev.Sales)
	if round2(vol+price-dSales) != 0 {
		t.Fatalf("单量 %v + 单价 %v 应等于销售额变化 %v", vol, price, dSales)
	}
}

func TestMonthlySnapshotListAndDelete(t *testing.T) {
	h := newExtrasEnv(t)
	seedMonthData(t, "2026-02", []float64{200})
	seedMonthData(t, "2026-03", []float64{300})

	for _, m := range []string{"2026-02", "2026-03"} {
		if w := doExtrasReq(h, "POST", "/api/operations/monthly-snapshot",
			map[string]interface{}{"month": m}); w.Code != 200 {
			t.Fatalf("拍 %s 快照失败: %s", m, w.Body.String())
		}
	}

	w := doExtrasReq(h, "GET", "/api/operations/monthly-snapshots", nil)
	var list struct {
		Items []monthlySnapshot `json:"items"`
	}
	json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Items) != 2 {
		t.Fatalf("应有 2 条月结，实际 %d", len(list.Items))
	}
	// 必须按月份倒序
	if list.Items[0].Month != "2026-03" {
		t.Fatalf("应按月份倒序，首条是 %s", list.Items[0].Month)
	}

	// 作废
	if w := doExtrasReq(h, "DELETE", "/api/operations/monthly-snapshot/"+url.PathEscape("2026-02"), nil); w.Code != 200 {
		t.Fatalf("作废失败: %s", w.Body.String())
	}
	json.Unmarshal(doExtrasReq(h, "GET", "/api/operations/monthly-snapshots", nil).Body.Bytes(), &list)
	if len(list.Items) != 1 || list.Items[0].Month != "2026-03" {
		t.Fatalf("作废后应只剩 2026-03: %+v", list.Items)
	}
	// 再作废一次应 404
	if w := doExtrasReq(h, "DELETE", "/api/operations/monthly-snapshot/"+url.PathEscape("2026-02"), nil); w.Code != 404 {
		t.Fatalf("重复作废应 404，实际 %d", w.Code)
	}
}

// TestMonthlySnapshotRepostOverwrites 同月重拍必须覆盖而不是插两条。
func TestMonthlySnapshotRepostOverwrites(t *testing.T) {
	h := newExtrasEnv(t)
	seedMonthData(t, "2026-05", []float64{300})

	if w := doExtrasReq(h, "POST", "/api/operations/monthly-snapshot",
		map[string]interface{}{"month": "2026-05"}); w.Code != 200 {
		t.Fatalf("第一次快照失败: %s", w.Body.String())
	}
	seedMonthData(t, "2026-05", []float64{900})
	if w := doExtrasReq(h, "POST", "/api/operations/monthly-snapshot",
		map[string]interface{}{"month": "2026-05", "note": "重结"}); w.Code != 200 {
		t.Fatalf("第二次快照失败: %s", w.Body.String())
	}

	var list struct {
		Items []monthlySnapshot `json:"items"`
	}
	json.Unmarshal(doExtrasReq(h, "GET", "/api/operations/monthly-snapshots", nil).Body.Bytes(), &list)
	if len(list.Items) != 1 {
		t.Fatalf("同月重拍应覆盖，实际 %d 条", len(list.Items))
	}
	if list.Items[0].Sales != 1200 {
		t.Fatalf("重拍应取最新数据（1200），实际 %v", list.Items[0].Sales)
	}
	if list.Items[0].Note != "重结" {
		t.Fatalf("备注应被更新，实际 %q", list.Items[0].Note)
	}
}

// TestMonthlySnapshotRejectsBadMonth 月份格式必须拦住。
func TestMonthlySnapshotRejectsBadMonth(t *testing.T) {
	h := newExtrasEnv(t)
	for _, bad := range []string{"2026-3", "2026/03", "abc", "2026-13"} {
		if w := doExtrasReq(h, "POST", "/api/operations/monthly-snapshot",
			map[string]interface{}{"month": bad}); w.Code != 400 {
			t.Errorf("月份 %q 应被拒绝，实际 %d", bad, w.Code)
		}
		if w := doExtrasReq(h, "GET", "/api/operations/monthly-snapshot?month="+url.QueryEscape(bad), nil); w.Code != 400 {
			t.Errorf("GET 月份 %q 应被拒绝，实际 %d", bad, w.Code)
		}
	}
}
