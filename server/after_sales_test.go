package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

// 售后的核心承诺是「只记录，不改核算」。这些测试就是为了守住这句话：
// 无论登记多少退款/退货，利润、销售额、在库、联单统计都必须一个数都不动。

func decodeAfterSales(t *testing.T, body []byte) (list []afterSale, summary map[string]interface{}) {
	t.Helper()
	var out struct {
		Items   []afterSale             `json:"items"`
		Summary map[string]interface{}  `json:"summary"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("解析售后列表失败: %v body=%s", err, body)
	}
	return out.Items, out.Summary
}

// TestAfterSalesDoesNotAffectAccounting 是这条功能最重要的一条测试。
func TestAfterSalesDoesNotAffectAccounting(t *testing.T) {
	h := newExtrasEnv(t)
	goldenFixture(t)

	before := snapshotReports(t, h)

	// 找到一条卖单用于挂售后
	var saleID int64
	if err := db.QueryRow(`SELECT id FROM items WHERE sell_price>0 AND discarded_at='' LIMIT 1`).Scan(&saleID); err != nil {
		t.Fatalf("找卖单: %v", err)
	}

	w := doExtrasReq(h, "POST", "/api/after-sales", map[string]interface{}{
		"item_id": saleID, "kind": "both", "status": "refunded",
		"amount": 480, "return_qty": 1, "reason": "买家不要了",
	})
	if w.Code != 200 {
		t.Fatalf("登记售后失败 status=%d body=%s", w.Code, w.Body.String())
	}

	after := snapshotReports(t, h)

	// 逐字节对比四个报表：必须完全一致。
	for name, want := range before {
		if after[name] != want {
			t.Errorf("登记退款后报表 %s 发生了变化（售后不应影响核算）\n--- 前 ---\n%s\n--- 后 ---\n%s",
				name, want, after[name])
		}
	}
}

// TestAfterSalesCRUD 覆盖新增/查询/修改/删除与汇总。
func TestAfterSalesCRUD(t *testing.T) {
	h := newExtrasEnv(t)
	goldenFixture(t)

	var saleID int64
	if err := db.QueryRow(`SELECT id FROM items WHERE sell_price>0 AND discarded_at='' LIMIT 1`).Scan(&saleID); err != nil {
		t.Fatalf("找卖单: %v", err)
	}

	// 新增两条
	for _, in := range []map[string]interface{}{
		{"item_id": saleID, "kind": "refund", "status": "refunded", "amount": 100, "reason": "部分退款"},
		{"item_id": saleID, "kind": "return", "status": "returned", "return_qty": 2, "reason": "退货"},
	} {
		w := doExtrasReq(h, "POST", "/api/after-sales", in)
		if w.Code != 200 {
			t.Fatalf("新增失败 status=%d body=%s", w.Code, w.Body.String())
		}
	}

	w := doExtrasReq(h, "GET", "/api/after-sales", nil)
	if w.Code != 200 {
		t.Fatalf("列表 status=%d", w.Code)
	}
	list, summary := decodeAfterSales(t, w.Body.Bytes())
	if len(list) != 2 {
		t.Fatalf("应有 2 条售后，实际 %d", len(list))
	}
	if summary["affects_profit"] != false {
		t.Errorf("必须声明 affects_profit=false，实际 %v", summary["affects_profit"])
	}
	if summary["refund_total"].(float64) != 100 {
		t.Errorf("退款总额应为 100，实际 %v", summary["refund_total"])
	}
	if summary["return_qty"].(float64) != 2 {
		t.Errorf("退货件数应为 2，实际 %v", summary["return_qty"])
	}

	// 按状态过滤
	w = doExtrasReq(h, "GET", "/api/after-sales?status=returned", nil)
	list, _ = decodeAfterSales(t, w.Body.Bytes())
	if len(list) != 1 || list[0].Kind != "return" {
		t.Fatalf("按状态过滤结果不对: %+v", list)
	}

	// 修改
	targetID := list[0].ID
	w = doExtrasReq(h, "PUT", "/api/after-sales/"+url.PathEscape(itoa(targetID)), map[string]interface{}{
		"item_id": saleID, "kind": "return", "status": "closed",
		"return_qty": 1, "note": "已验货",
	})
	if w.Code != 200 {
		t.Fatalf("修改失败 status=%d body=%s", w.Code, w.Body.String())
	}
	w = doExtrasReq(h, "GET", "/api/after-sales?status=closed", nil)
	list, _ = decodeAfterSales(t, w.Body.Bytes())
	if len(list) != 1 || list[0].Note != "已验货" {
		t.Fatalf("修改未生效: %+v", list)
	}

	// 删除
	w = doExtrasReq(h, "DELETE", "/api/after-sales/"+url.PathEscape(itoa(targetID)), nil)
	if w.Code != 200 {
		t.Fatalf("删除失败 status=%d body=%s", w.Code, w.Body.String())
	}
	w = doExtrasReq(h, "GET", "/api/after-sales", nil)
	list, summary = decodeAfterSales(t, w.Body.Bytes())
	if len(list) != 1 {
		t.Fatalf("删除后应剩 1 条，实际 %d", len(list))
	}
	// 汇总必须跟着重算，不能残留已删记录
	if summary["refund_total"].(float64) != 100 {
		t.Errorf("删除后退款总额应仍为 100，实际 %v", summary["refund_total"])
	}
	if summary["return_qty"].(float64) != 0 {
		t.Errorf("删除退货记录后退货件数应归零，实际 %v", summary["return_qty"])
	}
}

// TestAfterSalesValidation 覆盖入参校验：负数、全空、非法状态/类型归一化。
func TestAfterSalesValidation(t *testing.T) {
	h := newExtrasEnv(t)
	goldenFixture(t)

	cases := []struct {
		name string
		in   map[string]interface{}
		code int
	}{
		{"退款为负", map[string]interface{}{"amount": -1}, 400},
		{"退货为负", map[string]interface{}{"return_qty": -3}, 400},
		{"两者都空", map[string]interface{}{"reason": "什么都没填"}, 400},
		{"明细不存在", map[string]interface{}{"item_id": 999999, "amount": 10}, 400},
	}
	for _, c := range cases {
		w := doExtrasReq(h, "POST", "/api/after-sales", c.in)
		if w.Code != c.code {
			t.Errorf("%s：期望 %d 实际 %d body=%s", c.name, c.code, w.Code, w.Body.String())
		}
	}

	// 非法 kind/status 要归一化成安全值，而不是原样入库
	w := doExtrasReq(h, "POST", "/api/after-sales", map[string]interface{}{
		"amount": 50, "kind": "随便写", "status": "随便写",
	})
	if w.Code != 200 {
		t.Fatalf("应接受并归一化，实际 status=%d body=%s", w.Code, w.Body.String())
	}
	list, _ := decodeAfterSales(t, doExtrasReq(h, "GET", "/api/after-sales", nil).Body.Bytes())
	if list[0].Kind != "refund" || list[0].Status != "open" {
		t.Fatalf("归一化失败: kind=%s status=%s", list[0].Kind, list[0].Status)
	}
}

// TestAfterSalesShopIsolation 跨店必须互相看不见、改不动、删不掉。
func TestAfterSalesShopIsolation(t *testing.T) {
	h := newExtrasEnv(t)
	goldenFixture(t)

	// 在 shop 1 建一条
	w := doExtrasReq(h, "POST", "/api/after-sales", map[string]interface{}{"amount": 66})
	if w.Code != 200 {
		t.Fatalf("新增失败 status=%d", w.Code)
	}
	list, _ := decodeAfterSales(t, doExtrasReq(h, "GET", "/api/after-sales", nil).Body.Bytes())
	if len(list) != 1 {
		t.Fatalf("应有一条记录，实际 %d", len(list))
	}
	id := list[0].ID

	// 伪造一个 shop 2 的身份去改/删
	ensureSecondShop(t)
	other := sessionCookieFor("admin", 2)

	if w := doExtrasReq(h, "PUT", "/api/after-sales/"+url.PathEscape(itoa(id)),
		map[string]interface{}{"amount": 1}, other); w.Code != http.StatusNotFound {
		t.Errorf("跨店修改应 404，实际 %d body=%s", w.Code, w.Body.String())
	}
	if w := doExtrasReq(h, "DELETE", "/api/after-sales/"+url.PathEscape(itoa(id)), nil, other); w.Code != http.StatusNotFound {
		t.Errorf("跨店删除应 404，实际 %d body=%s", w.Code, w.Body.String())
	}
	// shop 2 的列表里也不能出现它
	l2, _ := decodeAfterSales(t, doExtrasReq(h, "GET", "/api/after-sales", nil, other).Body.Bytes())
	if len(l2) != 0 {
		t.Fatalf("别家店看到了 %d 条售后", len(l2))
	}
	// 原记录必须还在
	l1, _ := decodeAfterSales(t, doExtrasReq(h, "GET", "/api/after-sales", nil).Body.Bytes())
	if len(l1) != 1 || l1[0].Amount != 66 {
		t.Fatalf("原记录被跨店操作影响: %+v", l1)
	}
}
