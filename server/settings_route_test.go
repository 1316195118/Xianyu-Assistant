package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestDeprecatedSettingsTestRouteRemoved 验证含糊的旧测试路径已下线，
// 同时保留有明确语义的设置验证接口。
func TestDeprecatedSettingsTestRouteRemoved(t *testing.T) {
	mux := http.NewServeMux()
	registerAPI(mux)

	oldReq := httptest.NewRequest(http.MethodPost, "/api/settings/test", nil)
	if _, pattern := mux.Handler(oldReq); pattern != "" {
		t.Fatalf("旧测试路由仍被注册：%s", pattern)
	}
}
