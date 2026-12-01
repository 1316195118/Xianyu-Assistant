package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// 对外地址的优先级与校验：
// 设置页里填的 > SITE_ORIGIN 环境变量 > 按请求推断。
// 反代部署下用户只需要在界面上填一次域名，不必去改 systemd。
func TestSiteOriginConfigurable(t *testing.T) {
	h := newExtrasEnv(t)
	resetSiteOriginCacheForTest()
	t.Cleanup(resetSiteOriginCacheForTest)
	t.Setenv("SITE_ORIGIN", "")

	req := httptest.NewRequest("GET", "http://10.10.10.251:18083/groups", nil)

	// 什么都没配：沿用请求推断（内网直连就是这个地址）
	if got := requestOrigin(req); got != "http://10.10.10.251:18083" {
		t.Fatalf("未配置时应按请求推断，实际 %q", got)
	}

	// 保存后立即生效；末尾斜杠要归一化掉，否则会拼出 //s/
	saved := doExtrasReq(h, "PUT", "/api/settings", map[string]interface{}{
		"site_origin": "https://xy.example.com/",
	})
	if saved.Code != 200 {
		t.Fatalf("保存对外地址应 200，实际 %d：%s", saved.Code, saved.Body.String())
	}
	if got := requestOrigin(req); got != "https://xy.example.com" {
		t.Fatalf("设置页配置应生效，实际 %q", got)
	}

	// 环境变量存在时，界面配置依然优先
	t.Setenv("SITE_ORIGIN", "https://env.example.com")
	if got := requestOrigin(req); got != "https://xy.example.com" {
		t.Fatalf("界面配置应优先于环境变量，实际 %q", got)
	}

	// 清空配置 → 回退环境变量
	cleared := doExtrasReq(h, "PUT", "/api/settings", map[string]interface{}{"site_origin": ""})
	if cleared.Code != 200 {
		t.Fatalf("清空对外地址应 200，实际 %d", cleared.Code)
	}
	if got := requestOrigin(req); got != "https://env.example.com" {
		t.Fatalf("清空后应回退环境变量，实际 %q", got)
	}

	t.Setenv("SITE_ORIGIN", "")
	if got := requestOrigin(req); got != "http://10.10.10.251:18083" {
		t.Fatalf("都清空后应回退请求推断，实际 %q", got)
	}

	// 读取接口要能说明当前来源，前端才知道该显示「已配置」还是「自动」
	meta := decodeMap(t, doExtrasReq(h, "GET", "/api/settings", nil))
	if meta["site_origin_source"] != "auto" {
		t.Fatalf("未配置时来源应为 auto，实际 %v", meta["site_origin_source"])
	}
}

// 只接受「协议 + 域名[:端口]」：带路径会拼出错误的分享链接，带账号密码等于把凭据写进链接。
func TestSiteOriginRejectsInvalid(t *testing.T) {
	h := newExtrasEnv(t)
	resetSiteOriginCacheForTest()
	t.Cleanup(resetSiteOriginCacheForTest)

	for _, bad := range []string{
		"xy.example.com",                 // 缺协议
		"ftp://xy.example.com",           // 非 http(s)
		"https://xy.example.com/a/b",     // 带路径
		"https://xy.example.com?x=1",     // 带查询串
		"https://xy.example.com#top",     // 带锚点
		"https://user:pw@xy.example.com", // 带账号密码
		"https://xy example.com",         // 含空格（非法 host）
		"https://",                       // 没有 host
	} {
		w := doExtrasReq(h, "PUT", "/api/settings", map[string]interface{}{"site_origin": bad})
		if w.Code != 400 {
			t.Fatalf("非法地址 %q 应 400，实际 %d：%s", bad, w.Code, w.Body.String())
		}
	}

	// 正常值：域名、IP:端口、IPv6 都要放行
	for _, good := range []string{
		"https://xy.example.com",
		"http://10.10.10.251:18083",
		"http://[::1]:8080",
	} {
		w := doExtrasReq(h, "PUT", "/api/settings", map[string]interface{}{"site_origin": good})
		if w.Code != 200 {
			t.Fatalf("合法地址 %q 应 200，实际 %d：%s", good, w.Code, w.Body.String())
		}
	}
}

// 分享链接必须用配置后的对外地址，而不是内网回源地址。
func TestShareURLUsesConfiguredOrigin(t *testing.T) {
	h := newExtrasEnv(t)
	resetSiteOriginCacheForTest()
	t.Cleanup(resetSiteOriginCacheForTest)
	t.Setenv("SITE_ORIGIN", "")

	if w := doExtrasReq(h, "PUT", "/api/settings", map[string]interface{}{
		"site_origin": "https://xy.example.com",
	}); w.Code != 200 {
		t.Fatalf("保存对外地址失败: %s", w.Body.String())
	}

	gid := createShareTestGroup(t, "12 月寄卖批次")
	created := doExtrasReq(h, "POST", "/api/share/groups", map[string]interface{}{"group_id": gid})
	token := shareTokenFromBody(t, created.Body.Bytes())
	if token == "" {
		t.Fatalf("生成结果缺少链接：%s", created.Body.String())
	}
	if !strings.Contains(created.Body.String(), `"url":"https://xy.example.com/s/`) {
		t.Fatalf("分享链接应使用配置的域名，实际 %s", created.Body.String())
	}
}
