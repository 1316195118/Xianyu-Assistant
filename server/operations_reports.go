package main

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// opsCashflowMonth 表示一个自然月内的实际采购支出和销售回款。
type opsCashflowMonth struct {
	Month           string  `json:"month"`
	PurchaseOutflow float64 `json:"purchase_outflow"`
	SalesInflow     float64 `json:"sales_inflow"`
	NetCashflow     float64 `json:"net_cashflow"`
	PurchaseCount   int     `json:"purchase_count"`
	SalesCount      int     `json:"sales_count"`
}

// opsCashflowSummary 汇总报告期现金流和当前库存资金占用。
type opsCashflowSummary struct {
	Inflow      float64 `json:"inflow"`
	Outflow     float64 `json:"outflow"`
	Net         float64 `json:"net"`
	Holding     float64 `json:"holding"`
	Holding30   float64 `json:"holding_30"`
	Holding60   float64 `json:"holding_60"`
	Holding90   float64 `json:"holding_90"`
	HoldingOld  float64 `json:"holding_old"`
	StockLots   int     `json:"stock_lots"`
	RangeStart  string  `json:"range_start"`
	RangeEnd    string  `json:"range_end"`
	GeneratedAt string  `json:"generated_at"`
}

// reportNow 是报表口径的「当前时间」。默认取系统时钟；
// 黄金快照测试会把它冻结在固定时刻，否则「最近 N 个月」的桶标签
// 每跨一个自然月就整体平移一格，快照会在每月 1 号无端变红。
var reportNow = time.Now

// reportMonthCount 解析现金流报告月份数，限制在 1 到 24 个月。
func reportMonthCount(raw string) int {
	n, _ := strconv.Atoi(raw)
	if n <= 0 {
		n = 12
	}
	if n > 24 {
		n = 24
	}
	return n
}

// itemMonth 从交易时间中提取 YYYY-MM；无效时间返回空串。
func itemMonth(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 7 {
		return ""
	}
	return value[:7]
}

// collectHoldingInputs 只做内存派生，产出「未冲减的采购批次」和「卖单扣减」。
//
// 与 applyHoldingDeductions 分开是为了让调用方按需只冲减一次：
// 之前批次利润里先 buildHoldingLots 丢掉了冲减结果，又重新构造一遍批次再冲减第二次，
// 同一份数据算了两遍。拆开之后两条路径共用同一份输入，结果必然一致。
func collectHoldingInputs(items []Item, alloc map[int64]float64) ([]holdingLot, []holdingDeduction) {
	lots := []holdingLot{}
	deductions := []holdingDeduction{}
	for _, it := range items {
		if it.Kind == "discarded" || isExternalGoods(it.Source) {
			continue
		}
		switch it.Kind {
		case "purchase":
			gross := round2(it.BuyPrice + it.BuyShipping)
			if it.SettledAt == "" && gross > 0 {
				lots = append(lots, holdingLot{
					ID: it.ID, Product: it.Product, Norm: itemProductNorm(it),
					Gross: gross, BuyTime: it.BuyTime, AgeBand: holdingAgeBand(it.BuyTime),
				})
			}
		case "sale":
			if it.CostFree {
				continue
			}
			qty := it.Quantity
			if qty < 1 {
				qty = 1
			}
			amount := round2(effectiveUnitCost(it, alloc) * float64(qty))
			if amount > 0 {
				deductions = append(deductions, holdingDeduction{
					ParentID: it.ParentID, Norm: itemProductNorm(it),
					Amount: amount, SellTime: it.SellTime,
				})
			}
		}
	}
	return lots, deductions
}

// buildHoldingLots 按现有业务口径计算采购剩余成本和卖单扣减，只做内存派生。
func buildHoldingLots(items []Item, alloc map[int64]float64) ([]holdingLot, []holdingDeduction) {
	lots, deductions := collectHoldingInputs(items, alloc)
	return applyHoldingDeductions(lots, deductions), deductions
}

// handleOperationsCashflow 返回最近月份的真实收支和当前库存资金占用。
func handleOperationsCashflow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	sid := shopID(r)
	items, err := loadShopItems(sid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取现金流数据失败")
		return
	}
	// 明细已经整店读进内存，分摊直接复用，避免再扫一遍 items 表。
	alloc, err := groupAllocFromItems(sid, items)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取联单成本失败")
		return
	}
	months := reportMonthCount(r.URL.Query().Get("months"))
	now := reportNow()
	labels := make([]string, 0, months)
	byMonth := map[string]*opsCashflowMonth{}
	for i := months - 1; i >= 0; i-- {
		label := now.AddDate(0, -i, 0).Format("2006-01")
		labels = append(labels, label)
		byMonth[label] = &opsCashflowMonth{Month: label}
	}
	for _, it := range items {
		if it.Kind == "discarded" || isExternalGoods(it.Source) {
			continue
		}
		if it.Kind == "purchase" || it.Kind == "standalone" {
			if bucket := byMonth[itemMonth(it.BuyTime)]; bucket != nil {
				amount := it.BuyPrice + it.BuyShipping
				if amount > 0 {
					bucket.PurchaseOutflow += amount
					bucket.PurchaseCount++
				}
			}
		}
		if (it.Kind == "sale" || it.Kind == "standalone") && it.HasSell {
			if bucket := byMonth[itemMonth(it.SellTime)]; bucket != nil && it.SellNet > 0 {
				bucket.SalesInflow += it.SellNet
				bucket.SalesCount++
			}
		}
	}
	lots, _ := buildHoldingLots(items, alloc)
	summary := opsCashflowSummary{
		RangeStart: labels[0], RangeEnd: labels[len(labels)-1],
		GeneratedAt: nowStr(),
	}
	out := make([]opsCashflowMonth, 0, months)
	for _, label := range labels {
		row := byMonth[label]
		row.PurchaseOutflow = round2(row.PurchaseOutflow)
		row.SalesInflow = round2(row.SalesInflow)
		row.NetCashflow = round2(row.SalesInflow - row.PurchaseOutflow)
		summary.Outflow += row.PurchaseOutflow
		summary.Inflow += row.SalesInflow
		out = append(out, *row)
	}
	summary.Net = round2(summary.Inflow - summary.Outflow)
	for _, lot := range lots {
		if lot.Remaining <= 0.005 {
			continue
		}
		summary.StockLots++
		summary.Holding += lot.Remaining
		switch lot.AgeBand {
		case 1:
			summary.Holding60 += lot.Remaining
		case 2:
			summary.Holding90 += lot.Remaining
		case 3:
			summary.HoldingOld += lot.Remaining
		default:
			summary.Holding30 += lot.Remaining
		}
	}
	summary.Inflow = round2(summary.Inflow)
	summary.Outflow = round2(summary.Outflow)
	summary.Holding = round2(summary.Holding)
	summary.Holding30 = round2(summary.Holding30)
	summary.Holding60 = round2(summary.Holding60)
	summary.Holding90 = round2(summary.Holding90)
	summary.HoldingOld = round2(summary.HoldingOld)
	writeJSON(w, map[string]interface{}{"items": out, "summary": summary})
}

// supplierBatchRow 表示一个采购批次的库存、回款和归因利润。
type supplierBatchRow struct {
	ID            int64   `json:"id"`
	Product       string  `json:"product"`
	OrderNo       string  `json:"order_no"`
	BatchNo       string  `json:"batch_no"`
	Supplier      string  `json:"supplier"`
	BuyTime       string  `json:"buy_time"`
	AgeDays       int     `json:"age_days"`
	Quantity      int     `json:"quantity"`
	LandedCost    float64 `json:"landed_cost"`
	RemainingCost float64 `json:"remaining_cost"`
	Revenue       float64 `json:"revenue"`
	GoodsCost     float64 `json:"goods_cost"`
	Fees          float64 `json:"fees"`
	Shipping      float64 `json:"shipping"`
	Profit        float64 `json:"profit"`
	Margin        float64 `json:"margin"`
	SalesCount    int     `json:"sales_count"`
	RemainingQty  float64 `json:"remaining_qty"`
}

// supplierAggregateRow 汇总同一供应商的批次成本、库存和利润。
type supplierAggregateRow struct {
	Supplier       string  `json:"supplier"`
	BatchCount     int     `json:"batch_count"`
	ActiveBatches  int     `json:"active_batches"`
	LandedCost     float64 `json:"landed_cost"`
	RemainingCost  float64 `json:"remaining_cost"`
	Revenue        float64 `json:"revenue"`
	Profit         float64 `json:"profit"`
	Margin         float64 `json:"margin"`
	AvgHoldingDays float64 `json:"avg_holding_days"`
}

type supplierBatchAccumulator struct {
	revenue       float64
	goodsCost     float64
	fees          float64
	shipping      float64
	salesCount    int
	remainingCost float64
}

// loadPurchaseLotMeta 读取当前店铺的供应商和批次备注。
func loadPurchaseLotMeta(sid int64) (map[int64]opsLot, error) {
	rows, err := db.Query(`SELECT item_id,batch_no,supplier,note,updated_at
        FROM purchase_lot_meta WHERE shop_id=?`, sid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]opsLot{}
	for rows.Next() {
		var id int64
		var batchNo, supplier, note, updatedAt string
		if err := rows.Scan(&id, &batchNo, &supplier, &note, &updatedAt); err != nil {
			return nil, err
		}
		out[id] = opsLot{
			BatchNo: batchNo, Supplier: supplier, Note: note, UpdatedAt: updatedAt,
		}
	}
	return out, rows.Err()
}

// loadItemGroupIDs 返回明细到联单的映射，供无 parent_id 的联单卖单归因。
func loadItemGroupIDs(sid int64) (map[int64]int64, error) {
	rows, err := db.Query(`SELECT gi.item_id,gi.group_id
        FROM group_items gi JOIN link_groups g ON g.id=gi.group_id
        WHERE g.shop_id=?`, sid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var itemID, groupID int64
		if err := rows.Scan(&itemID, &groupID); err != nil {
			return nil, err
		}
		out[itemID] = groupID
	}
	return out, rows.Err()
}

// batchReportCutoff 解析批次分析周期；months=0 表示全部历史。
func batchReportCutoff(raw string) string {
	if strings.TrimSpace(raw) == "0" || strings.EqualFold(raw, "all") {
		return ""
	}
	months := reportMonthCount(raw)
	return reportNow().AddDate(0, -months, 0).Format("2006-01-02")
}

// handleOperationsSupplierProfit 按供应商和采购批次归因成本、回款与利润。
func handleOperationsSupplierProfit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	sid := shopID(r)
	items, err := loadShopItems(sid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取批次数据失败")
		return
	}
	// 同上：批次利润已经把明细读进来了，分摊复用同一份快照。
	alloc, err := groupAllocFromItems(sid, items)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取批次成本失败")
		return
	}
	meta, err := loadPurchaseLotMeta(sid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取供应商信息失败")
		return
	}
	itemGroups, err := loadItemGroupIDs(sid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取联单批次关系失败")
		return
	}

	purchases := map[int64]Item{}
	groupPurchases := map[int64][]int64{}
	for _, it := range items {
		if it.Kind != "purchase" || it.DiscardedAt != "" || isExternalGoods(it.Source) {
			continue
		}
		purchases[it.ID] = it
		if groupID := itemGroups[it.ID]; groupID > 0 {
			groupPurchases[groupID] = append(groupPurchases[groupID], it.ID)
		}
	}
	accumulators := map[int64]*supplierBatchAccumulator{}
	getAcc := func(id int64) *supplierBatchAccumulator {
		if accumulators[id] == nil {
			accumulators[id] = &supplierBatchAccumulator{}
		}
		return accumulators[id]
	}
	unattributedSales := 0
	for _, it := range items {
		if it.Kind != "sale" || it.DiscardedAt != "" || isExternalGoods(it.Source) {
			continue
		}
		purchaseID := it.ParentID
		if purchases[purchaseID].ID == 0 {
			if ids := groupPurchases[itemGroups[it.ID]]; len(ids) == 1 {
				purchaseID = ids[0]
			} else {
				purchaseID = 0
			}
		}
		if purchaseID <= 0 {
			if it.SellPrice > 0 || it.SellNet > 0 {
				unattributedSales++
			}
			continue
		}
		qty := it.Quantity
		if qty < 1 {
			qty = 1
		}
		acc := getAcc(purchaseID)
		acc.revenue += it.SellPrice
		acc.goodsCost += round2(effectiveUnitCost(it, alloc) * float64(qty))
		acc.fees += sellFeeTotal(it)
		acc.shipping += it.SellShipping
		acc.salesCount++
	}

	// 只构造一次批次与扣减，也只冲减一次。
	// 之前先把冲减结果丢掉、再重建批次冲减一遍，多算一次且两处口径容易走偏。
	allLots, deductions := collectHoldingInputs(items, alloc)
	allLots = applyHoldingDeductions(allLots, deductions)
	remaining := map[int64]float64{}
	for _, lot := range allLots {
		remaining[lot.ID] = lot.Remaining
	}
	cutoff := batchReportCutoff(r.URL.Query().Get("months"))
	batches := []supplierBatchRow{}
	for id, it := range purchases {
		if cutoff != "" && itemMonth(it.BuyTime) < cutoff[:7] {
			continue
		}
		gross := round2(it.BuyPrice + it.BuyShipping)
		rem := remaining[id]
		if it.SettledAt != "" {
			rem = 0
		}
		acc := accumulators[id]
		if acc == nil {
			acc = &supplierBatchAccumulator{}
		}
		m := meta[id]
		supplier := strings.TrimSpace(m.Supplier)
		if supplier == "" {
			supplier = "未标注供应商"
		}
		batchNo := strings.TrimSpace(m.BatchNo)
		if batchNo == "" {
			batchNo = "未编号批次"
		}
		qty := it.Quantity
		if qty < 1 {
			qty = 1
		}
		remQty := 0.0
		if gross > 0 {
			remQty = float64(qty) * rem / gross
		}
		profit := round2(acc.revenue - acc.goodsCost - acc.fees - acc.shipping)
		margin := 0.0
		if acc.revenue > 0 {
			margin = round2(profit / acc.revenue * 100)
		}
		batches = append(batches, supplierBatchRow{
			ID: id, Product: itemDisplayName(it), OrderNo: it.BuyOrderNo,
			BatchNo: batchNo, Supplier: supplier, BuyTime: it.BuyTime,
			AgeDays: opsAgeDays(it.BuyTime), Quantity: qty, LandedCost: gross,
			RemainingCost: round2(rem), Revenue: round2(acc.revenue),
			GoodsCost: round2(acc.goodsCost), Fees: round2(acc.fees),
			Shipping: round2(acc.shipping), Profit: profit, Margin: margin,
			SalesCount: acc.salesCount, RemainingQty: round2(remQty),
		})
	}
	sort.SliceStable(batches, func(i, j int) bool {
		if batches[i].Profit == batches[j].Profit {
			return batches[i].BuyTime > batches[j].BuyTime
		}
		return batches[i].Profit > batches[j].Profit
	})

	supplierMap := map[string]*supplierAggregateRow{}
	for _, row := range batches {
		s := supplierMap[row.Supplier]
		if s == nil {
			s = &supplierAggregateRow{Supplier: row.Supplier}
			supplierMap[row.Supplier] = s
		}
		s.BatchCount++
		if row.RemainingCost > 0.005 {
			s.ActiveBatches++
		}
		s.LandedCost += row.LandedCost
		s.RemainingCost += row.RemainingCost
		s.Revenue += row.Revenue
		s.Profit += row.Profit
		s.AvgHoldingDays += float64(row.AgeDays) * row.RemainingCost
	}
	suppliers := make([]supplierAggregateRow, 0, len(supplierMap))
	for _, row := range supplierMap {
		if row.Revenue > 0 {
			row.Margin = round2(row.Profit / row.Revenue * 100)
		}
		if row.RemainingCost > 0 {
			row.AvgHoldingDays = round2(row.AvgHoldingDays / row.RemainingCost)
		}
		row.LandedCost = round2(row.LandedCost)
		row.RemainingCost = round2(row.RemainingCost)
		row.Revenue = round2(row.Revenue)
		row.Profit = round2(row.Profit)
		suppliers = append(suppliers, *row)
	}
	sort.SliceStable(suppliers, func(i, j int) bool {
		if suppliers[i].Profit == suppliers[j].Profit {
			return suppliers[i].Revenue > suppliers[j].Revenue
		}
		return suppliers[i].Profit > suppliers[j].Profit
	})
	active, holding, revenue, profit := 0, 0.0, 0.0, 0.0
	for _, row := range batches {
		if row.RemainingCost > 0.005 {
			active++
		}
		holding += row.RemainingCost
		revenue += row.Revenue
		profit += row.Profit
	}
	writeJSON(w, map[string]interface{}{
		"batches":   batches,
		"suppliers": suppliers,
		"summary": map[string]interface{}{
			"batches": len(batches), "active_batches": active,
			"suppliers": len(suppliers), "holding": round2(holding),
			"revenue": round2(revenue), "profit": round2(profit),
			"unattributed_sales": unattributedSales,
			"generated_at":       nowStr(),
		},
	})
}
