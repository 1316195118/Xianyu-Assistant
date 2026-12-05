package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// 客户端状态（草稿 / 界面偏好）必须在服务端有副本：
// 浏览器 localStorage 只能是缓存，清一次站点数据不能把用户敲的内容清掉。
func TestClientStateDraftRoundTrip(t *testing.T) {
	h := newExtrasEnv(t)

	body := map[string]interface{}{
		"form":     map[string]interface{}{"product": "罗技 G304", "buy_price": 89, "note": "含邮"},
		"saved_at": 1700000000000,
	}
	w := doExtrasReq(h, "PUT", "/api/client-state", map[string]interface{}{
		"scope": "draft", "name": "record", "body": body, "saved_at": 1700000000000,
	})
	if w.Code != 200 {
		t.Fatalf("保存草稿应 200，实际 %d：%s", w.Code, w.Body.String())
	}

	got := doExtrasReq(h, "GET", "/api/client-state?scope=draft", nil)
	if got.Code != 200 {
		t.Fatalf("读取草稿应 200，实际 %d", got.Code)
	}
	var out struct {
		Items []struct {
			Name      string          `json:"name"`
			Body      json.RawMessage `json:"body"`
			UpdatedAt string          `json:"updated_at"`
		} `json:"items"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if len(out.Items) != 1 {
		t.Fatalf("应只有 1 条草稿，实际 %d", len(out.Items))
	}
	if out.Items[0].Name != "record" {
		t.Fatalf("name 应为 record，实际 %q", out.Items[0].Name)
	}
	if out.Items[0].UpdatedAt == "" {
		t.Fatal("updated_at 不应为空")
	}
	var back struct {
		Form map[string]interface{} `json:"form"`
	}
	if err := json.Unmarshal(out.Items[0].Body, &back); err != nil {
		t.Fatalf("body 应是原样 JSON 而不是字符串: %v", err)
	}
	if back.Form["product"] != "罗技 G304" {
		t.Fatalf("草稿内容被改动：%v", back.Form["product"])
	}

	// 再保存一次：同一 name 走覆盖，不产生第二行
	w = doExtrasReq(h, "PUT", "/api/client-state", map[string]interface{}{
		"scope": "draft", "name": "record",
		"body": map[string]interface{}{"form": map[string]interface{}{"product": "新值"}, "saved_at": 1700000001000},
	})
	if w.Code != 200 {
		t.Fatalf("覆盖保存应 200，实际 %d", w.Code)
	}
	got = doExtrasReq(h, "GET", "/api/client-state?scope=draft", nil)
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	if len(out.Items) != 1 {
		t.Fatalf("覆盖保存后仍应只有 1 条，实际 %d", len(out.Items))
	}
	if !strings.Contains(string(out.Items[0].Body), "新值") {
		t.Fatalf("第二次保存未生效：%s", out.Items[0].Body)
	}
}

// TestClientStateDeleteClearsDraft 验证客户端、状态、删除、清除、草稿相关回归场景。
func TestClientStateDeleteClearsDraft(t *testing.T) {
	h := newExtrasEnv(t)
	doExtrasReq(h, "PUT", "/api/client-state", map[string]interface{}{
		"scope": "draft", "name": "record", "body": map[string]interface{}{"form": map[string]interface{}{"product": "x"}},
	})
	if w := doExtrasReq(h, "DELETE", "/api/client-state?scope=draft&name=record", nil); w.Code != 200 {
		t.Fatalf("删除应 200，实际 %d", w.Code)
	}
	got := doExtrasReq(h, "GET", "/api/client-state?scope=draft", nil)
	if !strings.Contains(got.Body.String(), `"items":[]`) {
		t.Fatalf("删除后应为空列表，实际 %s", got.Body.String())
	}
	// 删除幂等：再删一次仍 200
	if w := doExtrasReq(h, "DELETE", "/api/client-state?scope=draft&name=record", nil); w.Code != 200 {
		t.Fatalf("重复删除应仍 200，实际 %d", w.Code)
	}
}

// TestClientStateIsolatedPerShop 验证客户端、状态、隔离、每个、店铺相关回归场景。
func TestClientStateIsolatedPerShop(t *testing.T) {
	h := newExtrasEnv(t)
	res, err := db.Exec(`INSERT INTO shops(name, color, created_at, updated_at) VALUES('二店','#888',?,?)`, nowStr(), nowStr())
	if err != nil {
		t.Fatalf("建店失败: %v", err)
	}
	other, _ := res.LastInsertId()

	// 默认店铺写草稿
	doExtrasReq(h, "PUT", "/api/client-state", map[string]interface{}{
		"scope": "draft", "name": "record", "body": map[string]interface{}{"form": map[string]interface{}{"product": "一号店的草稿"}},
	})

	// 换到二店读：不应看到一号店的草稿（跨店串数据是最严重的一类问题）
	req, _ := http.NewRequest("GET", "/api/client-state?scope=draft", nil)
	req.Header.Set(shopHeader, strconv.FormatInt(other, 10))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("二店读取应 200，实际 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("二店不应读到一号店草稿，实际 %s", w.Body.String())
	}
}

// TestClientStateRejectsInvalidInput 验证客户端、状态、rejects、无效、输入相关回归场景。
func TestClientStateRejectsInvalidInput(t *testing.T) {
	h := newExtrasEnv(t)
	cases := []struct {
		name string
		body interface{}
	}{
		{"未知 scope", map[string]interface{}{"scope": "hack", "name": "record", "body": map[string]interface{}{"a": 1}}},
		{"非法 name", map[string]interface{}{"scope": "draft", "name": "../etc/passwd", "body": map[string]interface{}{"a": 1}}},
		{"body 是字符串", map[string]interface{}{"scope": "draft", "name": "record", "body": "not-json-object"}},
		{"body 是数字", map[string]interface{}{"scope": "draft", "name": "record", "body": 42}},
	}
	for _, c := range cases {
		if w := doExtrasReq(h, "PUT", "/api/client-state", c.body); w.Code != 400 {
			t.Fatalf("%s 应 400，实际 %d：%s", c.name, w.Code, w.Body.String())
		}
	}
	// GET 也必须校验 scope，避免用它探测未定义的分区
	if w := doExtrasReq(h, "GET", "/api/client-state?scope=nope", nil); w.Code != 400 {
		t.Fatalf("GET 非法 scope 应 400，实际 %d", w.Code)
	}
}

// TestClientStateRejectsOversizeBody 验证客户端、状态、rejects、超大、请求体相关回归场景。
func TestClientStateRejectsOversizeBody(t *testing.T) {
	h := newExtrasEnv(t)
	big := strings.Repeat("x", 100<<10)
	w := doExtrasReq(h, "PUT", "/api/client-state", map[string]interface{}{
		"scope": "draft", "name": "record", "body": map[string]interface{}{"note": big},
	})
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超大草稿应 413，实际 %d", w.Code)
	}
}

// 草稿自动保存是高频写入：不能每存一次就给整库读缓存清场、往审计表插一行。
// 否则别人正在看的明细会被反复触发重查，审计里也全是草稿噪音。
func TestClientStateWritesStayQuiet(t *testing.T) {
	h := newExtrasEnv(t)
	var before int
	db.QueryRow(`SELECT COUNT(*) FROM operation_audit`).Scan(&before)

	for i := 0; i < 5; i++ {
		if w := doExtrasReq(h, "PUT", "/api/client-state", map[string]interface{}{
			"scope": "draft", "name": "record",
			"body": map[string]interface{}{"form": map[string]interface{}{"note": i}},
		}); w.Code != 200 {
			t.Fatalf("保存应 200，实际 %d", w.Code)
		}
	}
	var after int
	db.QueryRow(`SELECT COUNT(*) FROM operation_audit`).Scan(&after)
	if after != before {
		t.Fatalf("草稿保存不应写审计：前 %d 后 %d", before, after)
	}
}
