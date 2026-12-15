package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// openBrokenDBForTest 返回一个「打开成功但 Ping 必然失败」的连接：
// 指向一个不存在的深层目录，SQLite 无法创建文件。
func openBrokenDBForTest(t *testing.T) *sql.DB {
	t.Helper()
	missing := filepath.Join(t.TempDir(), "no-such-dir", "deep", "none.db")
	d, err := sql.Open("sqlite", missing+"?_pragma=busy_timeout(500)")
	if err != nil {
		t.Fatalf("构造坏连接失败: %v", err)
	}
	d.SetMaxOpenConns(1)
	t.Cleanup(func() { d.Close() })
	if err := d.Ping(); err == nil {
		t.Fatalf("构造失败：指向不存在目录的连接竟然 Ping 成功")
	}
	return d
}

// healthBody 解析探活响应，同时保留原始 JSON 方便断言字段不再丢失。
func healthBody(t *testing.T, resp *httptest.ResponseRecorder) (map[string]interface{}, []byte) {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal(resp.Body.Bytes(), &m); err != nil {
		t.Fatalf("探活响应不是合法 JSON: %v %s", err, resp.Body.String())
	}
	return m, resp.Body.Bytes()
}

// TestHealthOKWhenDatabaseUsable 正常态：200 + ok:true + db:true，且版本字段仍可免登录读取。
func TestHealthOKWhenDatabaseUsable(t *testing.T) {
	newExtrasEnv(t)
	req := httptest.NewRequest("GET", "/api/health", nil)
	rr := httptest.NewRecorder()
	handleHealth(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("数据库正常时探活应为 200，实际 %d %s", rr.Code, rr.Body.String())
	}
	m, _ := healthBody(t, rr)
	if m["ok"] != true || m["db"] != true {
		t.Fatalf("正常态 ok/db 应为 true: %v", m)
	}
	if s, _ := m["build"].(string); s == "" {
		t.Fatalf("build 字段缺失: %v", m)
	}
	if _, ok := m["backup_last"]; !ok {
		t.Fatalf("backup_last 字段缺失: %v", m)
	}
}

// TestHealthFailsWhenDatabaseUnusable 探活的隐式不变量：
// 进程活着但数据库不可用，绝不能报健康——否则编排系统永远不重启、监控永远不告警。
// 这里把全局 db 替换成一个指向已关闭文件的连接，模拟「连不上」。
func TestHealthFailsWhenDatabaseUnusable(t *testing.T) {
	newExtrasEnv(t)
	origDB := db
	defer func() { db = origDB }()

	db = openBrokenDBForTest(t)

	req := httptest.NewRequest("GET", "/api/health", nil)
	rr := httptest.NewRecorder()
	handleHealth(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("数据库不可用时探活应为 503，实际 %d %s", rr.Code, rr.Body.String())
	}
	m, _ := healthBody(t, rr)
	if m["ok"] != false {
		t.Fatalf("数据库不可用仍报 ok=%v", m["ok"])
	}
	if m["db"] != false {
		t.Fatalf("数据库不可用仍报 db=%v", m["db"])
	}
	// 版本字段仍要在，方便运维在故障时确认跑的是哪个版本。
	if s, _ := m["build"].(string); s == "" {
		t.Fatalf("故障响应里丢了 build 字段: %v", m)
	}
}

// TestHealthSkipsAuthEvenWithPassword 探针必须免鉴权：
// 设置管理密码后，容器内不带 Cookie 的 wget 仍要能拿到 200，否则 Docker 会一直判不健康。
func TestHealthSkipsAuthEvenWithPassword(t *testing.T) {
	h := newExtrasEnv(t)
	setShopPassword(t, defaultShopID, "shop-pass")

	// 明确不带任何 Cookie
	w := doExtrasReq(h, "GET", "/api/health", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("设有密码时免鉴权探活失败: %d %s", w.Code, w.Body.String())
	}
	m, _ := healthBody(t, w)
	if m["ok"] != true {
		t.Fatalf("设有密码时探活 ok 应为 true: %v", m)
	}

	// 对照组：需要鉴权的版本接口在同样条件下必须是 401，
	// 证明「换探针」不是多余改动，而是原探针在设密码后会失败。
	if v := doExtrasReq(h, "GET", "/api/version", nil); v.Code != http.StatusUnauthorized {
		t.Fatalf("未登录访问 /api/version 应为 401，实际 %d", v.Code)
	}
}

// TestHealthRejectsNonGET 探活只支持 GET。
func TestHealthRejectsNonGET(t *testing.T) {
	newExtrasEnv(t)
	req := httptest.NewRequest("POST", "/api/health", nil)
	rr := httptest.NewRecorder()
	handleHealth(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/health 应为 405，实际 %d", rr.Code)
	}
}
