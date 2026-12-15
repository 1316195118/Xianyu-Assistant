package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

// groupSettleResult 是 /api/groups/{id}/settle 的响应，用于断言状态机输出。
type groupSettleResult struct {
	OK        bool   `json:"ok"`
	Settled   bool   `json:"settled"`
	SettledAt string `json:"settled_at"`
	Unchanged bool   `json:"unchanged"`
}

// settleGroupReq 调用完结/重开接口；body 为 nil 表示完全不传请求体。
func settleGroupReq(t *testing.T, h http.Handler, gid int64, body interface{}, cookie *http.Cookie) groupSettleResult {
	t.Helper()
	w := doExtrasReq(h, "POST", "/api/groups/"+itoa(gid)+"/settle", body, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("settle gid=%d body=%v 返回 %d %s", gid, body, w.Code, w.Body.String())
	}
	var out groupSettleResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析 settle 响应: %v %s", err, w.Body.String())
	}
	return out
}

// settledAtOf 直接读库确认持久化状态，避免只信接口自述。
func settledAtOf(t *testing.T, gid int64) string {
	t.Helper()
	var at string
	if err := db.QueryRow("SELECT settled_at FROM link_groups WHERE id=?", gid).Scan(&at); err != nil {
		t.Fatalf("读取联单 %d 完结时间: %v", gid, err)
	}
	return at
}

// newSettleTestGroup 造一张只含买/卖两条记录的未完结联单。
func newSettleTestGroup(t *testing.T, h http.Handler, cookie *http.Cookie, title string) int64 {
	t.Helper()
	buy := insertShopItem(t, defaultShopID, title)
	sale, err := insertItem(&Item{
		Product: title, ParentID: buy, Quantity: 1,
		SellPrice: 200, SellNet: 198, SellTime: "2026-05-01 10:00:00",
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatalf("插入卖单: %v", err)
	}
	w := doExtrasReq(h, "POST", "/api/groups", map[string]interface{}{
		"title": title, "item_ids": []int64{buy, sale},
	}, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("建联单失败: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == 0 {
		t.Fatalf("解析建联单响应: %v %s", err, w.Body.String())
	}
	return out.ID
}

// TestGroupSettleIdempotentMatrix 联单状态机的幂等不变量：
//
//	同一目标状态重复提交多少次，结果都相同，且完结时间只在「首次真正完结」时写入。
//	曾经的问题：未完结联单显式提交 {settled:false} 被当成「切换」，反而把它完结；
//	因此这里把「未完结 × 显式 false」和「已完结 × 显式 false」都钉住。
func TestGroupSettleIdempotentMatrix(t *testing.T) {
	h := newExtrasEnv(t)
	setShopPassword(t, defaultShopID, "shop-pass")
	cookie := sessionCookieFor("admin", defaultShopID)

	t.Run("未完结时显式false保持未完结", func(t *testing.T) {
		gid := newSettleTestGroup(t, h, cookie, "幂等-显式false")
		for i := 0; i < 3; i++ {
			got := settleGroupReq(t, h, gid, map[string]interface{}{"settled": false}, cookie)
			if got.Settled {
				t.Fatalf("第 %d 次显式 false 后仍是已完结，状态被反向切换", i+1)
			}
			if at := settledAtOf(t, gid); at != "" {
				t.Fatalf("第 %d 次显式 false 后库里有完结时间 %q", i+1, at)
			}
		}
	})

	t.Run("未完结时显式true只写一次完结时间", func(t *testing.T) {
		gid := newSettleTestGroup(t, h, cookie, "幂等-显式true")
		first := settleGroupReq(t, h, gid, map[string]interface{}{"settled": true}, cookie)
		if !first.Settled || first.SettledAt == "" {
			t.Fatalf("首次完结失败: %+v", first)
		}
		if first.Unchanged {
			t.Fatalf("首次完结不应标记 unchanged")
		}
		second := settleGroupReq(t, h, gid, map[string]interface{}{"settled": true}, cookie)
		if !second.Settled {
			t.Fatalf("重复完结后状态变成了未完结: %+v", second)
		}
		if !second.Unchanged {
			t.Fatalf("重复完结应标记 unchanged（不刷新完结时间）")
		}
		if second.SettledAt != first.SettledAt {
			t.Fatalf("重复完结改写了完结时间：%q → %q", first.SettledAt, second.SettledAt)
		}
		if at := settledAtOf(t, gid); at != first.SettledAt {
			t.Fatalf("库里完结时间 %q 与首次返回 %q 不一致", at, first.SettledAt)
		}
	})

	t.Run("已完结时显式false保持未完结且不重复写", func(t *testing.T) {
		gid := newSettleTestGroup(t, h, cookie, "幂等-重开")
		if got := settleGroupReq(t, h, gid, map[string]interface{}{"settled": true}, cookie); !got.Settled {
			t.Fatalf("先完结失败: %+v", got)
		}
		reopen := settleGroupReq(t, h, gid, map[string]interface{}{"settled": false}, cookie)
		if reopen.Settled {
			t.Fatalf("重开失败: %+v", reopen)
		}
		if settledAtOf(t, gid) != "" {
			t.Fatalf("重开后库里仍有完结时间")
		}
		for i := 0; i < 3; i++ {
			again := settleGroupReq(t, h, gid, map[string]interface{}{"settled": false}, cookie)
			if again.Settled {
				t.Fatalf("第 %d 次重复重开后又变回已完结", i+1)
			}
			if !again.Unchanged {
				t.Fatalf("第 %d 次重复重开应标记 unchanged", i+1)
			}
		}
	})

	t.Run("不传字段才按当前状态取反", func(t *testing.T) {
		gid := newSettleTestGroup(t, h, cookie, "幂等-省略字段")
		// 空对象等价于「没传 settled」：未完结 → 完结
		first := settleGroupReq(t, h, gid, map[string]interface{}{}, cookie)
		if !first.Settled {
			t.Fatalf("省略字段时未完结联单应被完结: %+v", first)
		}
		// 再省略一次：已完结 → 重开
		second := settleGroupReq(t, h, gid, map[string]interface{}{}, cookie)
		if second.Settled {
			t.Fatalf("省略字段时应按当前状态取反为未完结: %+v", second)
		}
	})

	t.Run("完结时间不被重复推进", func(t *testing.T) {
		gid := newSettleTestGroup(t, h, cookie, "幂等-时间稳定")
		first := settleGroupReq(t, h, gid, map[string]interface{}{"settled": true}, cookie)
		for i := 0; i < 5; i++ {
			got := settleGroupReq(t, h, gid, map[string]interface{}{"settled": true}, cookie)
			if got.SettledAt != first.SettledAt {
				t.Fatalf("第 %d 次重复完结把时间从 %q 改成 %q", i+1, first.SettledAt, got.SettledAt)
			}
		}
	})
}

// TestGroupSettleIdempotentKeepsLock 幂等不等于放行：
// 重复提交「完结」之后，联单仍然必须保持锁定，成员不能被改动。
func TestGroupSettleIdempotentKeepsLock(t *testing.T) {
	h := newExtrasEnv(t)
	setShopPassword(t, defaultShopID, "shop-pass")
	cookie := sessionCookieFor("admin", defaultShopID)

	title := "幂等-锁仍生效"
	gid := newSettleTestGroup(t, h, cookie, title)
	if got := settleGroupReq(t, h, gid, map[string]interface{}{"settled": true}, cookie); !got.Settled {
		t.Fatalf("完结失败: %+v", got)
	}
	// 幂等重复提交不应把锁打开
	if got := settleGroupReq(t, h, gid, map[string]interface{}{"settled": true}, cookie); !got.Settled {
		t.Fatalf("重复完结后状态异常: %+v", got)
	}
	w := doExtrasReq(h, "PUT", "/api/groups/"+itoa(gid), map[string]interface{}{"title": "改名", "item_ids": []int64{}}, cookie)
	if w.Code != http.StatusConflict {
		t.Fatalf("重复完结后联单竟可修改: %d %s", w.Code, w.Body.String())
	}
}
