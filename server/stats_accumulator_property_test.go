package main

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

// buildItem 构造一条已经 derive 过的明细，模拟从数据库读出来的状态。
func buildItem(rng *rand.Rand, id int64, parentID int64) Item {
	it := Item{ID: id, ParentID: parentID, Quantity: rng.Intn(3) + 1, Product: "货"}
	switch rng.Intn(4) {
	case 0: // 买进单
		it.BuyPrice = round2(rng.Float64() * 500)
		it.BuyShipping = round2(rng.Float64() * 20)
		it.BuyTime = "2026-03-01 09:00:00"
	case 1: // 卖出单（挂父单）
		if parentID == 0 {
			it.ParentID = 1
		}
		price := round2(rng.Float64() * 800)
		it.SellPrice = price
		it.SellFee = round2(price * 0.01)
		it.SellNet = round2(price - it.SellFee)
		it.SellShipping = round2(rng.Float64() * 10)
		it.SellTime = "2026-04-01 12:00:00"
		it.UnitCost = round2(rng.Float64() * 40)
	case 2: // 独立整单
		price := round2(rng.Float64() * 600)
		it.BuyPrice = round2(rng.Float64() * 300)
		it.BuyShipping = 5
		it.SellPrice = price
		it.SellNet = price
		it.SellShipping = 3
		it.BuyTime = "2026-03-02 09:00:00"
		it.SellTime = "2026-04-02 12:00:00"
	default: // 弃单
		it.BuyPrice = 700
		it.SellPrice = 900
		it.SellNet = 900
		it.BuyTime = "2026-03-03 09:00:00"
		it.SellTime = "2026-04-03 12:00:00"
		it.DiscardedAt = "2026-04-04 00:00:00"
	}
	it.derive()
	return it
}

// TestStatsAccumulatorInvariants 直接驱动纯计算：500 组随机账本，
// 验证恒等式在任意组合下都成立（不依赖数据库，跑得快、覆盖广）。
func TestStatsAccumulatorInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(20261215))
	now := time.Date(2026, 4, 15, 10, 0, 0, 0, time.Local)

	for iter := 0; iter < 500; iter++ {
		acc := newStatsAccumulator(nil, nil, now)
		n := rng.Intn(20)
		wantCount := 0
		for i := 0; i < n; i++ {
			it := buildItem(rng, int64(i+1), 0)
			if it.Kind != "discarded" && !isExternalGoods(it.Source) {
				wantCount++
			}
			acc.add(it)
		}
		s := acc.finish()

		if s.TotalCount != wantCount {
			t.Fatalf("iter %d: 记录数 %d，期望 %d", iter, s.TotalCount, wantCount)
		}
		if math.Abs(s.TotalProfit-round2(s.TotalSales-s.TotalCost)) > 0.02 {
			t.Fatalf("iter %d: 利润 %.2f ≠ 销售额 %.2f − 成本 %.2f", iter, s.TotalProfit, s.TotalSales, s.TotalCost)
		}
		if math.Abs(s.TotalCost-round2(s.TotalGoods+s.TotalShipping+s.TotalFee)) > 0.02 {
			t.Fatalf("iter %d: 成本 %.2f ≠ 货品 %.2f + 运费 %.2f + 服务费 %.2f",
				iter, s.TotalCost, s.TotalGoods, s.TotalShipping, s.TotalFee)
		}
		if math.Abs(s.SettledProfit-round2(s.SettledSales-s.SettledCost)) > 0.02 {
			t.Fatalf("iter %d: 完结利润 %.2f ≠ 完结成交 %.2f − 完结成本 %.2f",
				iter, s.SettledProfit, s.SettledSales, s.SettledCost)
		}
		if s.HoldingCost < -0.01 {
			t.Fatalf("iter %d: 在库成本为负 %.2f", iter, s.HoldingCost)
		}
		if s.PendingCount < 0 || s.SoldCount < 0 || s.DiscardedCount < 0 {
			t.Fatalf("iter %d: 计数为负 %+v", iter, s)
		}
		// 在库成本不应超过进货总额
		if s.HoldingCost > s.TotalInvest+0.01 {
			t.Fatalf("iter %d: 在库成本 %.2f 超过进货总额 %.2f", iter, s.HoldingCost, s.TotalInvest)
		}
	}
}
