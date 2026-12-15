package main

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ============================================================
// 月结快照与变动解释
// ============================================================
//
// 目的：月底把当月经营结果「拍一张照片」存下来，之后看报表时能回答两件事：
//  1. 这个月的利润、销售额、成本到底是多少（不随后来补录的历史单据变动而漂移）；
//  2. 和上个月比，变化主要来自哪里（销量、单价、成本率、费用率各贡献多少）。
//
// 设计取舍：
//   - 快照是「当时算出来的值」，存下来就不再重算。之后即使补录了上月单据，
//     历史快照也不会变——这正是月结该有的性质（账已结，不许改）。
//   - 变动解释只做「贡献度拆解」，不做因果断言。数字算得出来，说人话解释。
//   - 快照按 shop_id 隔离；同一店铺同一月份只保留一条（重复拍覆盖）。

// monthlySnapshot 是某月的一张月结快照。
type monthlySnapshot struct {
	ID        int64   `json:"id"`
	Month     string  `json:"month"`      // YYYY-MM
	Sales     float64 `json:"sales"`      // 销售额
	Net       float64 `json:"net"`        // 到手合计
	Cost      float64 `json:"cost"`       // 完全成本
	Profit    float64 `json:"profit"`     // 利润
	Goods     float64 `json:"goods"`      // 货品成本
	Shipping  float64 `json:"shipping"`   // 运费
	Fee       float64 `json:"fee"`        // 手续费合计
	SoldCount int     `json:"sold_count"` // 成交单数
	// 派生指标也存下来：月结的意义就是「当时的结论」。
	Margin    float64 `json:"margin"`     // 利润率 %
	AvgProfit float64 `json:"avg_profit"` // 单均利润
	Note      string  `json:"note"`
	CreatedAt string  `json:"created_at"`
}

// ensureMonthlySnapshotsTable 建月结快照表。幂等。
func ensureMonthlySnapshotsTable() {
	db.Exec(`CREATE TABLE IF NOT EXISTS monthly_snapshots (
        id         INTEGER PRIMARY KEY AUTOINCREMENT,
        shop_id    INTEGER NOT NULL DEFAULT 1,
        month      TEXT NOT NULL,
        sales      REAL NOT NULL DEFAULT 0,
        net        REAL NOT NULL DEFAULT 0,
        cost       REAL NOT NULL DEFAULT 0,
        profit     REAL NOT NULL DEFAULT 0,
        goods      REAL NOT NULL DEFAULT 0,
        shipping   REAL NOT NULL DEFAULT 0,
        fee        REAL NOT NULL DEFAULT 0,
        sold_count INTEGER NOT NULL DEFAULT 0,
        margin     REAL NOT NULL DEFAULT 0,
        avg_profit REAL NOT NULL DEFAULT 0,
        note       TEXT NOT NULL DEFAULT '',
        created_at TEXT NOT NULL,
        updated_at TEXT NOT NULL
    )`)
	// 一店一月一条：重复拍就是覆盖（账结完发现算错了，重拍一次是常态）。
	db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_monthly_snapshots_shop_month
        ON monthly_snapshots(shop_id, month)`)
}

// monthStats 是某月的原始汇总（从明细直接算，与快照无关）。
type monthStats struct {
	Sales     float64
	Net       float64
	Cost      float64
	Goods     float64
	Shipping  float64
	Fee       float64
	SoldCount int
}

// computeMonthStats 按明细算某个月的经营汇总。
//
// 口径与首页统计保持一致：
//   - 只看有成交的月份（sale / standalone），买入单本身不产生销售额；
//   - 弃单与寄卖/代采不计入；
//   - 成本 = 货品成本 + 卖运费 + 手续费；
//   - 联单内卖单的成本仍走分摊（与首页同一套 alloc）。
func computeMonthStats(sid int64, month string) (monthStats, error) {
	var out monthStats
	items, err := loadShopItems(sid)
	if err != nil {
		return out, err
	}
	alloc, err := groupAllocFromItems(sid, items)
	if err != nil {
		return out, err
	}
	for _, it := range items {
		if it.Kind == "discarded" || isExternalGoods(it.Source) {
			continue
		}
		if it.Kind != "sale" && it.Kind != "standalone" {
			continue
		}
		d := it.DealTime
		if len(d) < 7 || d[:7] != month {
			continue
		}
		qty := it.Quantity
		if qty < 1 {
			qty = 1
		}
		sales := it.SellPrice
		net := it.SellNet
		fee := sellFeeTotal(it)
		shipping := it.SellShipping
		goods := 0.0
		if !it.CostFree {
			if it.Kind == "sale" {
				goods = round2(effectiveUnitCost(it, alloc) * float64(qty))
			} else {
				goods = round2(it.BuyPrice + it.BuyShipping)
			}
		}
		out.Sales += sales
		out.Net += net
		out.Goods += goods
		out.Shipping += shipping
		out.Fee += fee
		out.Cost += goods + shipping + fee
		out.SoldCount++
	}
	out.Sales = round2(out.Sales)
	out.Net = round2(out.Net)
	out.Goods = round2(out.Goods)
	out.Shipping = round2(out.Shipping)
	out.Fee = round2(out.Fee)
	out.Cost = round2(out.Cost)
	return out, nil
}

// monthKey 校验并规范 YYYY-MM；空值返回当前月。
func monthKey(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Now().Format("2006-01"), true
	}
	if len(s) != 7 || s[4] != '-' {
		return "", false
	}
	if _, err := time.Parse("2006-01", s); err != nil {
		return "", false
	}
	return s, true
}

// prevMonth 返回上一个月的 YYYY-MM。
func prevMonth(month string) string {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return ""
	}
	return t.AddDate(0, -1, 0).Format("2006-01")
}

// loadSnapshot 读某店某月的快照；没有则返回 nil。
func loadSnapshot(sid int64, month string) *monthlySnapshot {
	var s monthlySnapshot
	err := db.QueryRow(`SELECT id, month, sales, net, cost, profit, goods, shipping, fee,
        sold_count, margin, avg_profit, note, created_at
        FROM monthly_snapshots WHERE shop_id=? AND month=?`, sid, month).
		Scan(&s.ID, &s.Month, &s.Sales, &s.Net, &s.Cost, &s.Profit, &s.Goods, &s.Shipping,
			&s.Fee, &s.SoldCount, &s.Margin, &s.AvgProfit, &s.Note, &s.CreatedAt)
	if err != nil {
		return nil
	}
	return &s
}

// buildSnapshotFromStats 由原始汇总造一条快照（不落库）。
func buildSnapshotFromStats(month string, st monthStats) monthlySnapshot {
	s := monthlySnapshot{
		Month: month, Sales: st.Sales, Net: st.Net, Cost: st.Cost,
		Goods: st.Goods, Shipping: st.Shipping, Fee: st.Fee, SoldCount: st.SoldCount,
	}
	s.Profit = round2(st.Sales - st.Cost)
	if st.Sales > 0 {
		s.Margin = round2(s.Profit / st.Sales * 100)
	}
	if st.SoldCount > 0 {
		s.AvgProfit = round2(s.Profit / float64(st.SoldCount))
	}
	return s
}

// saveSnapshot 写入或覆盖某店某月的快照。
func saveSnapshot(sid int64, s monthlySnapshot) (int64, error) {
	ts := nowStr()
	_, err := db.Exec(`INSERT INTO monthly_snapshots
        (shop_id, month, sales, net, cost, profit, goods, shipping, fee, sold_count,
         margin, avg_profit, note, created_at, updated_at)
        VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
        ON CONFLICT(shop_id, month) DO UPDATE SET
            sales=excluded.sales, net=excluded.net, cost=excluded.cost, profit=excluded.profit,
            goods=excluded.goods, shipping=excluded.shipping, fee=excluded.fee,
            sold_count=excluded.sold_count, margin=excluded.margin, avg_profit=excluded.avg_profit,
            note=excluded.note, updated_at=excluded.updated_at`,
		sid, s.Month, s.Sales, s.Net, s.Cost, s.Profit, s.Goods, s.Shipping, s.Fee,
		s.SoldCount, s.Margin, s.AvgProfit, s.Note, ts, ts)
	if err != nil {
		return 0, err
	}
	var id int64
	db.QueryRow("SELECT id FROM monthly_snapshots WHERE shop_id=? AND month=?", sid, s.Month).Scan(&id)
	return id, nil
}

// changeDriver 是变动解释里的一条贡献。
type changeDriver struct {
	Key     string  `json:"key"`
	Label   string  `json:"label"`
	Delta   float64 `json:"delta"`   // 该因素对利润变化的贡献额（正=拉高利润）
	Detail  string  `json:"detail"`  // 一句人话
	Percent float64 `json:"percent"` // 占总变化的比例（0 表示无法计算）
}

// explainProfitChange 把「本期利润 − 上期利润」拆成几个可解释的来源。
//
// 拆法（严格按恒等式，保证各分项加起来等于总变化）：
//
//	利润 = 销售额 − 货品成本 − 运费 − 手续费
//
// 于是：
//
//	Δ利润 = Δ销售额 − Δ货品成本 − Δ运费 − Δ手续费
//
// 「销售额变化」再按量价拆开：
//
//	Δ销售额 ≈ Δ单量 × 上期单均售价 + 本期单量 × Δ单均售价   （两级交互项归到价里）
//
// 这样四项之和恒等于总变化，不会出现「解释了 70% 还剩 30% 说不清」。
func explainProfitChange(cur, prev monthlySnapshot) []changeDriver {
	deltaProfit := round2(cur.Profit - prev.Profit)
	out := []changeDriver{}

	// 1) 销量（单量）贡献
	prevAvgPrice := 0.0
	if prev.SoldCount > 0 {
		prevAvgPrice = prev.Sales / float64(prev.SoldCount)
	}
	curAvgPrice := 0.0
	if cur.SoldCount > 0 {
		curAvgPrice = cur.Sales / float64(cur.SoldCount)
	}
	dCount := cur.SoldCount - prev.SoldCount
	volDelta := round2(float64(dCount) * prevAvgPrice)

	// 2) 价格贡献 = Δ销售额 − 销量贡献（保证两项加起来正好是 Δ销售额）
	dSales := round2(cur.Sales - prev.Sales)
	priceDelta := round2(dSales - volDelta)

	out = append(out,
		changeDriver{
			Key: "volume", Label: "成交单量", Delta: volDelta,
			Detail: formatDriverDetail("单量", float64(prev.SoldCount), float64(cur.SoldCount), "单",
				"按上期均价 " + f2(prevAvgPrice) + " 折算"),
		},
		changeDriver{
			Key: "price", Label: "单均售价", Delta: priceDelta,
			Detail: formatDriverDetail("单均售价", round2(prevAvgPrice), round2(curAvgPrice), "元",
				"本期成交 " + strconv.Itoa(cur.SoldCount) + " 单"),
		},
	)

	// 3) 成本三项：增加成本就是减少利润，所以取负号。
	out = append(out,
		changeDriver{
			Key: "goods", Label: "货品成本", Delta: round2(-(cur.Goods - prev.Goods)),
			Detail: formatDriverDetail("货品成本", prev.Goods, cur.Goods, "元", ""),
		},
		changeDriver{
			Key: "shipping", Label: "运费", Delta: round2(-(cur.Shipping - prev.Shipping)),
			Detail: formatDriverDetail("运费", prev.Shipping, cur.Shipping, "元", ""),
		},
		changeDriver{
			Key: "fee", Label: "平台手续费", Delta: round2(-(cur.Fee - prev.Fee)),
			Detail: formatDriverDetail("手续费", prev.Fee, cur.Fee, "元", ""),
		},
	)

	// 4) 恒等式自检：分项之和必须等于总变化，差 1 分钱以上说明拆法出了问题。
	sum := 0.0
	for _, d := range out {
		sum += d.Delta
	}
	sum = round2(sum)
	if round2(sum-deltaProfit) != 0 {
		out = append(out, changeDriver{
			Key: "rounding", Label: "四舍五入差额", Delta: round2(deltaProfit - sum),
			Detail: "分项按分四舍五入后与总额的差额",
		})
	}

	// 5) 各分项占总变化的比例，方便一眼看出「主要是谁变的」。
	for i := range out {
		if deltaProfit != 0 {
			out[i].Percent = round2(out[i].Delta / deltaProfit * 100)
		}
	}
	return out
}

// formatDriverDetail 生成「从 A 变到 B（说明）」这类人话。
func formatDriverDetail(name string, from, to float64, unit, extra string) string {
	s := name + " 从 " + f2(from) + " 变到 " + f2(to) + " " + unit
	if extra != "" {
		s += "（" + extra + "）"
	}
	return s
}

// handleMonthlySnapshot GET/POST /api/operations/monthly-snapshot
//
//	GET  ?month=YYYY-MM  读快照 + 当期实算 + 与上月对比的变动解释
//	POST {month, note}   给该月拍快照（已有则覆盖）
func handleMonthlySnapshot(w http.ResponseWriter, r *http.Request) {
	ensureMonthlySnapshotsTable()
	sid := shopID(r)
	switch r.Method {
	case http.MethodGet:
		month, ok := monthKey(r.URL.Query().Get("month"))
		if !ok {
			writeError(w, http.StatusBadRequest, "月份格式应为 YYYY-MM")
			return
		}
		live, err := computeMonthStats(sid, month)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "读取月度数据失败")
			return
		}
		liveSnap := buildSnapshotFromStats(month, live)
		saved := loadSnapshot(sid, month)

		// 上月对比：优先用上月快照（账已结就以结账时的数为准），没有快照就用实算。
		pm := prevMonth(month)
		var prevSnap monthlySnapshot
		prevSource := "live"
		if p := loadSnapshot(sid, pm); p != nil {
			prevSnap = *p
			prevSource = "snapshot"
		} else if pm != "" {
			if pst, e := computeMonthStats(sid, pm); e == nil {
				prevSnap = buildSnapshotFromStats(pm, pst)
			}
		}

		payload := map[string]interface{}{
			"month":       month,
			"snapshot":    saved,   // null 表示本月还没结
			"live":        liveSnap, // 现在实算是多少
			"is_settled":  saved != nil,
			"prev_month":  pm,
			"prev":        prevSnap,
			"prev_source": prevSource, // snapshot=已结账的数，live=现在实算
		}
		// 只有上月有数据才给变动解释，否则全是 100% 没有意义。
		if prevSnap.Month != "" && (prevSnap.Sales != 0 || prevSnap.SoldCount != 0) {
			payload["drivers"] = explainProfitChange(liveSnap, prevSnap)
			payload["profit_delta"] = round2(liveSnap.Profit - prevSnap.Profit)
		}
		writeJSON(w, payload)

	case http.MethodPost:
		var in struct {
			Month string `json:"month"`
			Note  string `json:"note"`
		}
		if !decodeJSONBody(w, r, &in, maxSmallJSONBody) {
			return
		}
		month, ok := monthKey(in.Month)
		if !ok {
			writeError(w, http.StatusBadRequest, "月份格式应为 YYYY-MM")
			return
		}
		live, err := computeMonthStats(sid, month)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "读取月度数据失败")
			return
		}
		snap := buildSnapshotFromStats(month, live)
		snap.Note = strings.TrimSpace(in.Note)
		id, err := saveSnapshot(sid, snap)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "保存月结快照失败")
			return
		}
		writeJSON(w, map[string]interface{}{"ok": true, "id": id, "month": month, "snapshot": snap})

	default:
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
	}
}

// handleMonthlySnapshots GET /api/operations/monthly-snapshots 列出已结月份。
func handleMonthlySnapshots(w http.ResponseWriter, r *http.Request) {
	ensureMonthlySnapshotsTable()
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	rows, err := db.Query(`SELECT id, month, sales, net, cost, profit, goods, shipping, fee,
        sold_count, margin, avg_profit, note, created_at
        FROM monthly_snapshots WHERE shop_id=? ORDER BY month DESC LIMIT 60`, shopID(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取月结历史失败")
		return
	}
	defer rows.Close()
	list := []monthlySnapshot{}
	for rows.Next() {
		var s monthlySnapshot
		if rows.Scan(&s.ID, &s.Month, &s.Sales, &s.Net, &s.Cost, &s.Profit, &s.Goods,
			&s.Shipping, &s.Fee, &s.SoldCount, &s.Margin, &s.AvgProfit, &s.Note, &s.CreatedAt) == nil {
			list = append(list, s)
		}
	}
	writeJSON(w, map[string]interface{}{"items": list})
}

// handleMonthlySnapshotByMonth DELETE /api/operations/monthly-snapshot/{month}
// 删除（作废）某月快照。只影响快照本身，不动任何明细。
func handleMonthlySnapshotByMonth(w http.ResponseWriter, r *http.Request) {
	ensureMonthlySnapshotsTable()
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	month, ok := monthKey(strings.TrimPrefix(r.URL.Path, "/api/operations/monthly-snapshot/"))
	if !ok {
		writeError(w, http.StatusBadRequest, "月份格式应为 YYYY-MM")
		return
	}
	res, err := db.Exec("DELETE FROM monthly_snapshots WHERE shop_id=? AND month=?", shopID(r), month)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "作废月结失败")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "该月份没有快照")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}
