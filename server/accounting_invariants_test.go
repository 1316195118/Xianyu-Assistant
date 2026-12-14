package main

import (
	"fmt"
	"math"
	"math/rand"
	"os"
	"testing"
)

func closeEnough(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

// TestGroupAllocInvariants 联单成本分摊的隐式不变量：
//  1. 只有「没填单件成本且没标无成本」的卖单参与分摊；
//  2. 分摊结果非负，且总额不超过买单总成本（不无中生有）；
//  3. 全部卖出时，分摊总额等于买单总成本（成本不丢）；
//  4. 各卖单分摊额与成交价成正比（同价同量同成本）。
func TestGroupAllocInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(20261213))
	for iter := 0; iter < 1000; iter++ {
		var items []Item
		buySum := 0.0
		buyQty := 0.0
		nBuy := rng.Intn(3) + 1
		for i := 0; i < nBuy; i++ {
			qty := rng.Intn(3) + 1
			buy := round2(rng.Float64() * 500)
			ship := round2(rng.Float64() * 20)
			buySum += buy + ship
			buyQty += float64(qty)
			items = append(items, Item{ID: int64(i + 1), Kind: "purchase", Quantity: qty, BuyPrice: buy, BuyShipping: ship})
		}

		nSell := rng.Intn(4) + 1
		type want struct {
			id    int64
			price float64
			qty   float64
		}
		var allocated []want
		sellQty := 0.0
		for i := 0; i < nSell; i++ {
			id := int64(100 + i)
			qty := rng.Intn(3) + 1
			price := round2(rng.Float64() * 800)
			it := Item{ID: id, Kind: "sale", ParentID: 1, Quantity: qty, SellPrice: price, SellNet: price}
			switch rng.Intn(6) {
			case 0:
				it.UnitCost = round2(rng.Float64()*50 + 1) // 自己填了成本：不参与分摊
			case 1:
				it.CostFree = true // 明确无成本：不参与分摊
			default:
				allocated = append(allocated, want{id: id, price: price, qty: float64(qty)})
				sellQty += float64(qty)
			}
			items = append(items, it)
		}

		alloc := groupAllocForItems(items)

		// 1. 参与分摊的集合必须精确匹配
		if len(alloc) != len(allocated) {
			t.Fatalf("iter %d: 分摊条目 %d 条，期望 %d 条", iter, len(alloc), len(allocated))
		}
		total := 0.0
		for _, w := range allocated {
			unit, ok := alloc[w.id]
			if !ok {
				t.Fatalf("iter %d: 卖单 %d 应参与分摊却没有结果", iter, w.id)
			}
			// 2. 非负
			if unit < 0 {
				t.Fatalf("iter %d: 卖单 %d 分摊为负 %.4f", iter, w.id, unit)
			}
			total += unit * w.qty
		}
		// 单件成本按分四舍五入，每件最多带来 0.005 的累计误差，因此上界按件数放宽。
		tol := 0.006*sellQty + 0.01
		// 3. 不超发：分摊总额不超过买单成本（含四舍五入误差上界）
		if total > buySum+tol {
			t.Fatalf("iter %d: 分摊总额 %.4f 超过买单成本 %.4f（容差 %.4f）", iter, total, buySum, tol)
		}
		// 4. 全部卖出时成本不丢
		if sellQty >= buyQty && buySum > 0 {
			if !closeEnough(total, buySum, tol) {
				t.Fatalf("iter %d: 全部卖出时分摊总额 %.4f ≠ 买单成本 %.4f（容差 %.4f）", iter, total, buySum, tol)
			}
		}
		// 5. 按成交价占比：任意两笔的「分摊额/成交价」应相同
		if len(allocated) >= 2 {
			base := -1.0
			for _, w := range allocated {
				if w.price <= 0 {
					continue
				}
				ratio := alloc[w.id] * w.qty / w.price
				if base < 0 {
					base = ratio
					continue
				}
				if !closeEnough(ratio, base, 0.02) {
					t.Fatalf("iter %d: 分摊未按成交价占比（%.6f vs %.6f）", iter, ratio, base)
				}
			}
		}
	}
}

// TestStatsInvariants 汇总口径的隐式不变量（跑真实数据库 + 真实接口）：
//  1. 利润 = 销售额 − 完全成本；
//  2. 完全成本 = 货品 + 运费 + 服务费；
//  3. 完结利润 = 完结成交额 − 完结成本；
//  4. 记录数只算有效记录（弃单、寄卖不计）；
//  5. 新增一条弃单，任何合计都不变。
func TestStatsInvariants(t *testing.T) {
	os.Setenv("DB_PATH", t.TempDir()+"/invariants.db")
	defer os.Unsetenv("DB_PATH")
	if err := initDB(); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	defer func() {
		if db != nil {
			db.Close()
			db = nil
		}
	}()

	rng := rand.New(rand.NewSource(20261214))
	ts := "2026-05-01 10:00:00"

	// 纯计算口径由 TestStatsAccumulatorInvariants 用 500 组随机账本覆盖，
	// 这里只保留少量真实数据库场景，验证「插入 → 扫描 → derive → 统计」的整链路。
	for iter := 0; iter < 25; iter++ {
		if _, err := db.Exec("DELETE FROM items"); err != nil {
			t.Fatalf("清库: %v", err)
		}
		wantCount := 0

		// 买进单
		var buys []int64
		for i := 0; i < rng.Intn(3); i++ {
			qty := rng.Intn(3) + 1
			id, err := insertItem(&Item{
				Product: "货", Quantity: qty,
				BuyPrice: round2(rng.Float64() * 500), BuyShipping: round2(rng.Float64() * 20),
				BuyTime: "2026-04-01 09:00:00",
			}, defaultShopID, ts)
			if err != nil {
				t.Fatalf("插入买进单: %v", err)
			}
			buys = append(buys, id)
			wantCount++
		}
		// 卖出单：一部分挂买进单，一部分独立卖
		for i := 0; i < rng.Intn(4); i++ {
			price := round2(rng.Float64() * 800)
			fee := round2(price * 0.01)
			it := &Item{
				Product: "货", Quantity: 1,
				SellPrice: price, SellFee: fee, SellNet: round2(price - fee),
				SellShipping: round2(rng.Float64() * 10),
				SellTime:     "2026-05-02 12:00:00",
			}
			if len(buys) > 0 && rng.Intn(2) == 0 {
				it.ParentID = buys[rng.Intn(len(buys))]
			}
			if _, err := insertItem(it, defaultShopID, ts); err != nil {
				t.Fatalf("插入卖出单: %v", err)
			}
			wantCount++
		}
		// 独立完整记录
		for i := 0; i < rng.Intn(2); i++ {
			price := round2(rng.Float64() * 600)
			if _, err := insertItem(&Item{
				Product: "整单", Quantity: 1,
				BuyPrice: round2(rng.Float64() * 300), BuyShipping: 5,
				SellPrice: price, SellNet: price, SellShipping: 3,
				BuyTime: "2026-04-02 09:00:00", SellTime: "2026-05-03 12:00:00",
			}, defaultShopID, ts); err != nil {
				t.Fatalf("插入独立单: %v", err)
			}
			wantCount++
		}
		// 寄卖：不进任何口径
		if rng.Intn(2) == 0 {
			if _, err := insertItem(&Item{
				Product: "寄卖货", Quantity: 1, Source: "寄卖",
				BuyPrice: 200, SellPrice: 300, SellNet: 300,
				BuyTime: "2026-04-03 09:00:00", SellTime: "2026-05-04 12:00:00",
			}, defaultShopID, ts); err != nil {
				t.Fatalf("插入寄卖单: %v", err)
			}
		}

		s := callStats(t)
		if s.TotalCount != wantCount {
			t.Fatalf("iter %d: 记录数 %d，期望 %d", iter, s.TotalCount, wantCount)
		}
		if !closeEnough(s.TotalProfit, round2(s.TotalSales-s.TotalCost), 0.02) {
			t.Fatalf("iter %d: 利润 %.2f ≠ 销售额 %.2f − 成本 %.2f", iter, s.TotalProfit, s.TotalSales, s.TotalCost)
		}
		if !closeEnough(s.TotalCost, round2(s.TotalGoods+s.TotalShipping+s.TotalFee), 0.02) {
			t.Fatalf("iter %d: 成本 %.2f ≠ 货品 %.2f + 运费 %.2f + 服务费 %.2f",
				iter, s.TotalCost, s.TotalGoods, s.TotalShipping, s.TotalFee)
		}
		if !closeEnough(s.SettledProfit, round2(s.SettledSales-s.SettledCost), 0.02) {
			t.Fatalf("iter %d: 完结利润 %.2f ≠ 完结成交 %.2f − 完结成本 %.2f",
				iter, s.SettledProfit, s.SettledSales, s.SettledCost)
		}
		if s.HoldingCost < -0.01 || s.HoldingCost > s.TotalInvest+0.01 {
			t.Fatalf("iter %d: 在库成本 %.2f 越界（进货总额 %.2f）", iter, s.HoldingCost, s.TotalInvest)
		}

		// 5. 弃单中立性：加一条弃单，所有合计必须一模一样
		id, err := insertItem(&Item{
			Product: "弃掉", Quantity: 1,
			BuyPrice: 999, SellPrice: 1234, SellNet: 1234,
			BuyTime: "2026-04-04 09:00:00", SellTime: "2026-05-05 12:00:00",
		}, defaultShopID, ts)
		if err != nil {
			t.Fatalf("插入弃单: %v", err)
		}
		if _, err := db.Exec("UPDATE items SET discarded_at=? WHERE id=?", ts, id); err != nil {
			t.Fatalf("标记弃单: %v", err)
		}
		after := callStats(t)
		if after.TotalSales != s.TotalSales || after.TotalCost != s.TotalCost ||
			after.TotalProfit != s.TotalProfit || after.TotalCount != s.TotalCount ||
			after.HoldingCost != s.HoldingCost || after.PendingCount != s.PendingCount {
			t.Fatalf("iter %d: 弃单影响了合计：before=%+v after=%+v", iter, s, after)
		}
		if after.DiscardedCount != s.DiscardedCount+1 {
			t.Fatalf("iter %d: 弃单计数未 +1（%d → %d）", iter, s.DiscardedCount, after.DiscardedCount)
		}
	}
}

// TestGroupAllocFromItemsMatchesChecked 复用明细算分摊，结果必须与「重新扫库」完全一致。
// 两条路径共用 groupAllocForItems，差别只在取数方式，这里锁住这个等价性。
func TestGroupAllocFromItemsMatchesChecked(t *testing.T) {
	os.Setenv("DB_PATH", t.TempDir()+"/alloc-equiv.db")
	defer os.Unsetenv("DB_PATH")
	if err := initDB(); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	defer func() {
		if db != nil {
			db.Close()
			db = nil
		}
	}()

	ts := nowStr()
	// 三个联单：多买一卖、一买多卖、含无成本卖单
	for g := 0; g < 3; g++ {
		res, err := db.Exec(`INSERT INTO link_groups (shop_id,title,created_at,updated_at) VALUES (1,?,?,?)`,
			fmt.Sprintf("等价性联单%d", g), ts, ts)
		if err != nil {
			t.Fatalf("建联单: %v", err)
		}
		gid, _ := res.LastInsertId()
		for b := 0; b < 1+g; b++ {
			pid, err := insertItem(&Item{
				Product: fmt.Sprintf("货%d", g), Quantity: 2,
				BuyPrice: 100 + float64(b)*30, BuyShipping: 8, BuyTime: "2026-03-01 09:00:00",
			}, defaultShopID, ts)
			if err != nil {
				t.Fatalf("插入买进单: %v", err)
			}
			db.Exec(`INSERT INTO group_items (group_id,item_id) VALUES (?,?)`, gid, pid)
			for s := 0; s < 1+g; s++ {
				it := &Item{
					Product: fmt.Sprintf("货%d", g), ParentID: pid, Quantity: 1,
					SellPrice: 80 + float64(s)*20, SellNet: 79, SellTime: "2026-04-01 12:00:00",
				}
				if g == 2 && s == 0 {
					it.CostFree = true // 无成本卖单不参与分摊
				}
				sid, err := insertItem(it, defaultShopID, ts)
				if err != nil {
					t.Fatalf("插入卖出单: %v", err)
				}
				db.Exec(`INSERT INTO group_items (group_id,item_id) VALUES (?,?)`, gid, sid)
			}
		}
	}

	items, err := loadShopItems(defaultShopID)
	if err != nil {
		t.Fatalf("loadShopItems: %v", err)
	}
	want, err := loadGroupAllocChecked(defaultShopID)
	if err != nil {
		t.Fatalf("loadGroupAllocChecked: %v", err)
	}
	got, err := groupAllocFromItems(defaultShopID, items)
	if err != nil {
		t.Fatalf("groupAllocFromItems: %v", err)
	}
	if len(want) != len(got) {
		t.Fatalf("分摊条目数不一致：重新扫库 %d，复用明细 %d", len(want), len(got))
	}
	for id, w := range want {
		g, ok := got[id]
		if !ok {
			t.Fatalf("复用明细缺少卖单 %d 的分摊", id)
		}
		if math.Abs(w-g) > 1e-9 {
			t.Fatalf("卖单 %d 分摊不一致：%v vs %v", id, g, w)
		}
	}
}
