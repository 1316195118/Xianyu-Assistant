package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------- 对外访问地址（分享链接用）----------

// 生效顺序：设置页里填的 > SITE_ORIGIN 环境变量 > 按当前请求推断。
// 之所以要能在界面上配：反代（Nginx/Caddy）终止 TLS 后回源是 http + 内网 IP，
// 服务端自己看不出真实域名，只有用户知道；让用户填一次，就不用教他改 systemd。
var (
	siteOriginCache atomic.Value // string，空串表示未配置
	siteOriginOnce  sync.Once
)

// normalizeSiteOrigin 只接受「协议 + 域名[:端口]」，拒绝路径、查询串和账号密码：
// 分享链接是 origin + /s/<token>，带路径会让拼接结果错位。
func normalizeSiteOrigin(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > 200 {
		return "", fmt.Errorf("地址太长")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("地址格式不对")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("要以 http:// 或 https:// 开头")
	}
	if u.User != nil {
		return "", fmt.Errorf("不要带账号密码")
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("只填域名，不要带路径")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("只填域名，不要带参数")
	}
	host := safeRequestHost(u.Host)
	if host == "" {
		return "", fmt.Errorf("域名或 IP 不合法")
	}
	return u.Scheme + "://" + host, nil
}

// siteOriginFromDB 读缓存，首次访问时从 settings 表加载。
// db 可能还没初始化（单元测试里只测 HTML 渲染），此时按未配置处理。
func siteOriginFromDB() string {
	if db == nil {
		return ""
	}
	siteOriginOnce.Do(func() {
		v, err := normalizeSiteOrigin(getSetting("site_origin"))
		if err != nil {
			v = ""
		}
		siteOriginCache.Store(v)
	})
	if v, ok := siteOriginCache.Load().(string); ok {
		return v
	}
	return ""
}

// refreshSiteOriginCache 更新对外访问地址的进程内缓存。
func refreshSiteOriginCache(v string) {
	siteOriginCache.Store(v)
}

// effectiveSiteOrigin 给 requestOrigin 用：DB 优先，其次环境变量。
func effectiveSiteOrigin() string {
	if v := siteOriginFromDB(); v != "" {
		return v
	}
	if v, err := normalizeSiteOrigin(os.Getenv("SITE_ORIGIN")); err == nil {
		return v
	}
	return ""
}

// siteOriginEnv 读取并规范化 SITE_ORIGIN；配置无效时返回空值。
func siteOriginEnv() string {
	if v, err := normalizeSiteOrigin(os.Getenv("SITE_ORIGIN")); err == nil {
		return v
	}
	return ""
}

// siteOriginSource 返回当前对外访问地址来自数据库、环境变量还是请求推断。
func siteOriginSource() string {
	if siteOriginFromDB() != "" {
		return "db"
	}
	if siteOriginEnv() != "" {
		return "env"
	}
	return "auto"
}

// resetSiteOriginCacheForTest 重置对外访问地址缓存，供测试隔离状态。
func resetSiteOriginCacheForTest() {
	siteOriginCache = atomic.Value{}
	siteOriginOnce = sync.Once{}
}

// ---------- 应用设置（识别 API 前端配置）----------

func getSetting(key string) string {
	var v string
	if err := db.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&v); err != nil {
		return ""
	}
	return v
}

// setSetting 写入或覆盖一个应用设置项。
func setSetting(key, value string) error {
	_, err := db.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, value)
	return err
}

// effectiveEngine：识别引擎，local(本地 OCR 默认) | vision(视觉大模型)
func effectiveEngine() string {
	if v := getSetting("ocr_engine"); v == "vision" {
		return "vision"
	}
	if os.Getenv("OCR_ENGINE") == "vision" {
		return "vision"
	}
	return "local"
}

// effectiveOCRConfig：数据库设置优先，未设置则回退环境变量
func effectiveOCRConfig() (base, key, model string) {
	base = getSetting("ocr_api_base")
	if base == "" {
		base = os.Getenv("OCR_API_BASE")
	}
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	key = getSetting("ocr_api_key")
	if key == "" {
		key = os.Getenv("OCR_API_KEY")
	}
	model = getSetting("ocr_model")
	if model == "" {
		model = os.Getenv("OCR_MODEL")
	}
	if model == "" {
		model = "gpt-4o-mini"
	}
	return
}

// maskKey 遮罩 API 密钥中间字符，只保留前后四位供用户核对。
func maskKey(k string) string {
	if k == "" {
		return ""
	}
	if len(k) <= 8 {
		return strings.Repeat("*", len(k))
	}
	return k[:4] + strings.Repeat("*", 6) + k[len(k)-4:]
}

// handleSettings 读取或更新识别、备份、访问地址等全局设置，并隐藏敏感密钥。
func handleSettings(w http.ResponseWriter, r *http.Request) {
	if !isGlobalAdmin(r) {
		writeError(w, 403, "系统设置需要全局管理员登录")
		return
	}
	switch r.Method {
	case "GET":
		base, key, model := effectiveOCRConfig()
		source := "env"
		if getSetting("ocr_api_key") != "" || getSetting("ocr_api_base") != "" || getSetting("ocr_model") != "" {
			source = "db"
		}
		writeJSON(w, map[string]interface{}{
			"ocr_engine":         effectiveEngine(),
			"ocr_api_base":       base,
			"ocr_model":          model,
			"has_key":            key != "",
			"masked_key":         maskKey(key),
			"source":             source,
			"env_fallback":       os.Getenv("OCR_API_KEY") != "",
			"has_readonly":       getSetting("readonly_password_hash") != "",
			"site_origin":        siteOriginFromDB(),
			"site_origin_env":    siteOriginEnv(),
			"site_origin_source": siteOriginSource(),
		})
	case "PUT":
		var in struct {
			OCREngine             string  `json:"ocr_engine"`
			OCRAPIBase            *string `json:"ocr_api_base"`
			OCRAPIKey             string  `json:"ocr_api_key"`
			OCRModel              *string `json:"ocr_model"`
			ClearKey              bool    `json:"clear_key"`
			SiteOrigin            *string `json:"site_origin"`
			ReadOnlyPassword      string  `json:"readonly_password"`
			ClearReadOnlyPassword bool    `json:"clear_readonly_password"`
		}
		if !decodeJSONBody(w, r, &in, maxSettingsJSONBody) {
			return
		}
		if in.SiteOrigin != nil {
			v, err := normalizeSiteOrigin(*in.SiteOrigin)
			if err != nil {
				writeError(w, 400, "对外访问地址不合法："+err.Error())
				return
			}
			if err := setSetting("site_origin", v); err != nil {
				writeError(w, 500, "保存失败")
				return
			}
			refreshSiteOriginCache(v)
		}
		if in.OCREngine == "local" || in.OCREngine == "vision" {
			if err := setSetting("ocr_engine", in.OCREngine); err != nil {
				writeError(w, 500, "保存失败")
				return
			}
		}
		if in.OCRAPIBase != nil {
			if err := setSetting("ocr_api_base", strings.TrimSpace(*in.OCRAPIBase)); err != nil {
				writeError(w, 500, "保存失败")
				return
			}
		}
		if in.OCRModel != nil {
			if err := setSetting("ocr_model", strings.TrimSpace(*in.OCRModel)); err != nil {
				writeError(w, 500, "保存失败")
				return
			}
		}
		if in.ClearKey {
			setSetting("ocr_api_key", "")
		} else if strings.TrimSpace(in.OCRAPIKey) != "" {
			setSetting("ocr_api_key", strings.TrimSpace(in.OCRAPIKey))
		}
		// 只读密码：存 settings 表的 readonly_password_hash（+ 独立 salt）。
		// 必须先有管理密码：否则「只读」这个限制没有主语，任何人都能直接读写，
		// 只读密码只会变成一个看似安全、实际毫无边界的入口。
		if in.ClearReadOnlyPassword {
			clearReadonlyPassword()
		} else if in.ReadOnlyPassword != "" {
			if !authEnabled() {
				writeError(w, 400, "请先设置管理密码（访问密码），再设置只读密码")
				return
			}
			if len([]rune(in.ReadOnlyPassword)) < 4 {
				writeError(w, 400, "只读密码至少 4 位")
				return
			}
			if err := setReadonlyPassword(in.ReadOnlyPassword); err != nil {
				writeError(w, 500, "保存失败")
				return
			}
		}
		writeJSON(w, map[string]bool{"ok": true})
	default:
		writeError(w, 405, "method not allowed")
	}
}

// handleSettingsVerify 用当前生效配置发一个最小文本请求，验证端点、密钥和模型。
func handleSettingsVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeError(w, 405, "method not allowed")
		return
	}
	if !isGlobalAdmin(r) {
		writeError(w, 403, "测试识别配置需要全局管理员登录")
		return
	}
	base, key, model := effectiveOCRConfig()
	if key == "" {
		writeError(w, 400, "尚未配置 API Key")
		return
	}
	payload := map[string]interface{}{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": "回复 OK 两个字母即可"},
		},
		"max_tokens":  10,
		"temperature": 0,
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest("POST", strings.TrimRight(base, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		writeServerError(w, "操作", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeError(w, 502, "连接失败: "+err.Error())
		return
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		writeError(w, 502, fmt.Sprintf("接口返回 %d: %s", resp.StatusCode, truncate(string(rb), 300)))
		return
	}
	writeJSON(w, map[string]interface{}{"ok": true, "model": model, "message": "连接正常，识别功能可用"})
}

// ---------- 运费标签 ----------

func handleTags(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "GET":
		rows, err := db.Query("SELECT id, name FROM ship_tags ORDER BY id")
		if err != nil {
			writeError(w, 500, "查询失败")
			return
		}
		defer rows.Close()
		tags := []map[string]interface{}{}
		for rows.Next() {
			var id int64
			var name string
			rows.Scan(&id, &name)
			tags = append(tags, map[string]interface{}{"id": id, "name": name})
		}
		writeJSON(w, tags)
	case "POST":
		if !isGlobalAdmin(r) {
			writeError(w, 403, "运费标签属于全局设置，需要全局管理员登录")
			return
		}
		var in struct {
			Name string `json:"name"`
		}
		if !decodeJSONBody(w, r, &in, maxSmallJSONBody) {
			return
		}
		name := strings.TrimSpace(in.Name)
		if name == "" {
			writeError(w, 400, "标签名不能为空")
			return
		}
		res, err := db.Exec("INSERT OR IGNORE INTO ship_tags(name, created_at) VALUES(?,?)", name, nowStr())
		if err != nil {
			writeError(w, 500, "新增失败")
			return
		}
		id, _ := res.LastInsertId()
		writeJSON(w, map[string]interface{}{"id": id, "name": name})
	default:
		writeError(w, 405, "method not allowed")
	}
}

// handleTagByID 删除指定运费标签，并保留历史记录中已有的标签文本。
func handleTagByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != "DELETE" {
		writeError(w, 405, "method not allowed")
		return
	}
	if !isGlobalAdmin(r) {
		writeError(w, 403, "运费标签属于全局设置，需要全局管理员登录")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/tags/")
	if id == "" {
		writeError(w, 400, "无效 id")
		return
	}
	res, err := db.Exec("DELETE FROM ship_tags WHERE id=?", id)
	if err != nil {
		writeError(w, 500, "删除失败")
		return
	}
	// 标签已经不存在（别的设备删过 / 脏 id）时明确告知，不假装成功。
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, 404, "标签不存在")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}
