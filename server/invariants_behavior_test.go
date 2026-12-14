package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// itemRow 取一条记录的整行，用于「撤销后必须一字不差」的比对。
func itemRow(t *testing.T, id int64) map[string]any {
	t.Helper()
	rows, err := queryMaps("SELECT * FROM items WHERE id=?", id)
	if err != nil {
		t.Fatalf("读取记录 %d: %v", id, err)
	}
	if len(rows) != 1 {
		t.Fatalf("记录 %d 应存在且唯一，实际 %d 行", id, len(rows))
	}
	return rows[0]
}

func sameRow(a, b map[string]any) (string, bool) {
	for k, v := range a {
		w, ok := b[k]
		if !ok {
			return fmt.Sprintf("字段 %s 撤销后消失", k), false
		}
		if fmt.Sprint(v) != fmt.Sprint(w) {
			return fmt.Sprintf("字段 %s：撤销前 %v，撤销后 %v", k, v, w), false
		}
	}
	return "", true
}

// TestUndoRestoresExactRow 撤销的隐式不变量：
// 删除 → 撤销，必须恢复成「和删除前完全一样的一行」（含 id、成本、关联、时间戳）；
// 同一个撤销令牌只能用一次，重复撤销必须失败。
func TestUndoRestoresExactRow(t *testing.T) {
	h := newExtrasEnv(t)
	setShopPassword(t, defaultShopID, "shop-pass")
	cookie := sessionCookieFor("admin", defaultShopID)

	// 造一条字段填满的卖单：成本、运费、备注、来源、归属都要能原样回来
	parent := insertShopItem(t, defaultShopID, "撤销父单")
	id, err := insertItem(&Item{
		Product: "撤销测试货", ParentID: parent, Quantity: 2, UnitCost: 12.5,
		SellPrice: 300, SellFee: 3, SellWuyouFee: 1, SellNet: 296, SellShipping: 8,
		SellOrderNo: "UNDO-1", SellTime: "2026-05-01 10:00:00",
		SellCounterparty: "买家", Note: "备注原文", Source: "闲鱼", Owner: "小徐",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatalf("插入记录: %v", err)
	}
	before := itemRow(t, id)

	w := doExtrasReq(h, "DELETE", "/api/records/"+itoa(id), nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("删除失败: %d %s", w.Code, w.Body.String())
	}
	var del struct {
		Token string `json:"undo_token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &del); err != nil || del.Token == "" {
		t.Fatalf("未返回撤销令牌: %v %s", err, w.Body.String())
	}

	if w := doExtrasReq(h, "POST", "/api/undo", map[string]interface{}{"token": del.Token}, cookie); w.Code != http.StatusOK {
		t.Fatalf("撤销失败: %d %s", w.Code, w.Body.String())
	}
	after := itemRow(t, id)
	if msg, ok := sameRow(before, after); !ok {
		t.Fatalf("撤销后记录不一致：%s", msg)
	}

	// 令牌一次性：再撤销一次必须失败，且不能插出第二行
	if w := doExtrasReq(h, "POST", "/api/undo", map[string]interface{}{"token": del.Token}, cookie); w.Code == http.StatusOK {
		t.Fatalf("撤销令牌被重复使用")
	}
	rows, _ := queryMaps("SELECT id FROM items WHERE id=?", id)
	if len(rows) != 1 {
		t.Fatalf("重复撤销后记录数变为 %d", len(rows))
	}
}

// TestGroupStateMachine 联单状态机：完结是「锁」，重开是唯一的解锁方式。
// 不变量：已完结联单及其成员不能被修改/删除；重开后必须恢复可改。
func TestGroupStateMachine(t *testing.T) {
	h := newExtrasEnv(t)
	ensureSecondShop(t)
	setShopPassword(t, defaultShopID, "shop-pass")
	cookie := sessionCookieFor("admin", defaultShopID)

	buy := insertShopItem(t, defaultShopID, "状态机买进")
	sale, err := insertItem(&Item{
		Product: "状态机买进", ParentID: buy, Quantity: 1,
		SellPrice: 200, SellNet: 198, SellTime: "2026-05-01 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatalf("插入卖单: %v", err)
	}
	foreign := insertShopItem(t, 2, "别店商品")

	// 建联单（只放本店两条）
	w := doExtrasReq(h, "POST", "/api/groups", map[string]interface{}{
		"title": "状态机联单", "item_ids": []int64{buy, sale},
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("建联单失败: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == 0 {
		t.Fatalf("解析联单 id: %v %s", err, w.Body.String())
	}
	gid := created.ID

	// 跨店成员不能被加进联单
	if w := doExtrasReq(h, "POST", "/api/groups/"+itoa(gid)+"/items", map[string]interface{}{
		"item_ids": []int64{foreign},
	}, cookie); w.Code == http.StatusOK {
		var n int
		db.QueryRow("SELECT COUNT(*) FROM group_items WHERE group_id=? AND item_id=?", gid, foreign).Scan(&n)
		if n > 0 {
			t.Fatalf("别店记录被加进本店联单")
		}
	}

	// 完结
	if w := doExtrasReq(h, "POST", "/api/groups/"+itoa(gid)+"/settle", map[string]interface{}{"settled": true}, cookie); w.Code != http.StatusOK {
		t.Fatalf("完结失败: %d %s", w.Code, w.Body.String())
	}
	// 完结后：改标题、删联单、改成员、删成员都必须被拦
	if w := doExtrasReq(h, "PUT", "/api/groups/"+itoa(gid), map[string]interface{}{"title": "改名", "item_ids": []int64{buy, sale}}, cookie); w.Code != http.StatusConflict {
		t.Fatalf("已完结联单仍可改名：%d %s", w.Code, w.Body.String())
	}
	if w := doExtrasReq(h, "DELETE", "/api/groups/"+itoa(gid), nil, cookie); w.Code != http.StatusConflict {
		t.Fatalf("已完结联单仍可删除：%d %s", w.Code, w.Body.String())
	}
	if w := doExtrasReq(h, "PUT", "/api/records/"+itoa(sale), map[string]interface{}{"product": "状态机买进", "note": "偷改"}, cookie); w.Code != http.StatusConflict {
		t.Fatalf("已完结联单成员仍可修改：%d %s", w.Code, w.Body.String())
	}
	if w := doExtrasReq(h, "DELETE", "/api/records/"+itoa(sale), nil, cookie); w.Code != http.StatusConflict {
		t.Fatalf("已完结联单成员仍可删除：%d %s", w.Code, w.Body.String())
	}

	// 重开：解锁后必须恢复可改
	if w := doExtrasReq(h, "POST", "/api/groups/"+itoa(gid)+"/settle", map[string]interface{}{"settled": false}, cookie); w.Code != http.StatusOK {
		t.Fatalf("重开失败: %d %s", w.Code, w.Body.String())
	}
	if w := doExtrasReq(h, "PUT", "/api/groups/"+itoa(gid), map[string]interface{}{"title": "重开后改名", "item_ids": []int64{buy, sale}}, cookie); w.Code != http.StatusOK {
		t.Fatalf("重开后仍不能改名：%d %s", w.Code, w.Body.String())
	}
}

// TestOptimisticLockSingleWinner 乐观锁不变量：
// 两个客户端基于同一版本提交，只能有一个成功；失败方拿到 409 + conflict，
// 且最终数据必须是成功方写入的内容（不能后写覆盖）。
func TestOptimisticLockSingleWinner(t *testing.T) {
	h := newExtrasEnv(t)
	setShopPassword(t, defaultShopID, "shop-pass")
	cookie := sessionCookieFor("admin", defaultShopID)

	id := insertShopItem(t, defaultShopID, "并发测试货")
	var version string
	if err := db.QueryRow("SELECT updated_at FROM items WHERE id=?", id).Scan(&version); err != nil {
		t.Fatalf("读取版本: %v", err)
	}

	// 客户端 A：成功
	w := doExtrasReq(h, "PUT", "/api/records/"+itoa(id), map[string]interface{}{
		"product": "并发测试货", "note": "A 写入", "expected_updated_at": version,
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("A 提交失败: %d %s", w.Code, w.Body.String())
	}

	// 客户端 B：拿着同一个旧版本提交，必须冲突
	w = doExtrasReq(h, "PUT", "/api/records/"+itoa(id), map[string]interface{}{
		"product": "并发测试货", "note": "B 覆盖", "expected_updated_at": version,
	}, cookie)
	if w.Code != http.StatusConflict {
		t.Fatalf("过期版本提交应 409，实际 %d %s", w.Code, w.Body.String())
	}
	var conflict struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &conflict); err != nil || conflict.Code != "conflict" {
		t.Fatalf("冲突响应缺少 code=conflict：%s", w.Body.String())
	}

	var note string
	if err := db.QueryRow("SELECT note FROM items WHERE id=?", id).Scan(&note); err != nil {
		t.Fatalf("读取备注: %v", err)
	}
	if note != "A 写入" {
		t.Fatalf("最终数据被过期提交覆盖：note=%q", note)
	}
}

// TestDeleteMissingTagReturns404 删除一个不存在的运费标签必须 404。
// 之前直接 DELETE 后无条件返回 200，别的设备已删掉时用户会以为删成功了。
func TestDeleteMissingTagReturns404(t *testing.T) {
	h := newExtrasEnv(t)
	setShopPassword(t, defaultShopID, "shop-pass")
	cookie := globalAdminCookie() // 运费标签属于全局设置，只有全局管理员能删

	if w := doExtrasReq(h, "DELETE", "/api/tags/999999", nil, cookie); w.Code != http.StatusNotFound {
		t.Fatalf("删除不存在的标签应 404，实际 %d %s", w.Code, w.Body.String())
	}
	// 真实标签仍然能删
	res, err := db.Exec("INSERT INTO ship_tags (name, created_at) VALUES ('测试标签', ?)", nowStr())
	if err != nil {
		t.Fatalf("插入标签: %v", err)
	}
	id, _ := res.LastInsertId()
	if w := doExtrasReq(h, "DELETE", "/api/tags/"+itoa(id), nil, cookie); w.Code != http.StatusOK {
		t.Fatalf("删除存在的标签应 200，实际 %d %s", w.Code, w.Body.String())
	}
}
