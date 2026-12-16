package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 附加统计（洞察）与商品利润榜的黄金快照。
//
// 这两个接口本轮从「全店算分摊 + 全店读明细」两次扫描改成一次扫描，
// 必须证明输出一个字段都没变——它们的口径（在库、周转、利润榜）用户最敏感。

// normalizeExtras 把随日期变化的字段归一化：
// turnover_days 与 stale_items[].days 都是「相对今天」算出来的，每天加一。
func normalizeExtras(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(t))
		for k, val := range t {
			if k == "days" || strings.HasSuffix(k, "_days") {
				out[k] = "<volatile>"
				continue
			}
			out[k] = normalizeExtras(val)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(t))
		for i, val := range t {
			out[i] = normalizeExtras(val)
		}
		return out
	}
	return v
}

// seedExtrasGolden 在固定账本基础上再加一条「一直没卖掉的陈货」，
// 让 stale_items / 在库 / 周转这几个分支都被覆盖到。
func seedExtrasGolden(t *testing.T) {
	t.Helper()
	seedGoldenStats(t)
	ts := "2020-01-01 00:00:00"
	if _, err := insertItem(&Item{
		Product: "锚点陈货", Quantity: 1,
		BuyPrice: 66, BuyShipping: 6,
		BuyTime: "2020-01-02 09:00:00", BuyOrderNo: "B-STALE",
	}, defaultShopID, ts); err != nil {
		t.Fatalf("插入陈货: %v", err)
	}
}

// snapshotEndpoint 调一个 GET 接口，返回归一化后的 JSON 文本。
func snapshotEndpoint(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("%s 状态码=%d body=%s", path, w.Code, w.Body.String())
	}
	var buf interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &buf); err != nil {
		t.Fatalf("%s 不是合法 JSON: %v", path, err)
	}
	pretty, err := json.MarshalIndent(normalizeExtras(buf), "", "  ")
	if err != nil {
		t.Fatalf("%s 序列化失败: %v", path, err)
	}
	return string(pretty)
}

// TestStatsExtrasGolden 锁定附加统计接口的完整输出。
func TestStatsExtrasGolden(t *testing.T) {
	h := newExtrasEnv(t)
	seedExtrasGolden(t)
	got := snapshotEndpoint(t, h, "/api/stats/extras")
	compareGolden(t, "stats_extras.json", got)
}

// TestProductProfitGolden 锁定商品利润榜的完整输出。
func TestProductProfitGolden(t *testing.T) {
	h := newExtrasEnv(t)
	seedExtrasGolden(t)
	got := snapshotEndpoint(t, h, "/api/product-profit")
	compareGolden(t, "product_profit.json", got)
}

// compareGolden 与 testdata/golden 下的快照比对；UPDATE_GOLDEN=1 时重写快照。
func compareGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("建目录: %v", err)
		}
		if err := os.WriteFile(path, []byte(got+"\n"), 0o644); err != nil {
			t.Fatalf("写快照 %s: %v", path, err)
		}
		t.Logf("已更新快照 %s", path)
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读快照 %s 失败（首次请用 UPDATE_GOLDEN=1 生成）: %v", path, err)
	}
	if string(want) != got+"\n" {
		t.Fatalf("%s 与黄金快照不一致\n--- 期望 ---\n%s\n--- 实际 ---\n%s", name, want, got)
	}
}
