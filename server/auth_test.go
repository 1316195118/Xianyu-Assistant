package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHashPasswordScryptAndVerify 验证哈希、密码、scrypt、与、验证相关回归场景。
func TestHashPasswordScryptAndVerify(t *testing.T) {
	h, err := hashPassword("s3cret-pass", "")
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if !strings.HasPrefix(h, "scrypt$") {
		t.Fatalf("新哈希应为 scrypt 格式，实际 %q", h)
	}
	if !verifyPassword("s3cret-pass", h, "") {
		t.Error("正确密码应通过校验")
	}
	if verifyPassword("wrong-pass", h, "") {
		t.Error("错误密码不应通过")
	}
	h2, _ := hashPassword("s3cret-pass", "")
	if h == h2 {
		t.Error("随机 salt 应产生不同哈希")
	}
}

// TestSessionCookieSecureFollowsRequestScheme 验证会话、Cookie、安全、跟随、请求、协议相关回归场景。
func TestSessionCookieSecureFollowsRequestScheme(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_CIDRS", "192.0.2.1/32")
	resetTrustedProxyCacheForTest()
	t.Cleanup(resetTrustedProxyCacheForTest)
	httpReq := httptest.NewRequest("POST", "http://example.test/api/auth/login", nil)
	httpRec := httptest.NewRecorder()
	setSessionCookie(httpRec, httpReq, "token")
	httpCookies := httpRec.Result().Cookies()
	if len(httpCookies) != 1 || httpCookies[0].Secure {
		t.Fatalf("局域网 HTTP 会话不应带 Secure：%+v", httpCookies)
	}

	httpsReq := httptest.NewRequest("POST", "http://example.test/api/auth/login", nil)
	httpsReq.Header.Set("X-Forwarded-Proto", "https, http")
	httpsRec := httptest.NewRecorder()
	setSessionCookie(httpsRec, httpsReq, "token")
	httpsCookies := httpsRec.Result().Cookies()
	if len(httpsCookies) != 1 || !httpsCookies[0].Secure {
		t.Fatalf("HTTPS 反代会话应带 Secure：%+v", httpsCookies)
	}
}

// TestVerifyLegacySHA256 验证验证、legacy、SHA-256相关回归场景。
func TestVerifyLegacySHA256(t *testing.T) {
	legacy := hashPasswordLegacy("adminpw", "s1")
	if !verifyPassword("adminpw", legacy, "s1") {
		t.Error("旧格式正确密码应通过")
	}
	if verifyPassword("bad", legacy, "s1") {
		t.Error("旧格式错误密码应拒绝")
	}
	if verifyPassword("adminpw", "", "s1") {
		t.Error("空哈希应拒绝")
	}
}

// TestLoginUpgradesLegacyHash 验证登录、升级、legacy、哈希相关回归场景。
func TestLoginUpgradesLegacyHash(t *testing.T) {
	h := newExtrasEnv(t)
	setSetting("auth_salt", "s1")
	setSetting("auth_hash", hashPasswordLegacy("adminpw", "s1"))
	resetLoginLimiter()

	w := doExtrasReq(h, "POST", "/api/auth/login", map[string]string{"password": "adminpw"})
	if w.Code != 200 {
		t.Fatalf("旧密码登录失败: %d %s", w.Code, w.Body.String())
	}
	if !strings.HasPrefix(getSetting("auth_hash"), "scrypt$") {
		t.Errorf("登录后应透明升级为 scrypt，实际 %q", getSetting("auth_hash"))
	}

	resetLoginLimiter()
	w2 := doExtrasReq(h, "POST", "/api/auth/login", map[string]string{"password": "adminpw"})
	if w2.Code != 200 {
		t.Fatalf("升级后再次登录失败: %d %s", w2.Code, w2.Body.String())
	}
}

// TestSetPasswordMinLength 验证设置、密码、最小值、长度相关回归场景。
func TestSetPasswordMinLength(t *testing.T) {
	h := newExtrasEnv(t)
	setSetting("auth_hash", "")
	resetLoginLimiter()

	w := doExtrasReq(h, "PUT", "/api/auth/password", map[string]interface{}{"password": "1234"})
	if w.Code != 400 {
		t.Errorf("4 位密码应 400，实际 %d %s", w.Code, w.Body.String())
	}
	w2 := doExtrasReq(h, "PUT", "/api/auth/password", map[string]interface{}{"password": "12345678"})
	if w2.Code != 200 {
		t.Errorf("8 位密码应 200，实际 %d %s", w2.Code, w2.Body.String())
	}
	if !strings.HasPrefix(getSetting("auth_hash"), "scrypt$") {
		t.Errorf("设置的密码应为 scrypt，实际 %q", getSetting("auth_hash"))
	}
}

// 只读密码不能脱离管理密码单独存在：没有管理密码时，任何请求本就畅通，
// 只读限制没有意义，还会让管理员误以为已经收紧了权限。
func TestReadonlyPasswordRequiresGlobalPassword(t *testing.T) {
	h := newExtrasEnv(t)
	setSetting("auth_hash", "")
	setSetting("auth_salt", "")
	clearReadonlyPassword()

	w := doExtrasReq(h, "PUT", "/api/settings", map[string]interface{}{"readonly_password": "readonly1"})
	if w.Code != 400 {
		t.Fatalf("未设管理密码时设置只读密码应 400，实际 %d %s", w.Code, w.Body.String())
	}
	if getSetting("readonly_password_hash") != "" {
		t.Error("被拒绝时不应写入只读密码")
	}

	if _, err := hashPassword("adminpass", ""); err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	wLogin := doExtrasReq(h, "PUT", "/api/auth/password", map[string]interface{}{"password": "adminpass"})
	if wLogin.Code != 200 {
		t.Fatalf("设置管理密码失败: %d %s", wLogin.Code, wLogin.Body.String())
	}
	// 设置成功会下发新会话；后续写操作要带上，否则按未登录 401
	cookies := wLogin.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("设置管理密码后应下发会话 Cookie")
	}
	w2 := doExtrasReq(h, "PUT", "/api/settings", map[string]interface{}{"readonly_password": "readonly1"}, cookies...)
	if w2.Code != 200 {
		t.Fatalf("已有管理密码时设置只读密码应 200，实际 %d %s", w2.Code, w2.Body.String())
	}
	if getSetting("readonly_password_hash") == "" {
		t.Error("应写入只读密码哈希")
	}

	// 关闭管理密码时，只读密码一并清掉，避免留下一个还能登录的旧入口
	if w := doExtrasReq(h, "PUT", "/api/auth/password", map[string]interface{}{"old": "adminpass", "disable": true}, cookies...); w.Code != 200 {
		t.Fatalf("关闭管理密码失败: %d %s", w.Code, w.Body.String())
	}
	if getSetting("readonly_password_hash") != "" {
		t.Error("关闭管理密码后应清除只读密码")
	}
}

// 全局密码已设、店铺自身无密码时，shop-login 不得成为绕过全局密码的后门。
func TestShopLoginCannotBypassGlobalPassword(t *testing.T) {
	h := newExtrasEnv(t)
	gh, _ := hashPassword("globalpw", "")
	setSetting("auth_hash", gh)
	resetLoginLimiter()

	// 默认店铺无密码；提交空密码应被拒绝
	w := doExtrasReq(h, "POST", "/api/auth/shop-login", map[string]interface{}{
		"shop_id": 1, "password": "",
	})
	if w.Code != 401 {
		t.Fatalf("无密码店铺在全局密码下应拒绝空密码，实际 %d %s", w.Code, w.Body.String())
	}
	// 提交正确全局密码应放行
	resetLoginLimiter()
	w2 := doExtrasReq(h, "POST", "/api/auth/shop-login", map[string]interface{}{
		"shop_id": 1, "password": "globalpw",
	})
	if w2.Code != 200 {
		t.Fatalf("全局密码应可进入无密码店铺，实际 %d %s", w2.Code, w2.Body.String())
	}
}
