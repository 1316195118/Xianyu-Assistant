package main

// 联单金额总览的对外分享：分享挂在联单里，每张联单一条独立链接。
//
// 设计取舍：
//   - 只暴露金额口径：联单标题 / 成交日期 / 卖出价 / 货品成本 / 手续费 / 运费 /
//     到手价 / 利润。买家昵称、订单号、备注、图片一律不进分享页——那不是账目口径，
//     而是交易对手的隐私。
//   - 令牌 32 字节随机数（base64url 43 字符），不可枚举；库里存明文是为了让用户
//     随时能在界面上把当前链接复制出来，代价是数据库泄露等同链接泄露，而链接本身
//     只含上面几个字段，风险可接受。
//   - 页面由服务端直接渲染 HTML：朋友点开就能看，不依赖 JS、不受 SPA 缓存影响，
//     也避免把一个带鉴权逻辑的前端包暴露在公网路径上。

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"html"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 分享链接默认有效期。到期后页面返回 410，用户可在界面上重新生成。
const shareLinkTTL = 7 * 24 * time.Hour

// createShareTable 创建公开联单分享令牌及其有效期配置表。
func createShareTable() error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS share_links (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  shop_id    INTEGER NOT NULL,
  group_id   INTEGER NOT NULL DEFAULT 0,  -- 分享挂在联单里；0=历史遗留的全店分享
  token      TEXT    NOT NULL UNIQUE,
  created_at TEXT    NOT NULL,
  expires_at TEXT    NOT NULL
)`)
	if err != nil {
		return err
	}
	// v1.2.9.2 的表没有 group_id 列，幂等补上（SQLite 不支持 ADD COLUMN IF NOT EXISTS）。
	var n int
	db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('share_links') WHERE name='group_id'").Scan(&n)
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE share_links ADD COLUMN group_id INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	// 一张联单只保留一条分享链接：重新生成时先删旧记录，旧链接立即失效。
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_share_links_shop_group ON share_links(shop_id, group_id)`)
	return err
}

func newShareToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// validShareToken 校验分享令牌的长度与字符集，挡住路径注入。
func validShareToken(t string) bool {
	if len(t) < 20 || len(t) > 64 {
		return false
	}
	for _, c := range t {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// 某张联单当前有效的分享链接；没有则返回空。
func currentShareLink(sid, gid int64) (token, createdAt, expiresAt string, ok bool) {
	row := db.QueryRow(`SELECT token, created_at, expires_at FROM share_links WHERE shop_id=? AND group_id=?`, sid, gid)
	if err := row.Scan(&token, &createdAt, &expiresAt); err != nil {
		return "", "", "", false
	}
	if shareExpired(expiresAt) {
		return "", "", "", false
	}
	return token, createdAt, expiresAt, true
}

func shareExpired(expiresAt string) bool {
	t, err := time.ParseInLocation("2006-01-02 15:04:05", expiresAt, time.Local)
	if err != nil {
		return true
	}
	return time.Now().After(t)
}

// handleShareGroups：登录态下管理某张联单的分享链接。
//
//	GET    ?group_id= 读取该联单当前链接（含完整 URL）
//	POST   {group_id} 生成新链接（该联单旧链接立刻失效）
//	DELETE ?group_id= 停止分享
func handleShareGroups(w http.ResponseWriter, r *http.Request) {
	sid := shopID(r)
	switch r.Method {
	case "GET":
		gid, ok := shareGroupID(w, r, sid, r.URL.Query().Get("group_id"))
		if !ok {
			return
		}
		token, created, expires, active := currentShareLink(sid, gid)
		out := map[string]interface{}{"active": active, "group_id": gid}
		if active {
			out["url"] = shareURL(r, token)
			out["created_at"] = created
			out["expires_at"] = expires
		}
		out["ttl_days"] = int(shareLinkTTL.Hours() / 24)
		writeJSON(w, out)
	case "POST":
		var in struct {
			GroupID int64 `json:"group_id"`
		}
		if !decodeJSONBody(w, r, &in, 512) {
			return
		}
		gid, ok := shareGroupID(w, r, sid, strconv.FormatInt(in.GroupID, 10))
		if !ok {
			return
		}
		token, err := newShareToken()
		if err != nil {
			writeServerError(w, "生成分享链接", err)
			return
		}
		now := time.Now()
		// 先删旧再插新：SQLite 单文件，这里无需事务也不会出现半条记录
		if _, err := db.Exec(`DELETE FROM share_links WHERE shop_id=? AND group_id=?`, sid, gid); err != nil {
			writeServerError(w, "重置分享链接", err)
			return
		}
		if _, err := db.Exec(
			`INSERT INTO share_links(shop_id, group_id, token, created_at, expires_at) VALUES(?,?,?,?,?)`,
			sid, gid, token, now.Format("2006-01-02 15:04:05"), now.Add(shareLinkTTL).Format("2006-01-02 15:04:05"),
		); err != nil {
			writeServerError(w, "保存分享链接", err)
			return
		}
		writeJSON(w, map[string]interface{}{
			"active":     true,
			"group_id":   gid,
			"url":        shareURL(r, token),
			"created_at": now.Format("2006-01-02 15:04:05"),
			"expires_at": now.Add(shareLinkTTL).Format("2006-01-02 15:04:05"),
			"ttl_days":   int(shareLinkTTL.Hours() / 24),
		})
	case "DELETE":
		gid, ok := shareGroupID(w, r, sid, r.URL.Query().Get("group_id"))
		if !ok {
			return
		}
		if _, err := db.Exec(`DELETE FROM share_links WHERE shop_id=? AND group_id=?`, sid, gid); err != nil {
			writeServerError(w, "停止分享", err)
			return
		}
		writeJSON(w, map[string]interface{}{"active": false})
	default:
		writeError(w, 405, "method not allowed")
	}
}

// shareGroupID 校验联单归属：必须是本店铺的联单，否则拒绝。
// 分享挂在联单里，没有联单就没有分享。
func shareGroupID(w http.ResponseWriter, r *http.Request, sid int64, raw string) (int64, bool) {
	gid, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || gid <= 0 {
		writeError(w, 400, "缺少有效的联单 id")
		return 0, false
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM link_groups WHERE id=? AND shop_id=?`, gid, sid).Scan(&n); err != nil || n == 0 {
		writeError(w, 404, "联单不存在")
		return 0, false
	}
	return gid, true
}

// shareURL 用真实对外地址拼链接：反代部署下由 SITE_ORIGIN 决定，
// 否则按请求推断（内网直连就是 http://IP:端口）。
func shareURL(r *http.Request, token string) string {
	return strings.TrimSuffix(requestOrigin(r), "/") + "/s/" + token
}

// ---------- 公开页 ----------

type shareRow struct {
	Title   string
	Date    string
	Sales   float64
	Goods   float64 // 货品成本（买单进价，含联单内外部分摊）
	Fee     float64 // 平台服务费（含无忧卖）
	Ship    float64 // 运费（买 + 卖）
	Net     float64 // 到手价 = 卖出 − 手续费 − 运费
	Profit  float64 // 利润 = 卖出 − 货品成本 − 运费 − 手续费
	Settled bool
}

// groupShareRows 读取某店铺全部联单的成交金额（历史遗留的全店分享，group_id=0 的旧链接）。
func groupShareRows(sid int64) []shareRow {
	rows, err := db.Query(`SELECT id, title, settled_at, created_at FROM link_groups WHERE shop_id=? ORDER BY id DESC`, sid)
	if err != nil {
		return nil
	}
	list := make([]LinkGroup, 0, 8)
	for rows.Next() {
		var g LinkGroup
		if rows.Scan(&g.ID, &g.Title, &g.SettledAt, &g.CreatedAt) == nil {
			list = append(list, g)
		}
	}
	rows.Close() // 单连接池：必须先关再 hydrate，否则嵌套查询会卡死
	out := make([]shareRow, 0, len(list))
	for i := range list {
		hydrateGroup(&list[i], sid)
		st := list[i].Stats
		if st.Sales <= 0 && st.Fee <= 0 && st.Shipping == 0 {
			// 只有买进、还没卖出的联单不进清单：朋友看的是成交金额
			if st.SellCount == 0 {
				continue
			}
		}
		date := list[i].CreatedAt
		for _, it := range list[i].Items {
			if it.SellTime > date {
				date = it.SellTime
			}
		}
		out = append(out, shareRow{
			Title:   list[i].Title,
			Date:    shortDate(date),
			Sales:   st.Sales,
			Goods:   st.Goods,
			Fee:     st.Fee,
			Ship:    st.Shipping,
			Net:     round2(st.Sales - st.Fee - st.Shipping),
			Profit:  st.Profit,
			Settled: list[i].SettledAt != "",
		})
	}
	return out
}

// groupShareRowsForGroup 分享挂在联单里：列出这一张联单内每笔成交单据各自的金额。
//
// 口径与联单详情一致：
//
//	卖出价 = sell_price（未扣费）
//	货品成本 = 完整记录取买价；卖单取分摊成本（自己填了成本用填的，标了无成本为 0）
//	手续费 = 软件服务费 + 无忧卖
//	运费 = 卖运费（完整记录再加上买运费）
//	到手价 = sell_net（服务端落库口径）
//	利润 = 到手价 − 货品成本
//
// 只读，不写任何状态。外部卖单（只存在于本联单的外部成交）也进来，
// 它们没有平台服务费与运费，利润按整单金额全额计；外部买进是成本侧，
// 不是成交，不进清单——朋友看的是「卖了多少钱、赚了多少」。
func groupShareRowsForGroup(sid, gid int64) ([]shareRow, string, bool) {
	var g LinkGroup
	if err := db.QueryRow(`SELECT id, title, settled_at, created_at FROM link_groups WHERE id=? AND shop_id=?`, gid, sid).
		Scan(&g.ID, &g.Title, &g.SettledAt, &g.CreatedAt); err != nil {
		return nil, "", false
	}
	items, _, err := loadGroupItems(gid, sid)
	if err != nil {
		return nil, "", false
	}
	alloc := groupAllocForItems(items)
	out := make([]shareRow, 0, len(items))
	for i := range items {
		it := &items[i]
		if !it.HasSell || it.DiscardedAt != "" {
			continue // 只展示成交；弃单不进
		}
		var goods float64
		ship := it.SellShipping
		if it.Kind == "standalone" {
			// 完整记录：买 / 卖两侧都在一条里，成本就是买价
			goods = it.BuyPrice
			ship += it.BuyShipping
		} else if !it.CostFree {
			qty := it.Quantity
			if qty < 1 {
				qty = 1
			}
			if it.UnitCost > 0 {
				goods = round2(it.UnitCost * float64(qty))
			} else if unit, ok := alloc[it.ID]; ok {
				goods = round2(unit * float64(qty))
			}
		}
		fee := it.SellFee + it.SellWuyouFee
		net := it.SellNet
		if net == 0 {
			net = round2(it.SellPrice - fee - ship)
		}
		date := it.SellTime
		if date == "" {
			date = g.CreatedAt
		}
		out = append(out, shareRow{
			Title:   it.Product,
			Date:    shortDate(date),
			Sales:   it.SellPrice,
			Goods:   goods,
			Fee:     fee,
			Ship:    ship,
			Net:     net,
			Profit:  round2(net - goods),
			Settled: it.SettledAt != "" || g.SettledAt != "",
		})
	}
	for _, e := range loadGroupExternals(gid, sid) {
		if e.Kind != "sell" || e.Amount == 0 {
			continue
		}
		date := e.Time
		if date == "" {
			date = g.CreatedAt
		}
		out = append(out, shareRow{
			Title:   e.Product,
			Date:    shortDate(date),
			Sales:   e.Amount,
			Goods:   0,
			Fee:     0,
			Ship:    0,
			Net:     e.Amount,
			Profit:  e.Amount,
			Settled: g.SettledAt != "",
		})
	}
	return out, g.Title, true
}

func shortDate(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

// handleSharePage：GET /s/<token>，无需登录。
func handleSharePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	token := strings.TrimPrefix(r.URL.Path, "/s/")
	token = strings.TrimSuffix(token, "/")
	if !validShareToken(token) {
		shareGone(w, "链接不完整", "请向分享者索要完整链接。")
		return
	}
	var sid, gid int64
	var expiresAt string
	if err := db.QueryRow(`SELECT shop_id, group_id, expires_at FROM share_links WHERE token=?`, token).Scan(&sid, &gid, &expiresAt); err != nil {
		shareGone(w, "链接已失效", "分享者可能已经停止分享，或重新生成过链接。")
		return
	}
	if shareExpired(expiresAt) {
		shareGone(w, "链接已过期", "分享链接有效期为 7 天，请让分享者重新生成。")
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if gid > 0 {
		// 分享挂在联单里：页面列的是这张联单内每笔单据各自的金额
		rows, title, ok := groupShareRowsForGroup(sid, gid)
		if !ok {
			shareGone(w, "联单不存在", "这张联单可能已被删除。")
			return
		}
		countLabel := fmt.Sprintf("联单「%s」· 共 %d 笔成交", title, len(rows))
		writeShareHTML(w, countLabel, "这张联单还没有已成交的单据", rows, expiresAt)
		return
	}
	rows := groupShareRows(sid)
	writeShareHTML(w, fmt.Sprintf("共 %d 张联单", len(rows)), "还没有已成交的联单", rows, expiresAt)
}

func shareGone(w http.ResponseWriter, title, desc string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusGone)
	fmt.Fprintf(w, `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>%s</title><style>%s</style></head><body><main class="wrap"><div class="empty"><div class="empty-ico">🔗</div><h1>%s</h1><p>%s</p></div></main></body></html>`,
		html.EscapeString(title), shareCSS, html.EscapeString(title), html.EscapeString(desc))
}

// money 把金额格式化成带千分位的两位小数字符串。
func money(v float64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	// 先四舍五入到分，再拆整数/小数部分。不要在这里做多次除法：
	// 之前按 1000 取整再除，金额会整体缩小十倍。
	total := int64(math.Round(v * 100))
	yuan := total / 100
	fen := total % 100
	s := strconv.FormatInt(yuan, 10)
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	out := "¥" + b.String() + fmt.Sprintf(".%02d", fen)
	if neg {
		return "-" + out
	}
	return out
}

// profitTone 决定利润数字的颜色：赚了用红、亏了用绿（国内记账习惯）。
func profitTone(v float64) string {
	if v > 0.005 {
		return "pos"
	}
	if v < -0.005 {
		return "neg"
	}
	return "flat"
}

func profitRateText(sales, profit float64) string {
	if sales <= 0 {
		return ""
	}
	return strconv.FormatFloat(math.Round(profit/sales*1000)/10, 'f', 1, 64) + "%"
}

// writeShareHTML 生成分享页：先汇总合计，再逐条渲染明细行。
func writeShareHTML(w http.ResponseWriter, countLabel, emptyText string, rows []shareRow, expiresAt string) {
	var totalSales, totalGoods, totalFee, totalShip, totalNet, totalProfit float64
	var items strings.Builder
	for _, row := range rows {
		totalSales += row.Sales
		totalGoods += row.Goods
		totalFee += row.Fee
		totalShip += row.Ship
		totalNet += row.Net
		totalProfit += row.Profit
		items.WriteString(`<article class="row">`)
		items.WriteString(`<div class="row-head"><b>` + html.EscapeString(row.Title) + `</b>`)
		if row.Settled {
			items.WriteString(`<span class="tag">已结算</span>`)
		}
		items.WriteString(`<time>` + html.EscapeString(row.Date) + `</time></div>`)
		items.WriteString(`<div class="nums">`)
		items.WriteString(`<div><span>卖出价</span><b>` + money(row.Sales) + `</b></div>`)
		items.WriteString(`<div><span>货品成本</span><b class="muted">` + money(row.Goods) + `</b></div>`)
		items.WriteString(`<div><span>手续费</span><b class="muted">` + money(row.Fee) + `</b></div>`)
		items.WriteString(`<div><span>运费</span><b class="muted">` + money(row.Ship) + `</b></div>`)
		items.WriteString(`<div><span>到手价</span><b class="net">` + money(row.Net) + `</b></div>`)
		items.WriteString(`<div><span>利润</span><b class="profit ` + profitTone(row.Profit) + `">` + money(row.Profit) + `</b></div>`)
		items.WriteString(`</div></article>`)
	}
	if len(rows) == 0 {
		items.WriteString(`<div class="empty"><div class="empty-ico">📄</div><h1>` + html.EscapeString(emptyText) + `</h1><p>分享者录入成交后，这里会自动出现。</p></div>`)
	}

	rate := profitRateText(totalSales, totalProfit)
	rateHTML := ""
	if rate != "" {
		rateHTML = `<em>利润率 ` + rate + `</em>`
	}

	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="zh-CN"><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">
<meta name="robots" content="noindex,nofollow">
<meta name="theme-color" content="#6d5bf5">
<title>联单成交清单</title>
<style>%s</style>
</head><body>
<main class="wrap">
  <header class="head">
    <div class="brand"><span class="dot">鱼</span><span>联单成交清单</span></div>
    <div class="total">
      <div class="total-main"><span>到手合计</span><b>%s</b></div>
      <div class="total-sub"><span>卖出 %s</span><span>货品成本 %s</span><span>手续费 %s</span><span>运费 %s</span></div>
      <div class="total-profit"><span>利润合计</span><b class="%s">%s</b>%s</div>
    </div>
    <p class="count">%s</p>
  </header>
  <section class="list">%s</section>
  <footer class="foot">
    <p>金额取自实际成交与进货成本，不含买家信息。</p>
    <p>链接有效期至 %s · 由鱼助手生成</p>
  </footer>
</main>
</body></html>`,
		shareCSS,
		money(totalNet), money(totalSales), money(totalGoods), money(totalFee), money(totalShip),
		profitTone(totalProfit), money(totalProfit), rateHTML,
		html.EscapeString(countLabel), items.String(),
		html.EscapeString(expiresAt[:min(len(expiresAt), 16)]),
	)
}

const shareCSS = `
*{box-sizing:border-box}
body{margin:0;background:#f4f5f7;color:#1f2329;
  font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;
  font-size:16px;line-height:1.5;-webkit-font-smoothing:antialiased}
.wrap{max-width:720px;margin:0 auto;padding:20px 16px 40px}
.head{background:#fff;border:1px solid #e9ebef;border-radius:18px;padding:18px;
  box-shadow:0 1px 2px rgba(20,26,40,.04),0 8px 24px rgba(20,26,40,.05)}
.brand{display:flex;align-items:center;gap:9px;font-weight:700;font-size:15px;color:#5f6672}
.dot{width:26px;height:26px;border-radius:8px;display:grid;place-items:center;
  background:linear-gradient(135deg,#8f7dff,#6d5bf5);color:#fff;font-size:13px;font-weight:800}
.total{margin-top:14px;padding-top:14px;border-top:1px dashed #e9ebef}
.total-main{display:flex;align-items:baseline;justify-content:space-between;gap:12px}
.total-main span{color:#5f6672;font-size:14px}
.total-main b{font-size:34px;letter-spacing:-.02em;font-variant-numeric:tabular-nums;color:#c53c26}
.total-sub{display:flex;flex-wrap:wrap;gap:8px 14px;margin-top:10px;color:#6b7280;font-size:13px;
  font-variant-numeric:tabular-nums}
.total-profit{display:flex;align-items:baseline;gap:8px;margin-top:11px;padding-top:11px;
  border-top:1px solid #f0f1f4}
.total-profit>span{color:#5f6672;font-size:13px}
.total-profit b{font-size:21px;letter-spacing:-.01em;font-variant-numeric:tabular-nums}
.total-profit b.pos{color:#c53c26}
.total-profit b.neg{color:#14764f}
.total-profit b.flat{color:#5f6672}
.total-profit em{margin-left:auto;font-style:normal;color:#6b7280;font-size:12.5px;
  font-variant-numeric:tabular-nums}
.count{margin:10px 0 0;color:#6b7280;font-size:13px}
.list{margin-top:14px;display:flex;flex-direction:column;gap:10px}
.row{background:#fff;border:1px solid #e9ebef;border-radius:16px;padding:14px 16px}
.row-head{display:flex;align-items:center;gap:8px}
.row-head b{font-size:15.5px;font-weight:650;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.row-head time{margin-left:auto;flex:0 0 auto;color:#6b7280;font-size:12.5px;font-variant-numeric:tabular-nums}
.tag{flex:0 0 auto;font-size:11.5px;font-weight:700;color:#14764f;background:#eaf7f1;
  border:1px solid #cdeade;border-radius:6px;padding:1px 6px}
.nums{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:10px 12px;margin-top:12px}
.nums div{display:flex;flex-direction:column;gap:2px;min-width:0}
.nums span{color:#6b7280;font-size:12px}
.nums b{font-size:15px;font-variant-numeric:tabular-nums;letter-spacing:-.01em;white-space:nowrap}
.nums b.muted{color:#5f6672;font-weight:600}
.nums b.net{color:#1f2329;font-weight:700}
.nums b.profit.pos{color:#c53c26;font-weight:800}
.nums b.profit.neg{color:#14764f;font-weight:800}
.nums b.profit.flat{color:#5f6672;font-weight:700}
.foot{margin-top:18px;color:#6b7280;font-size:12.5px;text-align:center;line-height:1.7}
.foot p{margin:2px 0}
.empty{background:#fff;border:1px solid #e9ebef;border-radius:16px;padding:38px 18px;text-align:center}
.empty-ico{font-size:28px}
.empty h1{font-size:17px;margin:10px 0 6px}
.empty p{margin:0;color:#6b7280;font-size:14px}
@media (max-width:520px){
  .wrap{padding:14px 12px 32px}
  .total-main b{font-size:29px}
  .total-profit b{font-size:19px}
  .nums{grid-template-columns:repeat(2,minmax(0,1fr));gap:9px 12px}
}
`
