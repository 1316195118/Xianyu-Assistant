package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// seedPerfDB 建临时库并灌入 n 条记录：一半买进、一半卖出，卖出挂在买进单上，
// 用来复现「万条账本」下的真实查询路径（列表分摊、汇总统计）。
func seedPerfDB(b testing.TB, n int) {
	b.Helper()
	os.Setenv("DB_PATH", b.TempDir()+"/perf.db")
	if err := initDB(); err != nil {
		b.Fatalf("initDB: %v", err)
	}
	b.Cleanup(func() {
		if db != nil {
			db.Close()
			db = nil
		}
		os.Unsetenv("DB_PATH")
	})

	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin: %v", err)
	}
	const q = `INSERT INTO items
		(shop_id, product, product_norm, parent_id, quantity, unit_cost,
		 buy_price, buy_shipping, buy_time, sell_price, sell_fee, sell_net,
		 sell_shipping, sell_time, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	var lastGroup int64
	stmt, err := tx.Prepare(q)
	if err != nil {
		b.Fatalf("prepare: %v", err)
	}
	ts := "2026-03-01 10:00:00"
	for i := 0; i < n; i++ {
		product := fmt.Sprintf("测试商品%d", i%37)
		norm := fmt.Sprintf("测试商品%d", i%37)
		// 买进单：整批 2 件，成本 100 + 运费 8
		res, err := stmt.Exec(1, product, norm, 0, 2, 0,
			100, 8, ts, 0, 0, 0, 0, "", ts, ts)
		if err != nil {
			b.Fatalf("insert purchase: %v", err)
		}
		pid, _ := res.LastInsertId()
		// 每 5 对记录挂一个联单，复现「有联单时算分摊要再扫一遍明细」的真实路径
		if i%5 == 0 {
			gres, gerr := tx.Exec(`INSERT INTO link_groups (shop_id, title, created_at, updated_at) VALUES (1,?,?,?)`, "基准联单", ts, ts)
			if gerr != nil {
				b.Fatalf("insert group: %v", gerr)
			}
			gid, _ := gres.LastInsertId()
			tx.Exec(`INSERT INTO group_items (group_id, item_id) VALUES (?,?)`, gid, pid)
			defer func(g, p int64) {}(gid, pid)
			lastGroup = gid
		}
		// 卖出单：挂到刚插入的买进单，带单件成本，走「按批次冲减在库」的真实路径
		sres, err := stmt.Exec(1, product, norm, pid, 1, 50,
			0, 0, "", 80, 1, 79, 5, ts, ts, ts)
		if err != nil {
			b.Fatalf("insert sale: %v", err)
		}
		if lastGroup > 0 {
			sid, _ := sres.LastInsertId()
			tx.Exec(`INSERT INTO group_items (group_id, item_id) VALUES (?,?)`, lastGroup, sid)
			lastGroup = 0
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit: %v", err)
	}
}

// makeHoldingCase 构造与真实账本同形的批次 / 冲减：每笔卖单挂到自己的买进单，
// 商品名重复度高，冲减金额小于批次成本。
func makeHoldingCase(n int) ([]holdingLot, []holdingDeduction) {
	lots := make([]holdingLot, n)
	ded := make([]holdingDeduction, n)
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("测试商品%d", i%37)
		day := fmt.Sprintf("2026-%02d-%02d", i%12+1, i%28+1)
		lots[i] = holdingLot{
			ID:      int64(i + 1),
			Product: p,
			Norm:    normProduct(p),
			Gross:   108,
			BuyTime: day,
		}
		ded[i] = holdingDeduction{
			ParentID: int64(i + 1),
			Norm:     normProduct(p),
			Amount:   50,
			SellTime: day,
		}
	}
	return lots, ded
}

// seedSettledGroupsDB 灌「大量已完结联单」的数据，用来量化统计附加接口的 N+1。
//
// 每张联单 = 1 买 + 1 卖 + 1 条外部成交，且都标成已完结，
// 这样 handleStatsExtras 会逐张联单走 computeGroupStats 分支。
func seedSettledGroupsDB(b testing.TB, groups int) {
	b.Helper()
	os.Setenv("DB_PATH", b.TempDir()+"/perf-groups.db")
	if err := initDB(); err != nil {
		b.Fatalf("initDB: %v", err)
	}
	b.Cleanup(func() {
		if db != nil {
			db.Close()
			db = nil
		}
		os.Unsetenv("DB_PATH")
	})
	ts := time.Now().AddDate(0, 0, -30).Format("2006-01-02 15:04:05")
	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin: %v", err)
	}
	for i := 0; i < groups; i++ {
		product := fmt.Sprintf("完结商品%d", i%50)
		res, err := tx.Exec(`INSERT INTO items
            (shop_id, product, product_norm, parent_id, quantity, buy_price, buy_time, created_at, updated_at)
            VALUES (1,?,?,0,1,?,?,?,?)`, product, product, 300+i%7, ts, ts, ts)
		if err != nil {
			b.Fatalf("insert buy: %v", err)
		}
		pid, _ := res.LastInsertId()
		if _, err := tx.Exec(`INSERT INTO items
            (shop_id, product, product_norm, parent_id, quantity, unit_cost, sell_price, sell_fee, sell_net, sell_time, created_at, updated_at)
            VALUES (1,?,?,?,1,?,?,?,?,?,?,?)`,
			product, product, pid, 200+i%5, 400+i%9, 10, 390+i%9, ts, ts, ts); err != nil {
			b.Fatalf("insert sale: %v", err)
		}
		gres, err := tx.Exec(`INSERT INTO link_groups (shop_id, title, settled_at, created_at, updated_at)
            VALUES (1,?,?,?,?)`, fmt.Sprintf("完结联单%d", i), ts, ts, ts)
		if err != nil {
			b.Fatalf("insert group: %v", err)
		}
		gid, _ := gres.LastInsertId()
		if _, err := tx.Exec(`INSERT INTO group_externals (group_id, shop_id, kind, product, amount, quantity, deal_time, created_at, updated_at)
            VALUES (?,1,'sell',?,?,1,?,?,?)`, gid, product+"外", 50, ts, ts, ts); err != nil {
			b.Fatalf("insert external: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit: %v", err)
	}
}

// BenchmarkSettledGroupsOldWay 复刻优化前的写法：逐张联单各发两条查询。
// 只用于对照，不进生产路径。
func BenchmarkSettledGroupsOldWay(b *testing.B) {
	seedSettledGroupsDB(b, 600)
	rows, err := db.Query(`SELECT id FROM link_groups WHERE settled_at<>'' AND shop_id=?`, 1)
	if err != nil {
		b.Fatalf("groups: %v", err)
	}
	gids := []int64{}
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			gids = append(gids, id)
		}
	}
	rows.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		total := 0.0
		for _, gid := range gids {
			gi, _, _ := loadGroupItems(gid, 1)
			ge := loadGroupExternals(gid, 1)
			st := computeGroupStats(gi, ge)
			total += st.Profit
		}
		if total == -1 {
			b.Fatalf("unreachable")
		}
	}
}

// BenchmarkStatsExtrasSettledGroups 统计附加接口在「大量已完结联单」下的表现。
// 优化前对每张联单各发两条查询（成员 + 外部成交），这里是 N+1 的典型现场。
func BenchmarkStatsExtrasSettledGroups(b *testing.B) {
	seedSettledGroupsDB(b, 600)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest("GET", "/api/stats/extras", nil)
		w := httptest.NewRecorder()
		handleStatsExtras(w, req)
		if w.Code != 200 {
			b.Fatalf("status=%d body=%.200s", w.Code, w.Body.String())
		}
	}
}

// BenchmarkHoldingDeductions 对照新旧两版冲减算法：同一份输入，只比算法本身。
func BenchmarkHoldingDeductions(b *testing.B) {
	for _, n := range []int{1000, 5000} {
		lots, ded := makeHoldingCase(n)
		b.Run(fmt.Sprintf("lots=%d/optimized", n), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				applyHoldingDeductions(append([]holdingLot(nil), lots...), append([]holdingDeduction(nil), ded...))
			}
		})
		b.Run(fmt.Sprintf("lots=%d/reference", n), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				refApplyHoldingDeductions(append([]holdingLot(nil), lots...), append([]holdingDeduction(nil), ded...))
			}
		})
	}
}

// BenchmarkListRecords20 明细首屏：20 条/页，卖单需要联单分摊。
func BenchmarkListRecords20(b *testing.B) {
	for _, n := range []int{2000, 10000} {
		b.Run(fmt.Sprintf("records=%d", n), func(b *testing.B) {
			seedPerfDB(b, n)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("GET", "/api/records?page=1&page_size=20", nil)
				w := httptest.NewRecorder()
				listRecords(w, req)
				if w.Code != 200 {
					b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
			}
		})
	}
}

// BenchmarkStats 汇总统计：整店口径，随记录数线性增长的候选热点。
func BenchmarkStats(b *testing.B) {
	for _, n := range []int{2000, 10000} {
		b.Run(fmt.Sprintf("records=%d", n), func(b *testing.B) {
			seedPerfDB(b, n)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("GET", "/api/stats", nil)
				w := httptest.NewRecorder()
				handleStats(w, req)
				if w.Code != 200 {
					b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
			}
		})
	}
}

// BenchmarkOperationsReports 两个新报表：都走「全量明细 + 联单分摊」，
// 记录数上去后最容易变成瓶颈。
func BenchmarkOperationsReports(b *testing.B) {
	for _, n := range []int{2000, 10000} {
		b.Run(fmt.Sprintf("records=%d/cashflow", n), func(b *testing.B) {
			seedPerfDB(b, n)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("GET", "/api/operations/cashflow?months=12", nil)
				w := httptest.NewRecorder()
				handleOperationsCashflow(w, req)
				if w.Code != 200 {
					b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
			}
		})
		b.Run(fmt.Sprintf("records=%d/supplier", n), func(b *testing.B) {
			seedPerfDB(b, n)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("GET", "/api/operations/supplier-profit?months=12", nil)
				w := httptest.NewRecorder()
				handleOperationsSupplierProfit(w, req)
				if w.Code != 200 {
					b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
			}
		})
	}
}

// BenchmarkGroupsList 联单列表：每个联单都要补明细和统计，联单多时是 N+1 的典型现场。
func BenchmarkGroupsList(b *testing.B) {
	seedPerfDB(b, 5000) // 含 1000 个联单
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest("GET", "/api/groups?lite=1", nil)
		w := httptest.NewRecorder()
		handleGroups(w, req)
		if w.Code != 200 {
			b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

// BenchmarkGroupCandidates 联单候选搜索的三条路径。
// 前端每敲一个字都会打一次，必须各自单独量化：空参走「最近录入」、
// 关键词走 LIKE 粗筛 + 复核、相似走长度裁剪 + 编辑距离。
func BenchmarkGroupCandidates(b *testing.B) {
	seedPerfDB(b, 5000)
	cases := []struct{ name, query string }{
		{"empty", ""},
		{"keyword", "?q=测试商品1"},
		{"similar", "?similar=测试商品1"},
		{"keyword-miss", "?q=不存在的商品名xyz"},
	}
	for _, c := range cases {
		c := c
		b.Run(c.name, func(b *testing.B) {
			path := "/api/groups/candidates" + c.query
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("GET", path, nil)
				w := httptest.NewRecorder()
				handleGroupCandidates(w, req)
				if w.Code != 200 {
					b.Fatalf("%s status=%d body=%.200s", c.name, w.Code, w.Body.String())
				}
			}
		})
	}
}

// BenchmarkGroupCandidatesOldAlgo 用参考实现（整店读取 + 全量排序）跑同样的输入，
// 作为同机同数据的前后对照。参考实现不经过 JSON 序列化，所以它比旧的上线路径略快，
// 拿它当分母得到的提速比是**保守值**。
func BenchmarkGroupCandidatesOldAlgo(b *testing.B) {
	seedPerfDB(b, 5000)
	cases := []struct{ name, q, similar string }{
		{"empty", "", ""},
		{"keyword", "测试商品1", ""},
		{"similar", "", "测试商品1"},
		{"keyword-miss", "不存在的商品名xyz", ""},
	}
	for _, c := range cases {
		c := c
		b.Run(c.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if got := refGroupCandidates(1, c.q, c.similar, "", 60); len(got) > 60 {
					b.Fatalf("返回条数超限: %d", len(got))
				}
			}
		})
	}
}

// BenchmarkOtherReadEndpoints 其余高频只读接口，用来发现下一个数量级异常的点。
func BenchmarkOtherReadEndpoints(b *testing.B) {
	seedPerfDB(b, 5000)
	cases := []struct {
		name string
		path string
		h    func(http.ResponseWriter, *http.Request)
	}{
		{"stats-extras", "/api/stats/extras", handleStatsExtras},
		{"operations-lots", "/api/operations/lots", handleOperationsLots},
		{"group-candidates", "/api/groups/candidates", handleGroupCandidates},
		{"todo-count", "/api/records/todo-count", handleTodoCount},
		{"trend", "/api/trend", handleTrend},
		{"product-profit", "/api/product-profit", handleProductProfit},
		{"price-hint", "/api/records/price-hint?product=测试商品1", handlePriceHint},
	}
	for _, c := range cases {
		c := c
		b.Run(c.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("GET", c.path, nil)
				w := httptest.NewRecorder()
				c.h(w, req)
				if w.Code != 200 {
					b.Fatalf("%s status=%d body=%.200s", c.name, w.Code, w.Body.String())
				}
			}
		})
	}
}
