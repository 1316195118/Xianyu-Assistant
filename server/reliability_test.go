package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestAccountingReadsRejectMalformedNumericData 验证账务接口遇到无法解析的数值时
// 明确返回错误，而不是静默跳过该行并展示一份少算的统计结果。
func TestAccountingReadsRejectMalformedNumericData(t *testing.T) {
	setupOperationsTest(t)
	_, err := db.Exec(`INSERT INTO items(
        shop_id, product, product_norm, sell_price, sell_net, sell_time,
        created_at, updated_at
    ) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		defaultShopID, "异常金额记录", normProduct("异常金额记录"),
		"not-a-number", 88, "2026-12-01 10:00:00", nowStr(), nowStr())
	if err != nil {
		t.Fatalf("写入异常测试数据: %v", err)
	}

	if _, err := loadShopItems(defaultShopID); err == nil {
		t.Fatal("loadShopItems 应返回异常数值读取错误")
	}

	for name, handler := range map[string]http.HandlerFunc{
		"首页统计":  handleStats,
		"月度趋势":  handleTrend,
		"商品利润":  handleProductProfit,
		"待办角标":  handleTodoCount,
		"经营体检":  handleOperationsHealth,
		"多店驾驶舱": handleOperationsMultiShop,
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			handler(rr, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
			if rr.Code != http.StatusInternalServerError {
				t.Fatalf("status=%d body=%s, want 500", rr.Code, rr.Body.String())
			}
		})
	}
}
