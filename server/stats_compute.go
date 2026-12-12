package main

import "time"

// statsAccumulator 把统计口径从 HTTP 处理器里独立出来：
// 它不碰数据库、不写响应，只按顺序吃明细并维护合计。
// 好处是同一套口径可以被属性测试直接驱动（构造 Item 即可），
// 将来把汇总下推到 SQL 时也有一个可逐字段对照的参照实现。
type statsAccumulator struct {
	stats      Stats
	lots       []holdingLot
	deductions []holdingDeduction
	alloc      map[int64]float64
	settled    map[int64]bool
	today      string
	weekStart  string
	monthStart string
}

// newStatsAccumulator 固定「今天 / 本周 / 本月」的时间基准，避免统计过程中跨零点。
func newStatsAccumulator(alloc map[int64]float64, settled map[int64]bool, now time.Time) *statsAccumulator {
	if alloc == nil {
		alloc = map[int64]float64{}
	}
	if settled == nil {
		settled = map[int64]bool{}
	}
	return &statsAccumulator{
		alloc:      alloc,
		settled:    settled,
		today:      now.Format("2006-01-02"),
		weekStart:  now.AddDate(0, 0, -int((now.Weekday()+6)%7)).Format("2006-01-02"),
		monthStart: now.Format("2006-01") + "-01",
	}
}

// add 累加一条明细。顺序敏感：周 / 月 / 今日销售额先归档，再按单据类型记账。
func (a *statsAccumulator) add(it Item) {
	s := &a.stats

	// 弃单等于没录过：不进记录数、不进任何金额口径，但保留在库可查
	if it.Kind == "discarded" {
		s.DiscardedCount++
		return
	}
	// 寄卖 / 代采：货是别人的，不进任何利润 / 成本 / 运费 / 服务费口径
	if isExternalGoods(it.Source) {
		return
	}
	s.TotalCount++
	// 服务费（软件服务费 + 无忧卖）。若两条费率为 0 但到手价 < 成交价，
	// 用 成交价 − 到手价 反推总服务费（识别漏抓手续费行时的兜底，避免统计为 0）。
	feeAll := sellFeeTotal(it)
	// 周 / 月 / 今日销售额：按卖出时间归档，统计所有登记的卖单
	if it.HasSell && it.SellTime != "" {
		d := it.SellTime
		if len(d) >= 10 {
			d = d[:10]
		}
		if d == a.today {
			s.TodaySales += it.SellPrice
			s.TodayCount++
		}
		if d >= a.weekStart {
			s.WeekSales += it.SellPrice
		}
		if d >= a.monthStart {
			s.MonthSales += it.SellPrice
		}
	}

	switch it.Kind {
	case "purchase":
		// 经营口径：进货不算已售成本，只有卖出去才结转。
		// 在库先记全部有效采购，最后再按卖单实际成本冲减。
		gross := it.BuyPrice + it.BuyShipping
		s.TotalInvest += gross
		if it.SettledAt == "" && gross > 0 {
			a.lots = append(a.lots, holdingLot{
				ID: it.ID, Product: it.Product, Norm: itemProductNorm(it),
				Gross: round2(gross), BuyTime: it.BuyTime, AgeBand: holdingAgeBand(it.BuyTime),
			})
		}
	case "sale":
		// 销售额取成交价；已售成本 = 这一单带走的货品成本 + 卖运费 + 服务费。
		qty := it.Quantity
		if qty < 1 {
			qty = 1
		}
		goods := round2(effectiveUnitCost(it, a.alloc) * float64(qty))
		s.TotalSales += it.SellPrice
		s.TotalNet += it.SellNet
		s.TotalPrice += it.SellPrice
		s.TotalFee += feeAll
		s.TotalWuyouFee += it.SellWuyouFee
		s.TotalGoods += goods
		s.TotalShipping += it.SellShipping
		s.TotalCost += goods + it.SellShipping + feeAll
		s.SoldCount++
		if !it.CostFree {
			deduct := 0.0
			if it.UnitCost > 0 {
				deduct = round2(it.UnitCost * float64(qty))
			} else if v, ok := a.alloc[it.ID]; ok {
				deduct = round2(v * float64(qty))
			}
			if deduct > 0 {
				a.deductions = append(a.deductions, holdingDeduction{
					ParentID: it.ParentID, Norm: itemProductNorm(it), Amount: deduct, SellTime: it.SellTime,
				})
			}
		}
	case "standalone":
		// 独立完整记录（旧数据 / 两侧一起填）
		s.TotalSales += it.SellPrice
		s.TotalNet += it.SellNet
		s.TotalPrice += it.SellPrice
		s.TotalFee += feeAll
		s.TotalWuyouFee += it.SellWuyouFee
		s.TotalCost += it.BuyPrice + it.BuyShipping + it.SellShipping + feeAll
		s.TotalGoods += it.BuyPrice
		s.TotalShipping += it.BuyShipping + it.SellShipping
		s.TotalInvest += it.BuyPrice + it.BuyShipping
		s.SoldCount++
	}

	// 完成单净利润：算「已完结联单」内的明细 + 成本已经说得清的卖单（自动结算）。
	// 以前只认联单完结，散卖单填了成本也不进这个口径，用户得为了看一眼完结利润去包联单；
	// 现在卖单只要成本明确就直接算，联单仍然管「一批货一起完结」的场景。
	if a.settled[it.ID] {
		switch it.Kind {
		case "purchase":
			s.SettledCost += it.BuyPrice + it.BuyShipping
		case "sale":
			// 完结成交额取「卖单到手价」——到手价里已经扣过服务费、无忧卖和卖运费，
			// 所以完结成本只再减联单里买单的买价+买运费，不重复扣费。
			s.SettledSales += it.SellNet
			s.SettledNet += it.SellNet
			s.SettledSold++
		case "standalone":
			s.SettledSales += it.SellNet
			s.SettledNet += it.SellNet
			s.SettledCost += it.BuyPrice + it.BuyShipping
			s.SettledSold++
		}
	} else if autoSettled(it) && !a.settled[it.ParentID] {
		// 自带成本的卖单：到手价进完结成交额，成本按这单带走的货品成本算。
		// 父买单已经在完结联单里时跳过，那份成本由联单统一结，避免重复计。
		sq := it.Quantity
		if sq < 1 {
			sq = 1
		}
		s.SettledSales += it.SellNet
		s.SettledNet += it.SellNet
		s.SettledSold++
		if it.Kind == "standalone" {
			s.SettledCost += it.BuyPrice + it.BuyShipping
		} else {
			s.SettledCost += round2(effectiveUnitCost(it, a.alloc) * float64(sq))
		}
	}
}

// finish 结算在库批次（按卖单冲减采购成本）并做最终四舍五入。
// 口径自洽：销售额用成交总额（未扣费），完全成本 = 货品 + 运费 + 服务费，
// 因此利润不会因为加了服务费而重复扣减。
func (a *statsAccumulator) finish() Stats {
	s := a.stats
	lots := applyHoldingDeductions(a.lots, a.deductions)
	for _, lot := range lots {
		if lot.Remaining <= 0.005 {
			continue
		}
		s.PendingCount++
		s.HoldingCost += lot.Remaining
		switch lot.AgeBand {
		case 1:
			s.Stock60 += lot.Remaining
		case 2:
			s.Stock90 += lot.Remaining
		case 3:
			s.StockOld += lot.Remaining
		default:
			s.Stock30 += lot.Remaining
		}
	}

	s.TotalProfit = round2(s.TotalSales - s.TotalCost)
	s.TotalSales = round2(s.TotalSales)
	s.TotalNet = round2(s.TotalNet)
	s.TotalCost = round2(s.TotalCost)
	s.TotalFee = round2(s.TotalFee)
	s.TotalPrice = round2(s.TotalPrice)
	s.HoldingCost = round2(s.HoldingCost)
	s.TotalShipping = round2(s.TotalShipping)
	s.TotalWuyouFee = round2(s.TotalWuyouFee)
	s.TotalGoods = round2(s.TotalGoods)
	s.TotalInvest = round2(s.TotalInvest)
	s.Stock30 = round2(s.Stock30)
	s.Stock60 = round2(s.Stock60)
	s.Stock90 = round2(s.Stock90)
	s.StockOld = round2(s.StockOld)
	s.SettledSales = round2(s.SettledSales)
	s.SettledCost = round2(s.SettledCost)
	s.SettledNet = round2(s.SettledNet)
	s.SettledProfit = round2(s.SettledSales - s.SettledCost)
	s.TodaySales = round2(s.TodaySales)
	s.WeekSales = round2(s.WeekSales)
	s.MonthSales = round2(s.MonthSales)
	if s.TotalSales > 0 {
		s.ProfitMargin = round2(s.TotalProfit / s.TotalSales * 100)
	}
	if s.SoldCount > 0 {
		s.AvgProfit = round2(s.TotalProfit / float64(s.SoldCount))
	}
	return s
}
