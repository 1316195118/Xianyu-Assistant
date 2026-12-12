package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestTodoCenterEmptyItemsAreJSONArray 验证空账本的待办列表仍返回数组而不是 null。
func TestTodoCenterEmptyItemsAreJSONArray(t *testing.T) {
	setupOperationsTest(t)
	rr := httptest.NewRecorder()
	handleOperationsTodos(rr, httptest.NewRequest(http.MethodGet, "/api/operations/todos", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("待办中心 status=%d body=%s", rr.Code, rr.Body.String())
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if string(result["items"]) != "[]" {
		t.Fatalf("空待办 items=%s，应为 []", result["items"])
	}
}

// TestCashflowAndSupplierProfitReports 验证现金流、在库资金与批次利润使用同一套成本口径。
func TestCashflowAndSupplierProfitReports(t *testing.T) {
	setupOperationsTest(t)
	stamp := time.Now().Format("2006-01-02 15:04:05")
	purchaseID, err := insertItem(&Item{
		Product: "批次利润测试", Quantity: 2, BuyPrice: 100, BuyShipping: 10,
		BuyOrderNo: "BUY-REPORT-1", BuyTime: stamp,
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	_, err = insertItem(&Item{
		Product: "批次利润测试", ParentID: purchaseID, Quantity: 1, UnitCost: 55,
		SellPrice: 90, SellFee: 2, SellNet: 83, SellShipping: 5,
		SellOrderNo: "SELL-REPORT-1", SellTime: stamp,
	}, defaultShopID, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO purchase_lot_meta
        (shop_id,item_id,batch_no,supplier,note,created_at,updated_at)
        VALUES(?,?,?,?,?,?,?)`,
		defaultShopID, purchaseID, "LOT-001", "测试供应商", "", nowStr(), nowStr()); err != nil {
		t.Fatal(err)
	}

	cashRR := httptest.NewRecorder()
	handleOperationsCashflow(cashRR, httptest.NewRequest(http.MethodGet, "/api/operations/cashflow?months=12", nil))
	if cashRR.Code != http.StatusOK {
		t.Fatalf("现金流水 status=%d body=%s", cashRR.Code, cashRR.Body.String())
	}
	var cash struct {
		Summary opsCashflowSummary `json:"summary"`
	}
	if err := json.Unmarshal(cashRR.Body.Bytes(), &cash); err != nil {
		t.Fatal(err)
	}
	if cash.Summary.Outflow != 110 || cash.Summary.Inflow != 83 ||
		cash.Summary.Net != -27 || cash.Summary.Holding != 55 ||
		cash.Summary.StockLots != 1 {
		t.Fatalf("现金流水口径不正确：%+v", cash.Summary)
	}

	profitRR := httptest.NewRecorder()
	handleOperationsSupplierProfit(profitRR, httptest.NewRequest(http.MethodGet, "/api/operations/supplier-profit?months=12", nil))
	if profitRR.Code != http.StatusOK {
		t.Fatalf("批次利润 status=%d body=%s", profitRR.Code, profitRR.Body.String())
	}
	var report struct {
		Batches   []supplierBatchRow     `json:"batches"`
		Suppliers []supplierAggregateRow `json:"suppliers"`
	}
	if err := json.Unmarshal(profitRR.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Batches) != 1 || len(report.Suppliers) != 1 {
		t.Fatalf("批次归因结果不完整：%+v", report)
	}
	batch := report.Batches[0]
	if batch.Supplier != "测试供应商" || batch.BatchNo != "LOT-001" ||
		batch.Revenue != 90 || batch.GoodsCost != 55 || batch.Profit != 28 ||
		batch.RemainingCost != 55 || batch.SalesCount != 1 {
		t.Fatalf("批次利润口径不正确：%+v", batch)
	}
}

// TestAuditFilterAndCSVExport 验证审计日志可按人员、操作和日期筛选并导出当前结果。
func TestAuditFilterAndCSVExport(t *testing.T) {
	setupOperationsTest(t)
	for _, row := range []struct {
		actor, action, entityType, summary, createdAt string
	}{
		{"张三", "修改记录", "record", "=修改成交价", "2026-12-01 10:00:00"},
		{"李四", "删除记录", "record", "删除测试记录", "2026-12-02 10:00:00"},
	} {
		if _, err := db.Exec(`INSERT INTO operation_audit
            (shop_id,actor,client_id,action,entity_type,entity_id,summary,detail,created_at)
            VALUES(?,?,?,?,?,?,?,?,?)`,
			defaultShopID, row.actor, "", row.action, row.entityType, 1, row.summary, "{}", row.createdAt); err != nil {
			t.Fatal(err)
		}
	}
	query := "/api/operations/audit?actor=%E5%BC%A0%E4%B8%89&action=%E4%BF%AE%E6%94%B9&from=2026-12-01&to=2026-12-01"
	rr := httptest.NewRecorder()
	handleOperationsAudit(rr, httptest.NewRequest(http.MethodGet, query, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("审计筛选 status=%d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "修改成交价") || strings.Contains(rr.Body.String(), "删除测试记录") {
		t.Fatalf("审计筛选结果不正确：%s", rr.Body.String())
	}

	exportRR := httptest.NewRecorder()
	handleOperationsAuditExport(exportRR, httptest.NewRequest(http.MethodGet, query, nil))
	if exportRR.Code != http.StatusOK {
		t.Fatalf("审计导出 status=%d body=%s", exportRR.Code, exportRR.Body.String())
	}
	if !strings.Contains(exportRR.Body.String(), "'=修改成交价") ||
		strings.Contains(exportRR.Body.String(), "删除测试记录") {
		t.Fatalf("审计导出未遵循筛选：%s", exportRR.Body.String())
	}
}
