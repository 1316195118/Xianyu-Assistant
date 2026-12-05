package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// setupOperationsTest 为每个用例准备独立的经营中心测试库。
func setupOperationsTest(t *testing.T) {
	t.Helper()
	os.Setenv("DB_PATH", t.TempDir()+"/operations.db")
	t.Cleanup(func() {
		os.Unsetenv("DB_PATH")
		if db != nil {
			db.Close()
		}
	})
	if err := initDB(); err != nil {
		t.Fatalf("initDB: %v", err)
	}
}

// TestOperationsHealthFindsActionableIssues 验证经营中心、数据体检、finds、actionable、问题相关回归场景。
func TestOperationsHealthFindsActionableIssues(t *testing.T) {
	setupOperationsTest(t)
	_, err := insertItem(&Item{
		Product: "未挂成本测试", SellPrice: 100, SellOrderNo: "A100",
		SellTime: "2026-11-01 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO items(shop_id,product,product_norm,sell_price,sell_order_no,sell_time,created_at,updated_at)
        VALUES(?,?,?,?,?,?,?,?)`, defaultShopID, "重复订单测试", normProduct("重复订单测试"), 80, "A100", "2026-11-02 10:00:00", nowStr(), nowStr())
	if err != nil {
		t.Fatal(err)
	}
	_, err = insertItem(&Item{
		Product: "寄卖缺归属", Source: "寄卖", SellPrice: 50, SellTime: "2026-11-03 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("GET", "/api/operations/health", nil)
	rr := httptest.NewRecorder()
	handleOperationsHealth(rr, req)
	if rr.Code != 200 {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var got opsHealth
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, issue := range got.Issues {
		keys[issue.Key] = true
	}
	for _, want := range []string{"unlinked_cost", "fee_pending", "owner_missing", "duplicate_order"} {
		if !keys[want] {
			t.Errorf("missing issue %q: %+v", want, keys)
		}
	}
	if got.Score >= 100 {
		t.Errorf("health score=%d, want below 100", got.Score)
	}
}

// TestOperationsHealthExcludesCostedSaleFromUngrouped 验证经营中心、数据体检、排除、已计成本的、卖单、来自、未关联相关回归场景。
func TestOperationsHealthExcludesCostedSaleFromUngrouped(t *testing.T) {
	setupOperationsTest(t)
	unitCostID, err := insertItem(&Item{
		Product: "已填单件成本", SellPrice: 100, UnitCost: 40,
		SellOrderNo: "COST-UNIT", SellTime: "2026-11-04 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	buyPriceID, err := insertItem(&Item{
		Product: "已填买价成本", SellPrice: 90, BuyPrice: 35,
		SellOrderNo: "COST-BUY", SellTime: "2026-11-05 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	missingID, err := insertItem(&Item{
		Product: "确实未填成本", SellPrice: 80,
		SellOrderNo: "COST-MISSING", SellTime: "2026-11-06 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("GET", "/api/operations/health", nil)
	rr := httptest.NewRecorder()
	handleOperationsHealth(rr, req)
	if rr.Code != 200 {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var got opsHealth
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, issue := range got.Issues {
		if issue.Key != "ungrouped_sale" {
			continue
		}
		if issue.Count != 1 || len(issue.Items) != 1 || issue.Items[0].ID != missingID {
			t.Fatalf("ungrouped issue includes costed order: %+v", issue)
		}
		for _, id := range []int64{unitCostID, buyPriceID} {
			if opsContainsID([]int64{issue.Items[0].ID}, id) {
				t.Fatalf("costed order %d should be excluded", id)
			}
		}
		return
	}
	t.Fatal("ungrouped_sale issue missing")
}

// TestOperationsTransportMatchesOrderAndFillsShipping 验证经营中心、transport、匹配、订单、与、填充、运费相关回归场景。
func TestOperationsTransportMatchesOrderAndFillsShipping(t *testing.T) {
	setupOperationsTest(t)
	id, err := insertItem(&Item{
		Product: "物流测试", SellPrice: 100, SellFee: 2, SellNet: 98,
		SellOrderNo: "SY202611230001", SellTime: "2026-11-23 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	body := `{"apply":true,"source":"顺丰账单","rows":[{"order_no":"SY202611230001","tracking_no":"SF123","carrier":"顺丰","amount":12,"occurred_at":"2026-11-23 10:01:00"}]}`
	req := httptest.NewRequest("POST", "/api/operations/transport/import", bytes.NewBufferString(body))
	rr := httptest.NewRecorder()
	handleOperationsTransportImport(rr, req)
	if rr.Code != 200 {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var got map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["applied"].(float64) != 1 || got["matched"].(float64) != 1 {
		t.Fatalf("unexpected import result: %+v", got)
	}
	it, err := getItem(id, defaultShopID)
	if err != nil {
		t.Fatal(err)
	}
	if it.SellShipping != 12 || it.SellNet != 86 {
		t.Errorf("shipping=%v net=%v, want 12/86", it.SellShipping, it.SellNet)
	}
	var status string
	db.QueryRow("SELECT status FROM transport_charges WHERE shop_id=? AND order_no=?", defaultShopID, "SY202611230001").Scan(&status)
	if status != "matched" {
		t.Errorf("transport status=%q, want matched", status)
	}
}

// TestOperationsFeeReconcileUpdatesFeesWithoutDroppingShipping 验证经营中心、费用、reconcile、更新、费用、不包含、丢失、运费相关回归场景。
func TestOperationsFeeReconcileUpdatesFeesWithoutDroppingShipping(t *testing.T) {
	setupOperationsTest(t)
	id, err := insertItem(&Item{
		Product: "服务费测试", SellPrice: 100, SellFee: 2, SellShipping: 12, SellNet: 86,
		SellOrderNo: "FEE202611230001", SellTime: "2026-11-23 11:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	actual, wuyou := 3.0, 1.0
	payload := opsFeeReconcileReq{
		ItemID: id, ActualFee: &actual, WuyouFee: &wuyou,
		Acknowledge: true, Note: "支付宝实扣",
	}
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest("POST", "/api/operations/fees/reconcile", bytes.NewReader(raw))
	rr := httptest.NewRecorder()
	handleOperationsFeeReconcile(rr, req)
	if rr.Code != 200 {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	it, err := getItem(id, defaultShopID)
	if err != nil {
		t.Fatal(err)
	}
	if it.SellFee != 3 || it.SellWuyouFee != 1 || it.SellShipping != 12 || it.SellNet != 84 {
		t.Errorf("fee=%v wuyou=%v shipping=%v net=%v, want 3/1/12/84",
			it.SellFee, it.SellWuyouFee, it.SellShipping, it.SellNet)
	}
	var at string
	db.QueryRow("SELECT reconciled_at FROM fee_reconciliations WHERE shop_id=? AND item_id=?", defaultShopID, id).Scan(&at)
	if at == "" {
		t.Error("reconciliation was not recorded")
	}
}

// TestOperationsMultiShopRejectsShopBoundSession 验证经营中心、多店、店铺、rejects、店铺、bound、会话相关回归场景。
func TestOperationsMultiShopRejectsShopBoundSession(t *testing.T) {
	setupOperationsTest(t)
	req := httptest.NewRequest("GET", "/api/operations/multi-shop", nil)
	rr := httptest.NewRecorder()
	// 无密码部署是全局管理员，先只验证未绑店铺的全局模式可读。
	handleOperationsMultiShop(rr, req)
	if rr.Code != 200 {
		t.Fatalf("global status=%d body=%s", rr.Code, rr.Body.String())
	}

	req = httptest.NewRequest("GET", "/api/operations/multi-shop", nil)
	req.AddCookie(sessionCookieFor("admin", defaultShopID))
	rr = httptest.NewRecorder()
	handleOperationsMultiShop(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("shop-bound status=%d body=%s", rr.Code, rr.Body.String())
	}
}

// TestOperationsOwnerStatementHonorsKind 验证经营中心、归属人、对账单、遵循、类型相关回归场景。
func TestOperationsOwnerStatementHonorsKind(t *testing.T) {
	setupOperationsTest(t)
	_, err := insertItem(&Item{
		Product: "代采测试", Kind: "purchase", Source: "代采", Owner: "扬亦凡",
		BuyPrice: 1200, BuyShipping: 25, BuyTime: "2026-11-10 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	_, err = insertItem(&Item{
		Product: "寄卖测试", Kind: "sale", Source: "寄卖", Owner: "扬亦凡",
		SellPrice: 2000, SellFee: 40, SellTime: "2026-11-11 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("GET", "/api/operations/owners/%E6%89%AC%E4%BA%A6%E5%87%A1/statement?kind=buy", nil)
	rr := httptest.NewRecorder()
	handleOperationsOwnerStatement(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"kind":"buy"`) ||
		!strings.Contains(rr.Body.String(), `"buy_amount":1225`) ||
		strings.Contains(rr.Body.String(), "寄卖测试") {
		t.Fatalf("代采对账单口径错误: %s", rr.Body.String())
	}
}
