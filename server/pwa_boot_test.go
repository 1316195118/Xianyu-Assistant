package main

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// PWA 白屏防线：三个文件缺一不可。
//   - sw.js 必须被注入了构建号：缓存名跟着版本走，部署后才会安装新 SW、
//     预缓存「新 HTML + 新资源」，不会出现新壳配旧资源打不开的情况。
//   - boot-guard.js 必须随包分发且被 index.html 在入口脚本之前引入：
//     入口 JS 404 / 弱网卡死时，用户看到的是可重试的面板，而不是白屏。
func TestPWABootGuards(t *testing.T) {
	sw, err := fs.ReadFile(webrootFS, "webroot/sw.js")
	if err != nil {
		t.Fatalf("读取 sw.js 失败: %v", err)
	}
	if strings.Contains(string(sw), "__XY_BUILD__") {
		t.Fatalf("sw.js 的构建号占位符没有被替换，说明 sync_webroot.py 注入没执行")
	}
	// 缓存名是 `'xianyu-stat-v3-' + BUILD` 拼出来的，这里校验两段都在。
	if !regexp.MustCompile(`BUILD = '[0-9a-f]{10}'`).Match(sw) {
		t.Fatalf("sw.js 的 BUILD 应为 10 位构建号")
	}
	if !strings.Contains(string(sw), "'xianyu-stat-v3-' + BUILD") {
		t.Fatalf("sw.js 的缓存名必须带构建号")
	}

	guard, err := fs.ReadFile(webrootFS, "webroot/boot-guard.js")
	if err != nil {
		t.Fatalf("boot-guard.js 未随包分发: %v", err)
	}
	if !strings.Contains(string(guard), "__xyBootFail") {
		t.Fatalf("boot-guard.js 缺少启动失败入口")
	}

	idx, err := fs.ReadFile(webrootFS, "webroot/index.html")
	if err != nil {
		t.Fatalf("读取 index.html 失败: %v", err)
	}
	html := string(idx)
	guardAt := strings.Index(html, `src="/boot-guard.js"`)
	if guardAt < 0 {
		t.Fatalf("index.html 必须引入 /boot-guard.js")
	}
	// 必须在入口 module 之前：入口 404 时守护脚本得已经跑起来
	if entryAt := strings.Index(html, `type="module"`); entryAt >= 0 && entryAt < guardAt {
		t.Fatalf("boot-guard.js 必须在入口 module 之前加载")
	}
}
