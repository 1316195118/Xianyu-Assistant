package main

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ============================================================
// 售后退款 / 退货登记
// ============================================================
//
// 设计边界（用户明确要求「先做记录，不改核算」）：
//   - 售后不会改动明细的任何金额字段，也不参与利润、成本、库存的计算；
//     销售额、利润、在库仍旧按原口径算，账不会因为登记售后而跳动。
//   - 售后单独成表，按 shop_id 隔离；一条售后对应一条明细（items.id）。
//   - 报表里单独给出「退款金额 / 退款笔数」，让人自己看到「这些钱退掉了」，
//     但它不冲减任何既有数字——要冲减，等口径确认后再改核算层。
//
// 状态取值：open（已登记，待处理）/ refunded（已退款）/ returned（已退货）/ closed（已了结）。
// 退货时记录 return_qty，用来提示「这批货回来了多少」，同样不进库存口径。

const (
	afterSaleOpen     = "open"
	afterSaleRefunded = "refunded"
	afterSaleReturned = "returned"
	afterSaleClosed   = "closed"
)

// ensureAfterSalesTable 建售后表。幂等，启动与 handler 内都会调。
func ensureAfterSalesTable() {
	db.Exec(`CREATE TABLE IF NOT EXISTS after_sales (
        id          INTEGER PRIMARY KEY AUTOINCREMENT,
        shop_id     INTEGER NOT NULL DEFAULT 1,
        item_id     INTEGER NOT NULL DEFAULT 0,   -- 关联的明细；0 表示不挂具体单据
        kind        TEXT NOT NULL DEFAULT 'refund',-- refund=退款 / return=退货 / both=退钱又退货
        status      TEXT NOT NULL DEFAULT 'open',
        amount      REAL NOT NULL DEFAULT 0,       -- 退款金额（不退钱填 0）
        return_qty  INTEGER NOT NULL DEFAULT 0,    -- 退回件数（不退货填 0）
        reason      TEXT NOT NULL DEFAULT '',
        note        TEXT NOT NULL DEFAULT '',
        happened_at TEXT NOT NULL DEFAULT '',      -- 发生时间（用户填，可空）
        created_at  TEXT NOT NULL,
        updated_at  TEXT NOT NULL
    )`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_after_sales_shop ON after_sales(shop_id, id DESC)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_after_sales_item ON after_sales(item_id)`)
	// 旧库补列：以后加字段时在这里兜住，避免升级后查询报错。
	for _, col := range []struct {
		name string
		ddl  string
	}{
		{"return_qty", "ALTER TABLE after_sales ADD COLUMN return_qty INTEGER NOT NULL DEFAULT 0"},
		{"happened_at", "ALTER TABLE after_sales ADD COLUMN happened_at TEXT NOT NULL DEFAULT ''"},
	} {
		var n int
		db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('after_sales') WHERE name=?", col.name).Scan(&n)
		if n == 0 {
			db.Exec(col.ddl)
		}
	}
}

// afterSale 是售后记录（对外 JSON 字段名保持下划线风格，与其它接口一致）。
type afterSale struct {
	ID         int64   `json:"id"`
	ItemID     int64   `json:"item_id"`
	Product    string  `json:"product"`
	Kind       string  `json:"kind"`
	Status     string  `json:"status"`
	Amount     float64 `json:"amount"`
	ReturnQty  int     `json:"return_qty"`
	Reason     string  `json:"reason"`
	Note       string  `json:"note"`
	HappenedAt string  `json:"happened_at"`
	CreatedAt  string  `json:"created_at"`
	UpdatedAt  string  `json:"updated_at"`
}

// normalizeAfterSaleKind 只接受三种组合，其余一律按 refund 处理（避免脏值进库）。
func normalizeAfterSaleKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "return":
		return "return"
	case "both":
		return "both"
	}
	return "refund"
}

// normalizeAfterSaleStatus 兼容旧值；未知状态按 open 处理。
func normalizeAfterSaleStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case afterSaleRefunded:
		return afterSaleRefunded
	case afterSaleReturned:
		return afterSaleReturned
	case afterSaleClosed:
		return afterSaleClosed
	}
	return afterSaleOpen
}

// handleAfterSales GET/POST /api/after-sales，PUT/DELETE 走 /api/after-sales/{id}。
func handleAfterSales(w http.ResponseWriter, r *http.Request) {
	ensureAfterSalesTable()
	switch r.Method {
	case http.MethodGet:
		listAfterSales(w, r)
	case http.MethodPost:
		createAfterSale(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
	}
}

// handleAfterSaleByID PUT/DELETE /api/after-sales/{id}。
func handleAfterSaleByID(w http.ResponseWriter, r *http.Request) {
	ensureAfterSalesTable()
	idStr := strings.TrimPrefix(r.URL.Path, "/api/after-sales/")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效 id")
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		updateAfterSale(w, r, id)
	case http.MethodDelete:
		deleteAfterSale(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
	}
}

// afterSaleInput 是新增/修改的入参。
type afterSaleInput struct {
	ItemID     int64   `json:"item_id"`
	Kind       string  `json:"kind"`
	Status     string  `json:"status"`
	Amount     float64 `json:"amount"`
	ReturnQty  int     `json:"return_qty"`
	Reason     string  `json:"reason"`
	Note       string  `json:"note"`
	HappenedAt string  `json:"happened_at"`
}

// validateAfterSale 校验并归一化入参；返回错误文本（空表示通过）。
//
// 不校验「退款金额不能超过成交价」：现实中存在部分退款、运费补偿、多单合并退，
// 强行卡上限反而会挡住正常录入。这里只挡住明显非法的负数。
func validateAfterSale(in *afterSaleInput) string {
	if in.Amount < 0 {
		return "退款金额不能为负数"
	}
	if in.ReturnQty < 0 {
		return "退回件数不能为负数"
	}
	if in.Amount <= 0 && in.ReturnQty <= 0 {
		return "退款金额和退回件数至少填一个"
	}
	in.Kind = normalizeAfterSaleKind(in.Kind)
	in.Status = normalizeAfterSaleStatus(in.Status)
	in.Reason = strings.TrimSpace(in.Reason)
	in.Note = strings.TrimSpace(in.Note)
	in.HappenedAt = strings.TrimSpace(in.HappenedAt)
	return ""
}

// itemExistsInShop 校验明细属于本店；不存在返回 false。
// 售后可以挂 0（不指定单据），挂了的必须真实存在，否则就是脏数据。
func itemExistsInShop(itemID, shopID int64) bool {
	if itemID == 0 {
		return true
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM items WHERE id=? AND shop_id=?", itemID, shopID).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

func createAfterSale(w http.ResponseWriter, r *http.Request) {
	var in afterSaleInput
	if !decodeJSONBody(w, r, &in, maxSmallJSONBody) {
		return
	}
	if msg := validateAfterSale(&in); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	sid := shopID(r)
	if !itemExistsInShop(in.ItemID, sid) {
		writeError(w, http.StatusBadRequest, "关联的明细不存在")
		return
	}
	ts := nowStr()
	res, err := db.Exec(`INSERT INTO after_sales
        (shop_id, item_id, kind, status, amount, return_qty, reason, note, happened_at, created_at, updated_at)
        VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		sid, in.ItemID, in.Kind, in.Status, round2(in.Amount), in.ReturnQty,
		in.Reason, in.Note, in.HappenedAt, ts, ts)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存售后记录失败")
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, map[string]interface{}{"ok": true, "id": id})
}

func updateAfterSale(w http.ResponseWriter, r *http.Request, id int64) {
	var in afterSaleInput
	if !decodeJSONBody(w, r, &in, maxSmallJSONBody) {
		return
	}
	if msg := validateAfterSale(&in); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	sid := shopID(r)
	if !itemExistsInShop(in.ItemID, sid) {
		writeError(w, http.StatusBadRequest, "关联的明细不存在")
		return
	}
	// 只允许改本店的记录：WHERE 带 shop_id，跨店修改会得到 0 行。
	res, err := db.Exec(`UPDATE after_sales SET item_id=?, kind=?, status=?, amount=?, return_qty=?,
        reason=?, note=?, happened_at=?, updated_at=? WHERE id=? AND shop_id=?`,
		in.ItemID, in.Kind, in.Status, round2(in.Amount), in.ReturnQty,
		in.Reason, in.Note, in.HappenedAt, nowStr(), id, sid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存售后记录失败")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "售后记录不存在")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func deleteAfterSale(w http.ResponseWriter, r *http.Request, id int64) {
	res, err := db.Exec("DELETE FROM after_sales WHERE id=? AND shop_id=?", id, shopID(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "删除售后记录失败")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "售后记录不存在")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// listAfterSales 列出售后记录，可按 status / item_id 过滤。
// 同时返回汇总：退款总额、退货总件数、各状态笔数（只做展示，不冲减任何账）。
func listAfterSales(w http.ResponseWriter, r *http.Request) {
	sid := shopID(r)
	q := r.URL.Query()
	// 条件必须带表别名：LEFT JOIN items 之后 shop_id 是两表同名列，不带别名会报 ambiguous。
	conds := []string{"a.shop_id=?"}
	args := []interface{}{sid}
	if st := strings.TrimSpace(q.Get("status")); st != "" {
		conds = append(conds, "a.status=?")
		args = append(args, normalizeAfterSaleStatus(st))
	}
	if iid := strings.TrimSpace(q.Get("item_id")); iid != "" {
		if v, err := strconv.ParseInt(iid, 10, 64); err == nil && v > 0 {
			conds = append(conds, "a.item_id=?")
			args = append(args, v)
		}
	}
	limit := 200
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 && v <= 1000 {
		limit = v
	}
	args = append(args, limit)
	// #nosec G201 -- 条件片段来自固定白名单，值全部走绑定参数。
	rows, err := db.Query(`SELECT a.id, a.item_id, COALESCE(i.product,''), a.kind, a.status,
        a.amount, a.return_qty, a.reason, a.note, a.happened_at, a.created_at, a.updated_at
        FROM after_sales a LEFT JOIN items i ON i.id=a.item_id AND i.shop_id=a.shop_id
        WHERE `+strings.Join(conds, " AND ")+` ORDER BY a.id DESC LIMIT ?`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取售后记录失败")
		return
	}
	defer rows.Close()
	list := []afterSale{}
	for rows.Next() {
		var a afterSale
		if rows.Scan(&a.ID, &a.ItemID, &a.Product, &a.Kind, &a.Status, &a.Amount, &a.ReturnQty,
			&a.Reason, &a.Note, &a.HappenedAt, &a.CreatedAt, &a.UpdatedAt) == nil {
			list = append(list, a)
		}
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "读取售后记录失败")
		return
	}
	// 必须先关掉 rows 再发后面的聚合查询：单连接下同时持有两条语句会互相等待。
	rows.Close()

	// 汇总按店铺全量算（不受上面 limit 影响），否则数字会随分页变化，用户会觉得对不上。
	var refundTotal float64
	var returnQty int
	var total int
	db.QueryRow(`SELECT COALESCE(SUM(amount),0), COALESCE(SUM(return_qty),0), COUNT(*)
        FROM after_sales WHERE shop_id=?`, sid).Scan(&refundTotal, &returnQty, &total)
	byStatus := map[string]int{}
	if sr, e := db.Query("SELECT status, COUNT(*) FROM after_sales WHERE shop_id=? GROUP BY status", sid); e == nil {
		for sr.Next() {
			var st string
			var n int
			if sr.Scan(&st, &n) == nil {
				byStatus[st] = n
			}
		}
		sr.Close()
	}

	writeJSON(w, map[string]interface{}{
		"items": list,
		"summary": map[string]interface{}{
			"total":        total,
			"refund_total": round2(refundTotal),
			"return_qty":   returnQty,
			"by_status":    byStatus,
			// 明确告知前端：这些数字只做展示，不进入利润与库存核算。
			"affects_profit": false,
		},
	})
}

var _ = sql.ErrNoRows
var _ = time.Now
