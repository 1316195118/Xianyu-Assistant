package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// ---------- 客户端状态（未提交草稿 / 界面偏好）----------
//
// 为什么必须有服务端副本：浏览器的 localStorage 只能当缓存和临时草稿，
// 不能是任何内容的唯一副本。清一次站点数据、换一台设备、用隐私模式打开，
// 「只存在浏览器里」的东西就没了，而录单草稿是用户真实敲进去的输入。
//
// 落盘位置就是 xianyu.db 本身（部署时 DB_PATH=/opt/xianyu-stat/data/xianyu.db，
// docker 下挂到 data 卷），所以它天然被整库备份、直接复制 .db 的备份方式覆盖，
// 不需要额外维护一份文件副本，也不会出现「数据库和草稿文件不同步」。
//
// 写入频率：草稿是边打字边自动保存的，因此这类写入走 quiet 通道
// （见 authWrap 中 quietWritePath）：不做重型读缓存失效、不写审计、不广播，
// 否则每 800ms 一次自动保存都会让所有人的明细列表重查一次库。

const (
	clientStateScopeDraft = "draft" // 未提交的录单草稿
	clientStateScopePrefs = "prefs" // 界面偏好（排序列、表格列显隐等）

	// 单个店铺单类状态最多保留多少条。正常只有几条（record / sort / columns），
	// 留出余量是给将来的多草稿场景，同时挡住手工构造请求无限灌数据。
	maxClientStateRows = 50
)

var clientStateNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type clientStateItem struct {
	Name      string          `json:"name"`
	Body      json.RawMessage `json:"body"`
	UpdatedAt string          `json:"updated_at"`
}

// createClientStateTable 创建按店铺和客户端隔离的界面状态存储表。
func createClientStateTable() error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS client_state (
  shop_id    INTEGER NOT NULL,
  scope      TEXT    NOT NULL,
  name       TEXT    NOT NULL,
  body       TEXT    NOT NULL,
  updated_at TEXT    NOT NULL,
  PRIMARY KEY (shop_id, scope, name)
)`)
	if err != nil {
		return err
	}
	// 按店铺清理/读取状态时都走 (shop_id, scope) 前缀，主键已经覆盖；
	// 单独建 scope 索引只会增加写入成本，这里不加。
	return nil
}

// validClientStateScope 校验客户端状态作用域是否属于允许的界面字段。
func validClientStateScope(s string) bool {
	return s == clientStateScopeDraft || s == clientStateScopePrefs
}

// usableClientStateBody 只接受 JSON 对象或数组。
// 标量（数字/字符串/null）落进来通常意味着前端拼错了字段，
// 早点拒绝比存下一份无法使用的数据要好。
func usableClientStateBody(raw json.RawMessage) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, false
	}
	return trimmed, true
}

// handleClientState 读取或写入当前店铺与客户端的界面偏好状态。
func handleClientState(w http.ResponseWriter, r *http.Request) {
	sid := shopID(r)
	q := r.URL.Query()

	switch r.Method {
	case "GET":
		scope := strings.TrimSpace(q.Get("scope"))
		if !validClientStateScope(scope) {
			writeError(w, 400, "scope 只能是 draft 或 prefs")
			return
		}
		rows, err := db.Query(
			`SELECT name, body, updated_at FROM client_state WHERE shop_id=? AND scope=? ORDER BY updated_at DESC`,
			sid, scope)
		if err != nil {
			writeServerError(w, "读取本地状态", err)
			return
		}
		defer rows.Close()
		items := make([]clientStateItem, 0, 4)
		for rows.Next() {
			var name, body, updated string
			if err := rows.Scan(&name, &body, &updated); err != nil {
				writeServerError(w, "读取本地状态", err)
				return
			}
			items = append(items, clientStateItem{Name: name, Body: json.RawMessage(body), UpdatedAt: updated})
		}
		if err := rows.Err(); err != nil {
			writeServerError(w, "读取本地状态", err)
			return
		}
		writeJSON(w, map[string]interface{}{"items": items})

	case "PUT":
		var in struct {
			Scope   string          `json:"scope"`
			Name    string          `json:"name"`
			Body    json.RawMessage `json:"body"`
			SavedAt int64           `json:"saved_at"` // 客户端本地保存时间（毫秒），用于多设备时判断谁更新
		}
		if !decodeJSONBody(w, r, &in, maxSmallJSONBody) {
			return
		}
		if !validClientStateScope(in.Scope) {
			writeError(w, 400, "scope 只能是 draft 或 prefs")
			return
		}
		if !clientStateNameRe.MatchString(in.Name) {
			writeError(w, 400, "name 只能是小写字母、数字、下划线和短横线")
			return
		}
		body, ok := usableClientStateBody(in.Body)
		if !ok {
			writeError(w, 400, "body 必须是 JSON 对象或数组")
			return
		}
		var existing int
		if err := db.QueryRow(
			`SELECT COUNT(*) FROM client_state WHERE shop_id=? AND scope=? AND name=?`,
			sid, in.Scope, in.Name).Scan(&existing); err != nil {
			writeServerError(w, "保存本地状态", err)
			return
		}
		if existing == 0 {
			var total int
			if err := db.QueryRow(
				`SELECT COUNT(*) FROM client_state WHERE shop_id=? AND scope=?`,
				sid, in.Scope).Scan(&total); err != nil {
				writeServerError(w, "保存本地状态", err)
				return
			}
			if total >= maxClientStateRows {
				writeError(w, 400, "该类别保存的状态条目过多，请先清理")
				return
			}
		}
		stamp := versionStr()
		if _, err := db.Exec(
			`INSERT INTO client_state(shop_id, scope, name, body, updated_at) VALUES(?,?,?,?,?)
			 ON CONFLICT(shop_id, scope, name) DO UPDATE SET body=excluded.body, updated_at=excluded.updated_at`,
			sid, in.Scope, in.Name, string(body), stamp); err != nil {
			writeServerError(w, "保存本地状态", err)
			return
		}
		writeJSON(w, map[string]interface{}{"ok": true, "updated_at": stamp, "saved_at": in.SavedAt})

	case "DELETE":
		scope := strings.TrimSpace(q.Get("scope"))
		if !validClientStateScope(scope) {
			writeError(w, 400, "scope 只能是 draft 或 prefs")
			return
		}
		name := strings.TrimSpace(q.Get("name"))
		if name == "" {
			// 不带 name 表示清空整类（例如退出登录时清掉本店草稿）
			if _, err := db.Exec(`DELETE FROM client_state WHERE shop_id=? AND scope=?`, sid, scope); err != nil {
				writeServerError(w, "清理本地状态", err)
				return
			}
			writeJSON(w, map[string]bool{"ok": true})
			return
		}
		if !clientStateNameRe.MatchString(name) {
			writeError(w, 400, "name 只能是小写字母、数字、下划线和短横线")
			return
		}
		if _, err := db.Exec(`DELETE FROM client_state WHERE shop_id=? AND scope=? AND name=?`, sid, scope, name); err != nil {
			writeServerError(w, "清理本地状态", err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})

	default:
		writeError(w, 405, "method not allowed")
	}
}
