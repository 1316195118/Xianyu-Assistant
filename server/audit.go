package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type auditCapture struct {
	Action     string
	EntityType string
	EntityID   int64
	Summary    string
	Detail     map[string]interface{}
}

type auditContextKey struct{}

// auditCaptureFromRequest 从请求上下文读取并初始化审计采集器。
func auditCaptureFromRequest(r *http.Request) *auditCapture {
	value, _ := r.Context().Value(auditContextKey{}).(*auditCapture)
	return value
}

// withAuditCapture 将审计采集器挂到请求上下文，供业务处理器补充实体和变更。
func withAuditCapture(r *http.Request) (*http.Request, *auditCapture) {
	audit := &auditCapture{}
	return r.WithContext(context.WithValue(r.Context(), auditContextKey{}, audit)), audit
}

// setAudit 向当前请求的审计快照写入操作实体、动作或变更详情。
func setAudit(r *http.Request, action, entityType string, entityID int64, summary string, detail map[string]interface{}) {
	audit := auditCaptureFromRequest(r)
	if audit == nil {
		return
	}
	if action != "" {
		audit.Action = action
	}
	if entityType != "" {
		audit.EntityType = entityType
	}
	if entityID > 0 {
		audit.EntityID = entityID
	}
	if summary != "" {
		audit.Summary = summary
	}
	if detail != nil {
		audit.Detail = detail
	}
}

// createAuditTable 创建操作审计表及常用查询索引。
func createAuditTable() error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS operation_audit (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    shop_id     INTEGER NOT NULL DEFAULT 1,
    actor       TEXT NOT NULL DEFAULT '',
    client_id   TEXT NOT NULL DEFAULT '',
    action      TEXT NOT NULL DEFAULT '',
    entity_type TEXT NOT NULL DEFAULT '',
    entity_id   INTEGER NOT NULL DEFAULT 0,
    summary     TEXT NOT NULL DEFAULT '',
    detail      TEXT NOT NULL DEFAULT '{}',
    created_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_operation_audit_shop_time
    ON operation_audit(shop_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_operation_audit_entity
    ON operation_audit(shop_id, entity_type, entity_id, id DESC);
`)
	return err
}

// auditActor 返回当前会话的操作者和权限角色。
func auditActor(r *http.Request) string {
	role := "店铺会话"
	if isGlobalAdmin(r) {
		role = "管理员"
	} else if sessionRole(r) == "readonly" {
		role = "只读账号"
	}
	device := strings.ToUpper(strings.TrimSpace(clientID(r)))
	if len(device) > 6 {
		device = device[len(device)-6:]
	}
	if device == "" {
		return role
	}
	return role + " · 设备 " + device
}

// inferAuditEntity 根据请求路径推断审计对象类型和编号。
func inferAuditEntity(path string) (string, int64) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 || parts[0] != "api" {
		return "system", 0
	}
	entity := strings.TrimSuffix(parts[1], "s")
	var entityID int64
	for _, p := range parts[2:] {
		n, err := strconv.ParseInt(p, 10, 64)
		if err == nil && n > 0 {
			entityID = n
			break
		}
	}
	switch parts[1] {
	case "records":
		entity = "record"
	case "groups":
		entity = "group"
	case "operations":
		entity = "operations"
	case "goofish":
		entity = "sync"
	case "alipay":
		entity = "bill_import"
	case "settings":
		entity = "settings"
	case "import", "export":
		entity = "dataset"
	}
	return entity, entityID
}

// writeRequestAudit 将成功的写请求和采集到的变更写入审计表。
func writeRequestAudit(r *http.Request, status int) {
	if status < 200 || status >= 300 || !isWriteMethod(r.Method) || !shouldAuditRequest(r.URL.Path) {
		return
	}
	audit := auditCaptureFromRequest(r)
	entityType, entityID := inferAuditEntity(r.URL.Path)
	action := summarizeChange(r.Method, r.URL.Path)
	summary := action
	detail := map[string]interface{}{"method": r.Method, "path": r.URL.Path}
	if audit != nil {
		if audit.Action != "" {
			action = audit.Action
		}
		if audit.EntityType != "" {
			entityType = audit.EntityType
		}
		if audit.EntityID > 0 {
			entityID = audit.EntityID
		}
		if audit.Summary != "" {
			summary = audit.Summary
		}
		for k, v := range audit.Detail {
			detail[k] = v
		}
	}
	raw, _ := json.Marshal(detail)
	_, err := db.Exec(`INSERT INTO operation_audit
        (shop_id,actor,client_id,action,entity_type,entity_id,summary,detail,created_at)
        VALUES(?,?,?,?,?,?,?,?,?)`,
		shopID(r), auditActor(r), clientID(r), action, entityType, entityID,
		summary, string(raw), nowStr())
	if err != nil {
		fmt.Printf("[操作审计写入失败] %v\n", err)
	}
}

// shouldAuditRequest 判断写请求是否需要生成审计记录。
func shouldAuditRequest(path string) bool {
	if noBroadcastWrites[path] {
		return false
	}
	return !strings.HasPrefix(path, "/api/auth/") &&
		!strings.HasPrefix(path, "/api/update/") &&
		path != "/api/goofish/ping"
}

type operationAuditRow struct {
	ID         int64                  `json:"id"`
	Actor      string                 `json:"actor"`
	Action     string                 `json:"action"`
	EntityType string                 `json:"entity_type"`
	EntityID   int64                  `json:"entity_id"`
	Summary    string                 `json:"summary"`
	Detail     map[string]interface{} `json:"detail"`
	CreatedAt  string                 `json:"created_at"`
}

// auditFilter 根据操作者、操作类型、对象、日期与关键词生成审计查询条件。
func auditFilter(r *http.Request) (string, []interface{}) {
	where := "shop_id=?"
	args := []interface{}{shopID(r)}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	actor := strings.TrimSpace(r.URL.Query().Get("actor"))
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	entity := strings.TrimSpace(r.URL.Query().Get("entity_type"))
	from := strings.TrimSpace(r.URL.Query().Get("from"))
	to := strings.TrimSpace(r.URL.Query().Get("to"))
	if q != "" {
		where += " AND (summary LIKE ? OR actor LIKE ? OR action LIKE ? OR entity_type LIKE ? OR detail LIKE ?)"
		like := "%" + q + "%"
		args = append(args, like, like, like, like, like)
	}
	if actor != "" {
		where += " AND actor LIKE ?"
		args = append(args, "%"+actor+"%")
	}
	if action != "" {
		where += " AND action LIKE ?"
		args = append(args, "%"+action+"%")
	}
	if entity != "" {
		where += " AND entity_type=?"
		args = append(args, entity)
	}
	if from != "" {
		where += " AND created_at>=?"
		args = append(args, from)
	}
	if to != "" {
		where += " AND created_at<=?"
		// 日期选择器只传 YYYY-MM-DD；补到当天末尾，避免漏掉下午和晚上的记录。
		if _, err := time.Parse("2006-01-02", to); err == nil {
			to += " 23:59:59"
		}
		args = append(args, to)
	}
	return where, args
}

// handleOperationsAudit 分页查询经营中心操作审计记录。
func handleOperationsAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 300 {
		limit = 100
	}
	where, args := auditFilter(r)
	args = append(args, limit)
	rows, err := db.Query(`SELECT id,actor,action,entity_type,entity_id,summary,detail,created_at
        FROM operation_audit WHERE `+where+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取操作审计失败")
		return
	}
	defer rows.Close()
	items := []operationAuditRow{}
	for rows.Next() {
		var row operationAuditRow
		var raw string
		if rows.Scan(&row.ID, &row.Actor, &row.Action, &row.EntityType, &row.EntityID,
			&row.Summary, &raw, &row.CreatedAt) != nil {
			continue
		}
		row.Detail = map[string]interface{}{}
		_ = json.Unmarshal([]byte(raw), &row.Detail)
		items = append(items, row)
	}
	writeJSON(w, map[string]interface{}{"items": items, "limit": limit})
}

// handleOperationsAuditExport 按当前筛选条件导出审计日志 CSV，最多一万条。
func handleOperationsAuditExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	where, args := auditFilter(r)
	args = append(args, 10000)
	rows, err := db.Query(`SELECT id,actor,action,entity_type,entity_id,summary,detail,created_at
        FROM operation_audit WHERE `+where+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取操作审计失败")
		return
	}
	defer rows.Close()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	setDownloadName(w, "operation-audit.csv", "操作审计.csv")
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"编号", "时间", "操作者", "操作", "对象类型", "对象编号", "摘要", "详情"})
	for rows.Next() {
		var id, entityID int64
		var actor, action, entityType, summary, detail, createdAt string
		if err := rows.Scan(&id, &actor, &action, &entityType, &entityID, &summary, &detail, &createdAt); err != nil {
			return
		}
		_ = cw.Write([]string{
			strconv.FormatInt(id, 10), csvSafe(createdAt), csvSafe(actor), csvSafe(action),
			csvSafe(entityType), strconv.FormatInt(entityID, 10), csvSafe(summary), csvSafe(detail),
		})
	}
	cw.Flush()
}

// auditItemChanges 对比记录写入前后的关键字段并生成变更摘要。
func auditItemChanges(r *http.Request, before, after Item) {
	changes := map[string]interface{}{}
	add := func(name string, oldValue, newValue interface{}) {
		if fmt.Sprint(oldValue) != fmt.Sprint(newValue) {
			changes[name] = map[string]interface{}{"before": oldValue, "after": newValue}
		}
	}
	add("product", before.Product, after.Product)
	add("sell_price", before.SellPrice, after.SellPrice)
	add("sell_fee", before.SellFee, after.SellFee)
	add("sell_wuyou_fee", before.SellWuyouFee, after.SellWuyouFee)
	add("sell_net", before.SellNet, after.SellNet)
	add("sell_shipping", before.SellShipping, after.SellShipping)
	add("unit_cost", before.UnitCost, after.UnitCost)
	add("owner", before.Owner, after.Owner)
	add("source", before.Source, after.Source)
	add("cost_free", before.CostFree, after.CostFree)
	if len(changes) == 0 {
		setAudit(r, "修改记录", "record", after.ID, "保存了记录（字段值未变化）", nil)
		return
	}
	setAudit(r, "修改记录", "record", after.ID, "修改了 "+after.Product, map[string]interface{}{"changes": changes})
}
