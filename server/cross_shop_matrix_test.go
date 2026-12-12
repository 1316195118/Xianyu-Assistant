package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

// itemParent 读一条记录的父单号，用来确认跨店关联没有生效。
func itemParent(t *testing.T, id int64) int64 {
	t.Helper()
	var p int64
	if err := db.QueryRow("SELECT parent_id FROM items WHERE id=?", id).Scan(&p); err != nil {
		t.Fatalf("读取 parent_id(%d): %v", id, err)
	}
	return p
}

// itemExists 记录是否还在库里（跨店删除必须删不掉）。
func itemExists(t *testing.T, id int64) bool {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM items WHERE id=?", id).Scan(&n); err != nil {
		t.Fatalf("统计记录 %d: %v", id, err)
	}
	return n > 0
}

// TestCrossShopIDMatrix 越权矩阵：凡是「接受一个 id」的写接口，
// 拿别家店铺的 id 都必须表现为「不存在」，且不能改动对方数据。
// 这类漏洞不会报错、只会在账本里悄悄串店，所以逐条钉死。
func TestCrossShopIDMatrix(t *testing.T) {
	h := newExtrasEnv(t)
	ensureSecondShop(t)
	setShopPassword(t, defaultShopID, "shop-pass")
	setShopPassword(t, 2, "shop-pass-2")

	// 本店一条，别店一买一卖
	mine := insertShopItem(t, defaultShopID, "本店货")
	otherBuy := insertShopItem(t, 2, "别店买进")
	otherSale, err := insertItem(&Item{
		Product: "别店买进", ParentID: otherBuy, Quantity: 1,
		SellPrice: 300, SellNet: 297, SellTime: "2026-05-01 10:00:00",
	}, 2, nowStr())
	if err != nil {
		t.Fatalf("插入别店卖单: %v", err)
	}
	c1 := sessionCookieFor("admin", defaultShopID)
	c2 := sessionCookieFor("admin", 2)

	// 1) 读：别店记录按「不存在」处理
	if w := doExtrasReq(h, "GET", "/api/records/"+itoa(otherBuy), nil, c1); w.Code != http.StatusNotFound {
		t.Fatalf("跨店读取应 404，实际 %d %s", w.Code, w.Body.String())
	}

	// 2) 改：不能改，且备注保持原样
	w := doExtrasReq(h, "PUT", "/api/records/"+itoa(otherBuy), map[string]interface{}{
		"product": "被篡改", "note": "越权写入",
	}, c1)
	if w.Code != http.StatusNotFound {
		t.Fatalf("跨店修改应 404，实际 %d %s", w.Code, w.Body.String())
	}
	var prod, note string
	if err := db.QueryRow("SELECT product, note FROM items WHERE id=?", otherBuy).Scan(&prod, &note); err != nil {
		t.Fatalf("读取别店记录: %v", err)
	}
	if prod != "别店买进" || note != "" {
		t.Fatalf("别店记录被跨店修改：product=%q note=%q", prod, note)
	}

	// 3) 删：删不掉，记录仍在
	if w := doExtrasReq(h, "DELETE", "/api/records/"+itoa(otherSale), nil, c1); w.Code != http.StatusNotFound {
		t.Fatalf("跨店删除应 404，实际 %d %s", w.Code, w.Body.String())
	}
	if !itemExists(t, otherSale) {
		t.Fatalf("别店卖单被跨店删除")
	}

	// 4) 新建卖单挂别店买进单：不能建立父子关系，只能落成独立卖单
	w = doExtrasReq(h, "POST", "/api/records", map[string]interface{}{
		"side": "sell", "product": "别店买进", "sell_price": 50, "sell_net": 50,
		"parent_id": otherBuy,
	}, c1)
	if w.Code != http.StatusOK {
		t.Fatalf("新建卖单失败: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Item struct {
			ID       int64 `json:"id"`
			ParentID int64 `json:"parent_id"`
		} `json:"item"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("解析新建结果: %v", err)
	}
	if created.Item.ParentID != 0 {
		t.Fatalf("跨店买进单被当成父单：parent_id=%d", created.Item.ParentID)
	}
	if p := itemParent(t, otherBuy); p != 0 {
		t.Fatalf("别店买进单被改动：parent_id=%d", p)
	}

	// 4b) 修改本店卖单，把父单改成别店买进单：同样不能落库
	w = doExtrasReq(h, "PUT", "/api/records/"+itoa(created.Item.ID), map[string]interface{}{
		"product": "别店买进", "sell_price": 50, "sell_net": 50,
		"parent_id": otherBuy,
	}, c1)
	if w.Code != http.StatusOK {
		t.Fatalf("修改本店卖单失败: %d %s", w.Code, w.Body.String())
	}
	if p := itemParent(t, created.Item.ID); p != 0 {
		t.Fatalf("修改时把父单写成了别店买进单：parent_id=%d", p)
	}

	// 5) 标记无成本：别店卖单不能被标记
	w = doExtrasReq(h, "POST", "/api/records/cost-free", map[string]interface{}{
		"ids": []int64{otherSale},
	}, c1)
	var cf int
	if err := db.QueryRow("SELECT cost_free FROM items WHERE id=?", otherSale).Scan(&cf); err != nil {
		t.Fatalf("读取 cost_free: %v", err)
	}
	if cf != 0 {
		t.Fatalf("别店卖单被跨店标记为无成本（状态 %d，HTTP %d）", cf, w.Code)
	}

	// 6) 批量删除：混入别店 id 也不能删掉
	if w := doExtrasReq(h, "POST", "/api/records/batch-delete", map[string]interface{}{
		"ids": []int64{mine, otherSale},
	}, c1); w.Code != http.StatusOK {
		t.Fatalf("批量删除失败: %d %s", w.Code, w.Body.String())
	}
	if !itemExists(t, otherSale) {
		t.Fatalf("批量删除把别店记录删了")
	}

	// 7) 撤销令牌跨店重放：别店删掉自己一条，本店拿令牌撤销必须无效
	w = doExtrasReq(h, "DELETE", "/api/records/"+itoa(otherSale), nil, c2)
	if w.Code != http.StatusOK {
		t.Fatalf("别店删除自己记录失败: %d %s", w.Code, w.Body.String())
	}
	var del struct {
		Token string `json:"undo_token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &del); err != nil || del.Token == "" {
		t.Fatalf("删除未返回撤销令牌: %v %s", err, w.Body.String())
	}
	if w := doExtrasReq(h, "POST", "/api/undo", map[string]interface{}{"token": del.Token}, c1); w.Code != http.StatusNotFound {
		t.Fatalf("跨店撤销应 404，实际 %d %s", w.Code, w.Body.String())
	}
	if itemExists(t, otherSale) {
		t.Fatalf("别店记录被跨店撤销恢复")
	}

	// 8) 统计口径：本店汇总不能把别店金额算进来
	w = doExtrasReq(h, "GET", "/api/stats", nil, c1)
	if w.Code != http.StatusOK {
		t.Fatalf("本店统计失败: %d %s", w.Code, w.Body.String())
	}
	var st Stats
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("解析统计: %v", err)
	}
	// 此时本店只剩测试里新建的那张 50 元卖单；别店的 300 元绝不能出现
	if st.TotalSales != 50 {
		t.Fatalf("本店销售额 %.2f，期望 50（别店 300 串进来了）", st.TotalSales)
	}
}
