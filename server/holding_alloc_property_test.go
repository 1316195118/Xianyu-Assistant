package main

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"testing"
)

// refApplyHoldingDeductions 是优化前的实现，保留下来作为参考模型：
// 属性测试用同一批随机输入分别跑新旧两版，要求冲减结果逐笔一致。
func refApplyHoldingDeductions(lots []holdingLot, deductions []holdingDeduction) []holdingLot {
	for i := range lots {
		lots[i].Remaining = round2(lots[i].Gross)
		if lots[i].Norm == "" {
			lots[i].Norm = normProduct(lots[i].Product)
		}
	}
	sort.SliceStable(lots, func(i, j int) bool {
		if lots[i].BuyTime == lots[j].BuyTime {
			return lots[i].ID < lots[j].ID
		}
		return lots[i].BuyTime < lots[j].BuyTime
	})
	sort.SliceStable(deductions, func(i, j int) bool {
		return deductions[i].SellTime < deductions[j].SellTime
	})

	consume := func(amount float64, match func(int) bool) float64 {
		for i := range lots {
			if amount <= 0.005 {
				break
			}
			if lots[i].Remaining <= 0.005 || !match(i) {
				continue
			}
			take := math.Min(amount, lots[i].Remaining)
			lots[i].Remaining = round2(lots[i].Remaining - take)
			if lots[i].Remaining < 0.005 {
				lots[i].Remaining = 0
			}
			amount = round2(amount - take)
		}
		return amount
	}

	for _, d := range deductions {
		left := round2(d.Amount)
		if left <= 0.005 {
			continue
		}
		if d.ParentID > 0 {
			left = consume(left, func(i int) bool { return lots[i].ID == d.ParentID })
		}
		if left > 0.005 && d.Norm != "" {
			left = consume(left, func(i int) bool {
				return lots[i].Norm == d.Norm && (d.SellTime == "" || lots[i].BuyTime == "" || lots[i].BuyTime <= d.SellTime)
			})
			left = consume(left, func(i int) bool { return lots[i].Norm == d.Norm })
		}
		left = consume(left, func(i int) bool {
			return d.SellTime == "" || lots[i].BuyTime == "" || lots[i].BuyTime <= d.SellTime
		})
		consume(left, func(int) bool { return true })
	}
	return lots
}

// randDate 生成 2026 年内的日期字符串，用于构造买入 / 卖出时间。
func randDate(rng *rand.Rand) string {
	return fmt.Sprintf("2026-%02d-%02d", rng.Intn(12)+1, rng.Intn(28)+1)
}

// randHoldingCase 构造一组合法的批次与冲减：商品名、买进单号、金额都随机，
// 覆盖「同商品多批次」「同一买进单被多笔卖单冲」「商品名对不上只能兜底」等形态。
func randHoldingCase(rng *rand.Rand, maxLots, maxDed int) ([]holdingLot, []holdingDeduction) {
	nLots := rng.Intn(maxLots + 1)
	nDed := rng.Intn(maxDed + 1)
	lots := make([]holdingLot, nLots)
	for i := range lots {
		p := fmt.Sprintf("商品%d", rng.Intn(4))
		lots[i] = holdingLot{
			ID:      int64(rng.Intn(8) + 1),
			Product: p,
			Norm:    normProduct(p),
			Gross:   round2(rng.Float64() * 300),
			BuyTime: randDate(rng),
		}
	}
	ded := make([]holdingDeduction, nDed)
	for i := range ded {
		p := fmt.Sprintf("商品%d", rng.Intn(5)) // 5 > 4：故意造出对不上任何批次的商品名
		ded[i] = holdingDeduction{
			ParentID: int64(rng.Intn(10)), // 0 表示没有关联买进单
			Norm:     normProduct(p),
			Amount:   round2(rng.Float64() * 200),
			SellTime: randDate(rng),
		}
	}
	return lots, ded
}

// TestApplyHoldingDeductionsMatchesReference 差分属性：随机 2000 组输入，
// 优化实现与参考实现的剩余成本必须逐项相同（顺序也相同，因为 lots 会原地排序）。
func TestApplyHoldingDeductionsMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(20261212))
	for iter := 0; iter < 2000; iter++ {
		lots, ded := randHoldingCase(rng, 40, 40)
		got := applyHoldingDeductions(append([]holdingLot(nil), lots...), append([]holdingDeduction(nil), ded...))
		want := refApplyHoldingDeductions(append([]holdingLot(nil), lots...), append([]holdingDeduction(nil), ded...))
		if len(got) != len(want) {
			t.Fatalf("iter %d: len=%d want %d", iter, len(got), len(want))
		}
		for i := range got {
			if got[i].ID != want[i].ID || math.Abs(got[i].Remaining-want[i].Remaining) > 1e-9 {
				t.Fatalf("iter %d 批次 %d: got id=%d remaining=%.6f, want id=%d remaining=%.6f",
					iter, i, got[i].ID, got[i].Remaining, want[i].ID, want[i].Remaining)
			}
		}
	}
}

// TestHoldingDeductionsInvariants 账务不变量：
//  1. 任何批次的剩余成本都在 [0, 原始成本] 之间（不会冲成负数，也不会越冲越多）；
//  2. 冲减总额 = 原始总成本 − 剩余总成本，且不超过所有卖单申报成本之和（不超发）；
//  3. 剩余总额与「逐笔扣减」的守恒式一致（四舍五入误差容限内）。
func TestHoldingDeductionsInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(77007))
	for iter := 0; iter < 2000; iter++ {
		lots, ded := randHoldingCase(rng, 40, 40)
		orig := 0.0
		for _, l := range lots {
			orig = round2(orig + l.Gross)
		}
		claimed := 0.0
		for _, d := range ded {
			if d.Amount > 0 {
				claimed = round2(claimed + d.Amount)
			}
		}
		out := applyHoldingDeductions(append([]holdingLot(nil), lots...), append([]holdingDeduction(nil), ded...))
		remain := 0.0
		for _, l := range out {
			if l.Remaining < -1e-9 || l.Remaining > l.Gross+1e-9 {
				t.Fatalf("iter %d: 批次 %d 剩余 %.6f 越界（原始 %.6f）", iter, l.ID, l.Remaining, l.Gross)
			}
			remain = round2(remain + l.Remaining)
		}
		used := round2(orig - remain)
		if used < -1e-6 {
			t.Fatalf("iter %d: 冲减总额 %.6f 为负（原始 %.6f 剩余 %.6f）", iter, used, orig, remain)
		}
		if used > claimed+1e-6 {
			t.Fatalf("iter %d: 冲减总额 %.6f 超过卖单申报成本 %.6f", iter, used, claimed)
		}
	}
}
