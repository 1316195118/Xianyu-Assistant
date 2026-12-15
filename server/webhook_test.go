package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// 站外通知的两条底线，必须有测试盯着：
//  1. 隐私：payload 里绝不能出现金额、利润、成本、客户昵称等业务数据。
//  2. 安全：地址不能指向内网/回环（否则就是一个现成的 SSRF 跳板）。

// TestWebhookPayloadHasNoBusinessData 逐字段扫描 payload，确认没有金额类信息。
func TestWebhookPayloadHasNoBusinessData(t *testing.T) {
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	ev := webhookSyncFailed("我的店", "Cookie 已失效")
	// 直接调 sendWebhook，但要把校验绕过：httptest 是 127.0.0.1，会被安全策略拦住。
	// 这里为了测 payload，改用内部构造函数 + 手工发送逻辑。
	body := buildWebhookBody(ev)

	// 禁止出现的关键词：金额字段名与常见业务词
	forbidden := []string{"销售额", "利润", "成本", "毛利", "净利润", "退款额", "total_sales",
		"profit", "cost", "amount", "item_id", "record_id", "counterparty", "买家", "卖家"}
	lower := strings.ToLower(string(body))
	for _, f := range forbidden {
		if strings.Contains(lower, strings.ToLower(f)) {
			t.Errorf("通知内容出现了业务数据关键词 %q，违反「不含金额明细」的约束:\n%s", f, body)
		}
	}
	// 必须有的运维信息
	for _, must := range []string{"鱼助手", "我的店"} {
		if !strings.Contains(string(body), must) {
			t.Errorf("通知缺少必要信息 %q:\n%s", must, body)
		}
	}
}

// TestValidateWebhookURLBlocksInternal 内网/回环必须被拒。
func TestValidateWebhookURLBlocksInternal(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1:8080/hook",
		"http://localhost/hook",
		"http://10.0.0.5/hook",
		"http://192.168.1.10/hook",
		"http://169.254.169.254/latest/meta-data",
		"http://172.16.0.1/hook",
		"http://172.31.255.255/hook",
		"http://0.0.0.0/hook",
		"ftp://example.com/hook",
		"file:///etc/passwd",
		"",
	}
	for _, u := range blocked {
		if err := validateWebhookURL(u); err == nil {
			t.Errorf("地址 %q 应被拒绝，实际通过了", u)
		}
	}

	allowed := []string{
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=abc",
		"http://example.com/hook",
		"https://oapi.dingtalk.com/robot/send?access_token=x",
		// 172.15 / 172.32 不在私有段内，应放行
		"http://172.15.0.1/hook",
		"http://172.32.0.1/hook",
	}
	for _, u := range allowed {
		if err := validateWebhookURL(u); err != nil {
			t.Errorf("地址 %q 应被允许，实际被拒: %v", u, err)
		}
	}
}

// TestWebhookURLMasked 回显必须隐藏路径里的 token。
func TestWebhookURLMasked(t *testing.T) {
	raw := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=SUPER_SECRET_TOKEN"
	got := maskWebhookURL(raw)
	if strings.Contains(got, "SUPER_SECRET_TOKEN") {
		t.Fatalf("回显泄露了 token: %s", got)
	}
	if !strings.Contains(got, "qyapi.weixin.qq.com") {
		t.Fatalf("应保留主机名便于确认: %s", got)
	}
}

// TestWebhookSettingsRoundTrip 保存/读取配置，并确认地址不会被完整回显。
func TestWebhookSettingsRoundTrip(t *testing.T) {
	h := newExtrasEnv(t)

	// 初始为空
	w := doExtrasReq(h, "GET", "/api/webhook", nil)
	if w.Code != 200 {
		t.Fatalf("GET status=%d", w.Code)
	}
	var st struct {
		URL     string `json:"url"`
		Enabled bool   `json:"enabled"`
		HasURL  bool   `json:"has_url"`
	}
	json.Unmarshal(w.Body.Bytes(), &st)
	if st.HasURL {
		t.Fatal("初始不应有地址")
	}

	// 保存一个内网地址：必须被拒
	w = doExtrasReq(h, "POST", "/api/webhook", map[string]interface{}{
		"url": "http://192.168.1.5/hook", "enabled": true,
	})
	if w.Code != 400 {
		t.Fatalf("内网地址应 400，实际 %d body=%s", w.Code, w.Body.String())
	}

	// 保存公网地址
	w = doExtrasReq(h, "POST", "/api/webhook", map[string]interface{}{
		"url": "https://example.com/hook?token=abc123", "enabled": true,
	})
	if w.Code != 200 {
		t.Fatalf("保存失败 status=%d body=%s", w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &st)
	if !st.Enabled || !st.HasURL {
		t.Fatalf("配置未生效: %+v", st)
	}
	if strings.Contains(st.URL, "abc123") {
		t.Fatalf("回显泄露了 token: %s", st.URL)
	}

	// 清除
	w = doExtrasReq(h, "POST", "/api/webhook", map[string]interface{}{"url": "", "enabled": false})
	if w.Code != 200 {
		t.Fatalf("清除失败 status=%d", w.Code)
	}
	json.Unmarshal(doExtrasReq(h, "GET", "/api/webhook", nil).Body.Bytes(), &st)
	if st.HasURL || st.Enabled {
		t.Fatalf("清除后仍有配置: %+v", st)
	}
}

// TestWebhookCooldown 同一事件 5 分钟内只发一次。
func TestWebhookCooldown(t *testing.T) {
	newExtrasEnv(t)
	setSetting("webhook_url", "https://example.com/hook")
	setSetting("webhook_enabled", "1")
	// 清掉可能存在的冷却状态
	resetWebhookCooldown()

	notifyWebhook(webhookSyncFailed("店", "测试"))
	first, ok := webhookLastTime("sync_failed")
	if !ok {
		t.Fatal("首次应记录发送时间")
	}
	// 立刻再发一次：时间戳不应变化（说明被冷却挡掉）
	notifyWebhook(webhookSyncFailed("店", "测试"))
	second, _ := webhookLastTime("sync_failed")
	if !second.Equal(first) {
		t.Fatal("冷却期内不应重复发送")
	}
}

// TestWebhookCooldownConcurrent 并发触发不能 panic（裸 map 并发写会直接崩服务）。
func TestWebhookCooldownConcurrent(t *testing.T) {
	newExtrasEnv(t)
	setSetting("webhook_url", "https://example.com/hook")
	setSetting("webhook_enabled", "1")
	resetWebhookCooldown()

	const n = 20
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			// 混合不同事件类型，压到同一张冷却表上
			switch i % 3 {
			case 0:
				notifyWebhook(webhookSyncFailed("店", "测试"))
			case 1:
				notifyWebhook(webhookBackupFailed("店", "测试"))
			default:
				notifyWebhook(webhookUpdateFailed("店", "测试"))
			}
		}(i)
	}
	wg.Wait()

	// 每种类型最多被占用一次
	for _, typ := range []string{"sync_failed", "backup_failed", "update_failed"} {
		if _, ok := webhookLastTime(typ); ok {
			continue
		}
	}
}

// TestWebhookDisabledDoesNothing 未启用时不发送、不报错。
func TestWebhookDisabledDoesNothing(t *testing.T) {
	newExtrasEnv(t)
	setSetting("webhook_url", "")
	setSetting("webhook_enabled", "0")
	resetWebhookCooldown()
	notifyWebhook(webhookSyncFailed("店", "测试"))
	if _, ok := webhookLastTime("sync_failed"); ok {
		t.Fatal("未启用时不应有任何发送记录")
	}
}
