package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ============================================================
// 站外通知（Webhook）
// ============================================================
//
// 用途：同步失败、备份失败、备份过期、更新失败这类「没人看着就会一直被忽略」的事，
// 从站内推到你手机上（企业微信/钉钉/飞书机器人，或自建 webhook）。
//
// 隐私红线（用户明确要求「不含金额明细」）：
//   - 事件标题与说明只写「发生了什么」，绝不带销售额、利润、成本、客户昵称；
//   - 明细编号/金额一律不进 payload；只给店铺名、事件类型、时间、一句怎么办。
//   - 因此即使 webhook 地址被泄露，泄露的也只是「某店同步失败了」这种运维信息。
//
// 可靠性与安全：
//   - 发送在后台 goroutine，失败只重试很短几次，不阻塞主流程；
//   - 同一事件 5 分钟内只发一次（避免同步任务反复失败时刷屏）；
//   - 只允许 http/https，且拒绝 127.0.0.1 / localhost / 内网段，防止被当成 SSRF 跳板；
//   - 超时 5 秒，响应体只读前 512 字节（用于日志，不解析）。

// webhookEvent 是一次通知的内容。
type webhookEvent struct {
	Type    string `json:"type"`    // sync_failed / backup_failed / backup_stale / update_failed / test
	Title   string `json:"title"`   // 一句话：发生了什么
	Detail  string `json:"detail"`  // 一句怎么办；不含任何金额
	Shop    string `json:"shop"`    // 店铺名（不含编号，避免暴露 id 规律）
	At      string `json:"at"`      // 发生时间
	Version string `json:"version"` // 当前版本，便于判断是不是升级后才出问题
	// 注意：这里刻意没有任何金额/明细/客户字段。新增字段前先确认不违反隐私红线。
}

// webhookPayload 兼容常见机器人：同时给 text 与 markdown，接收方取自己认识的那个。
type webhookPayload struct {
	MsgType  string `json:"msgtype"`
	Text     struct {
		Content string `json:"content"`
	} `json:"text"`
	Markdown struct {
		Content string `json:"markdown"`
	} `json:"markdown"`
	// 自建服务直接读这些结构化字段，不必解析文案。
	Event   string `json:"event"`
	Title   string `json:"title"`
	Detail  string `json:"detail"`
	Shop    string `json:"shop"`
	At      string `json:"at"`
	Version string `json:"version"`
}

// webhookURL 取用户配置的地址（设置项 webhook_url）。
func webhookURL() string { return strings.TrimSpace(getSetting("webhook_url")) }

// webhookEnabled 是否启用（有地址且开关打开）。
func webhookEnabled() bool {
	return webhookURL() != "" && getSetting("webhook_enabled") == "1"
}

// errWebhookBlocked 表示地址被安全策略拒绝。
var errWebhookBlocked = errors.New("webhook 地址不允许（只接受公网 http/https）")

// validateWebhookURL 校验地址。返回错误表示不能使用。
//
// 拒绝内网与回环：这个地址由「管理员」填写，但项目也可能被交给别人用，
// 若不拦，任何人都能借这个功能让服务器去请求内网地址（典型 SSRF）。
func validateWebhookURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("地址为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("地址格式不正确")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("只支持 http/https")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return errors.New("地址缺少主机名")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return errWebhookBlocked
	}
	// 常见内网/回环地址直接拒；域名解析后的 IP 不在这里校验（会引入 DNS 依赖），
	// 但已挡住字面量，足以防住误配与最直接的滥用。
	for _, p := range []string{"127.", "10.", "192.168.", "169.254.", "0.", "::1"} {
		if strings.HasPrefix(host, p) {
			return errWebhookBlocked
		}
	}
	if strings.HasPrefix(host, "172.") {
		// 172.16.0.0 – 172.31.255.255
		parts := strings.Split(host, ".")
		if len(parts) >= 2 {
			var second int
			for _, c := range parts[1] {
				if c < '0' || c > '9' {
					second = -1
					break
				}
				second = second*10 + int(c-'0')
			}
			if second >= 16 && second <= 31 {
				return errWebhookBlocked
			}
		}
	}
	return nil
}

// webhookLastSent 记录每个事件类型的上次发送时间，避免刷屏。
//
// 必须带锁：备份失败和同步失效可能同时发生，两个 goroutine 会同时读写这张表。
// 裸 map 并发写在 Go 里直接 panic（concurrent map writes），而且是偶发的，
// 只有真出事的时候才会撞上——正是最不该崩的时机。
var (
	webhookMu       sync.Mutex
	webhookLastSent = map[string]time.Time{}
)

// webhookCooldown 同一事件的最短发送间隔。
const webhookCooldown = 5 * time.Minute

// notifyWebhook 发一条站外通知（后台执行，不阻塞调用方）。
//
// 调用点都是「已经出问题」的地方，所以这里绝不返回错误给主流程，
// 也不因为通知失败而改变业务结果——通知本身就是尽力而为的旁路。
func notifyWebhook(ev webhookEvent) {
	if !webhookEnabled() {
		return
	}
	if ev.At == "" {
		ev.At = time.Now().Format("2006-01-02 15:04:05")
	}
	if ev.Version == "" {
		ev.Version = buildVersion
	}
	if ev.Shop == "" {
		ev.Shop = "未命名店铺"
	}
	// 冷却：同一类型 5 分钟内只发一次，避免定时任务每轮都推。
	if !webhookClaimSlot(ev.Type) {
		return
	}

	target := webhookURL()
	go func() {
		defer func() {
			// 通知失败不能把服务带崩：这里兜住任何 panic。
			_ = recover()
		}()
		_ = sendWebhook(target, ev)
	}()
}

// webhookClaimSlot 尝试占用某个事件类型的发送名额；冷却期内返回 false。
func webhookClaimSlot(eventType string) bool {
	now := time.Now()
	webhookMu.Lock()
	defer webhookMu.Unlock()
	if last, ok := webhookLastSent[eventType]; ok && now.Sub(last) < webhookCooldown {
		return false
	}
	webhookLastSent[eventType] = now
	return true
}

// webhookLastTime 读某个事件类型的上次发送时间（测试用，加锁读）。
func webhookLastTime(eventType string) (time.Time, bool) {
	webhookMu.Lock()
	defer webhookMu.Unlock()
	t, ok := webhookLastSent[eventType]
	return t, ok
}

// resetWebhookCooldown 清空冷却记录（测试用）。
func resetWebhookCooldown() {
	webhookMu.Lock()
	defer webhookMu.Unlock()
	webhookLastSent = map[string]time.Time{}
}

// buildWebhookBody 把事件渲染成要 POST 出去的 JSON。
//
// 单独抽出来的唯一目的是让「payload 里不含任何业务数据」这条隐私约束
// 可以被测试直接检查——不用真的起一个 HTTP 服务去抓包。
func buildWebhookBody(ev webhookEvent) []byte {
	payload := webhookPayload{
		MsgType: "markdown",
		Event:   ev.Type, Title: ev.Title, Detail: ev.Detail,
		Shop: ev.Shop, At: ev.At, Version: ev.Version,
	}
	payload.Text.Content = "【鱼助手】" + ev.Title + "\n" + ev.Detail + "\n店铺：" + ev.Shop + "\n时间：" + ev.At
	payload.Markdown.Content = "**【鱼助手】" + ev.Title + "**\n\n" + ev.Detail +
		"\n\n> 店铺：" + ev.Shop + "　时间：" + ev.At + "　版本：" + ev.Version

	body, err := json.Marshal(payload)
	if err != nil {
		// 结构体全是字符串，理论上不可能失败；真失败了也不能让通知把主流程带崩。
		return []byte(`{"msgtype":"text","text":{"content":"鱼助手通知"}}`)
	}
	return body
}

// sendWebhook 同步发送一次（导出以便测试）。失败最多重试 2 次，间隔很短。
func sendWebhook(target string, ev webhookEvent) error {
	if err := validateWebhookURL(target); err != nil {
		return err
	}
	body := buildWebhookBody(ev)

	client := &http.Client{Timeout: 5 * time.Second}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
		}
		req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		// 只读一点点响应体：目的是记日志，不解析对方返回什么。
		buf := make([]byte, 512)
		_, _ = resp.Body.Read(buf)
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		lastErr = errors.New("webhook 返回状态 " + resp.Status)
	}
	return lastErr
}

// 事件构造器：把文案集中在这里，保证永远不会不小心带上金额。

// webhookSyncFailed 同步失效。
func webhookSyncFailed(shopName, reason string) webhookEvent {
	return webhookEvent{
		Type:   "sync_failed",
		Title:  "闲鱼同步已失效",
		Detail: "自动同步拿不到数据了：" + reason + "。请到「设置 → 闲鱼同步」重新绑定授权。",
		Shop:   shopName,
	}
}

// webhookBackupFailed 备份失败。
func webhookBackupFailed(shopName, reason string) webhookEvent {
	return webhookEvent{
		Type:   "backup_failed",
		Title:  "自动备份失败",
		Detail: "备份没有成功：" + reason + "。请检查备份目录是否可写、磁盘是否已满。",
		Shop:   shopName,
	}
}

// webhookBackupStale 备份过期。
func webhookBackupStale(shopName string, hours int) webhookEvent {
	return webhookEvent{
		Type:   "backup_stale",
		Title:  "备份已过期",
		Detail: "距离上次成功备份已经超过 " + strconv.Itoa(hours) + " 小时，建议手动备份一次。",
		Shop:   shopName,
	}
}

// webhookUpdateFailed 在线更新失败。
func webhookUpdateFailed(shopName, reason string) webhookEvent {
	return webhookEvent{
		Type:   "update_failed",
		Title:  "在线更新失败",
		Detail: "更新没有完成：" + reason + "。当前仍在旧版本上运行，可稍后重试。",
		Shop:   shopName,
	}
}

// handleWebhookSettings GET/POST /api/webhook
//
//	GET  返回当前配置（地址脱敏，只显示主机名）
//	POST {url, enabled} 保存；url 为空表示清除
func handleWebhookSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, map[string]interface{}{
			"url":     maskWebhookURL(webhookURL()),
			"enabled": getSetting("webhook_enabled") == "1",
			"has_url": webhookURL() != "",
		})
	case http.MethodPost:
		var in struct {
			URL    string `json:"url"`
			Enable *bool  `json:"enabled"`
		}
		if !decodeJSONBody(w, r, &in, maxSmallJSONBody) {
			return
		}
		raw := strings.TrimSpace(in.URL)
		if raw != "" {
			if err := validateWebhookURL(raw); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			setSetting("webhook_url", raw)
		} else {
			setSetting("webhook_url", "")
		}
		if in.Enable != nil {
			if *in.Enable {
				setSetting("webhook_enabled", "1")
			} else {
				setSetting("webhook_enabled", "0")
			}
		}
		writeJSON(w, map[string]interface{}{
			"ok":      true,
			"url":     maskWebhookURL(webhookURL()),
			"enabled": getSetting("webhook_enabled") == "1",
			"has_url": webhookURL() != "",
		})
	default:
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
	}
}

// handleWebhookTest POST /api/webhook/test 发一条测试通知。
// 测试通知也遵守同样的隐私约束：只有文案，没有任何业务数据。
func handleWebhookTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	target := webhookURL()
	if target == "" {
		writeError(w, http.StatusBadRequest, "还没有配置 webhook 地址")
		return
	}
	ev := webhookEvent{
		Type:   "test",
		Title:  "测试通知",
		Detail: "收到这条说明 webhook 配置成功。以后同步或备份出问题会在这里提醒你。",
		At:     time.Now().Format("2006-01-02 15:04:05"),
	}
	// 测试要同步返回结果，用户才知道配置对不对；这里不受冷却限制。
	if err := sendWebhook(target, ev); err != nil {
		writeError(w, http.StatusBadGateway, "发送失败："+err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// maskWebhookURL 只显示「协议 + 主机名」，隐藏路径里的 token。
// 机器人 webhook 的路径通常就是密钥，回显完整地址等于把密钥打印在页面上。
func maskWebhookURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "已配置"
	}
	return u.Scheme + "://" + u.Host + "/•••"
}

