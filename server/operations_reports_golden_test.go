package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 经营报表的黄金快照。
//
// 目的：把「批次利润 / 现金流 / 批次剩余成本 / 定价」四个报表的完整输出钉死。
// 这几处的核算口径（剩余成本、库存资金占用、按批次冲减的先后顺序）是用户
// 最敏感的字段，任何重构都必须证明「一个数字都没变」。
//
// 需要更新快照时：
//
//	UPDATE_GOLDEN=1 go test -run TestOperationsReportsGolden
//
// 更新后必须人工核对 diff，确认每个变化都是预期内的口径调整。

// goldenFixture 造一份覆盖全部分支的固定数据：
// 联单采购+卖单（走分摊）、无联单采购+卖单（走 parent）、寄卖（不进自营）、
// 弃单、已结算批次、无成本卖单、多件批量分摊。
func goldenFixture(t *testing.T) {
	t.Helper()
	ts := "2026-05-10 09:00:00"

	// 1) 联单批次：买 3 件共 900 + 运费 30，卖出 2 件（联动分摊）
	buyInGroup, err := insertItem(&Item{
		Product: "联单批次货", BuyPrice: 900, BuyShipping: 30,
		Quantity: 3, BuyTime: ts, BuyCounterparty: "甲供应商",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("insert buyInGroup: %v", err)
	}
	saleInGroup, err := insertItem(&Item{
		Product: "联单批次货", ParentID: buyInGroup,
		SellPrice: 480, SellNet: 470, SellFee: 10, SellShipping: 12,
		Quantity: 2, SellTime: "2026-05-12 14:00:00", SellCounterparty: "买家A",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("insert saleInGroup: %v", err)
	}
	res, err := db.Exec("INSERT INTO link_groups(title, created_at, updated_at) VALUES(?,?,?)",
		"黄金联单", ts, ts)
	if err != nil {
		t.Fatalf("insert group: %v", err)
	}
	gid, _ := res.LastInsertId()
	if err := setGroupItems(gid, []int64{buyInGroup, saleInGroup}, defaultShopID); err != nil {
		t.Fatalf("setGroupItems: %v", err)
	}

	// 2) 独立采购 + 挂 parent 的卖单，且卖单自带单件成本（不吃分摊）
	buySolo, err := insertItem(&Item{
		Product: "独立采购货", BuyPrice: 260, BuyShipping: 15,
		Quantity: 2, BuyTime: "2026-05-05 10:00:00", BuyCounterparty: "乙供应商",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("insert buySolo: %v", err)
	}
	if _, err := insertItem(&Item{
		Product: "独立采购货", ParentID: buySolo, UnitCost: 120,
		SellPrice: 300, SellNet: 292, SellFee: 8,
		Quantity: 1, SellTime: "2026-05-14 11:00:00",
	}, defaultShopID, ts); err != nil {
		t.Fatalf("insert saleSolo: %v", err)
	}

	// 3) 无成本卖单（成本按 0 计，不能凭空吃别人的批次）
	if _, err := insertItem(&Item{
		Product: "无成本货", CostFree: true,
		SellPrice: 200, SellNet: 196, SellFee: 4,
		Quantity: 1, SellTime: "2026-05-15 16:00:00",
	}, defaultShopID, ts); err != nil {
		t.Fatalf("insert costFree: %v", err)
	}

	// 4) 寄卖（外部货物）：不进自营口径
	if _, err := insertItem(&Item{
		Product: "寄卖货", Source: "寄卖",
		SellPrice: 500, SellNet: 490, SellFee: 10,
		Quantity: 1, SellTime: "2026-05-16 09:30:00",
	}, defaultShopID, ts); err != nil {
		t.Fatalf("insert consign: %v", err)
	}

	// 5) 弃单：不进任何金额
	discardedID, err := insertItem(&Item{
		Product: "弃单货", BuyPrice: 700, Quantity: 1, BuyTime: "2026-05-01 08:00:00",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("insert discarded: %v", err)
	}
	if _, err := db.Exec(`UPDATE items SET discarded_at=? WHERE id=?`, ts, discardedID); err != nil {
		t.Fatalf("mark discarded: %v", err)
	}

	// 6) 已结算批次：仍有 gross，但剩余成本必须按 0 处理。
	// 注意 insertItem 不写 settled_at（它是结算动作的产物，不是录入字段），
	// 所以这里插入后显式 SET，否则这条压根测不到「已结算」分支。
	settledID, err := insertItem(&Item{
		Product: "已结算货", BuyPrice: 400, BuyShipping: 20,
		Quantity: 1, BuyTime: "2026-04-20 10:00:00",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("insert settled: %v", err)
	}
	if _, err := db.Exec(`UPDATE items SET settled_at=? WHERE id=?`, "2026-05-01 00:00:00", settledID); err != nil {
		t.Fatalf("mark settled: %v", err)
	}
}

// volatileKeys 是快照里必须归一化的字段：它们随「运行时刻」变化，
// 而不是随业务口径变化，原样入库会让快照第二天就失效。
//
//	generated_at —— 报表生成时间戳
//
// 天数类字段（age_days / stock_age_days / avg_holding_days …）不在这里逐个列举，
// 而是由 isVolatileKey 按 <something>_days 规则统一命中——之前手动列一条漏一条，
// 本地过了、CI 换台机器跑就红，白瞎一次版本号。
//
// age_band 故意不归一化：它是分档（30/60/90/以上），只要 fixture 时间固定就不随日期跳档，
// 万一真跳说明了分档边界有问题，那时失败正是我们想要的。
//
// reason 文案里带天数（"在库已 219 天"），数字每天加一，整段做正则替换，
// 否则快照仍然第二天就红。替换只抹掉那个数字，文案其余部分照旧受保护。
var volatileKeys = map[string]bool{
	"generated_at": true,
}

// isVolatileKey 判断某个字段是否随「运行时刻」而非业务口径变化。
func isVolatileKey(k string) bool {
	if volatileKeys[k] {
		return true
	}
	// 任何以 _days 结尾的字段都是「相对今天算出来的天数」，必然每天变。
	return strings.HasSuffix(k, "_days")
}

// ageTextPattern 匹配文案中随日期变化的天数片段，例如「在库已 219 天」。
var ageTextPattern = regexp.MustCompile(`(在库已 )\d+( 天)`)

// normalizeSnapshot 递归把易变字段替换成固定占位符，其余一律原样保留。
func normalizeSnapshot(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(t))
		for k, val := range t {
			if isVolatileKey(k) {
				out[k] = "<volatile>"
				continue
			}
			out[k] = normalizeSnapshot(val)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(t))
		for i, val := range t {
			out[i] = normalizeSnapshot(val)
		}
		return out
	case string:
		return ageTextPattern.ReplaceAllString(t, "${1}<n>${2}")
	}
	return v
}

// freezeReportClock 把报表时钟钉在固定时刻（对应快照生成时的月份）。
//
// 单据字段能靠 normalizeSnapshot 抹平，但「分桶结构」没法归一化：
// 现金流按最近 N 个月建桶，桶标签随真实日期整体平移——2026-12 生成的快照
// 是 2026-01~2026-12，跨年后实际输出变成 2026-02~2027-01，快照就在每月
// 1 号无端变红。库龄分档（0-30/31-60/…）同理，fixture 里 2026-04/05 的
// 采购单迟早会从「90 天以上」滑出去。钉死时钟后，快照只反映核算口径。
func freezeReportClock(t *testing.T) {
	t.Helper()
	fixed := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	prev := reportNow
	reportNow = func() time.Time { return fixed }
	t.Cleanup(func() { reportNow = prev })
}

// snapshotReports 依次请求四个报表并返回 name -> 归一化后的 JSON 文本。
func snapshotReports(t *testing.T, h http.Handler) map[string]string {
	t.Helper()
	paths := map[string]string{
		"lots":            "/api/operations/lots",
		"cashflow":        "/api/operations/cashflow",
		"pricing":         "/api/operations/pricing",
		"supplier-profit": "/api/operations/supplier-profit?months=12",
	}
	out := make(map[string]string, len(paths))
	for name, p := range paths {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s 状态码=%d body=%s", name, w.Code, w.Body.String())
		}
		// 重新缩进，让快照 diff 可读；不改变任何业务字段值。
		var buf interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &buf); err != nil {
			t.Fatalf("%s 不是合法 JSON: %v", name, err)
		}
		pretty, err := json.MarshalIndent(normalizeSnapshot(buf), "", "  ")
		if err != nil {
			t.Fatalf("%s 重新编码失败: %v", name, err)
		}
		out[name] = string(pretty)
	}
	return out
}

// TestGoldenSnapshotHasNoDateDependentFields 是本文件自己的守卫。
//
// 背景：黄金快照两次都因为「天数类字段没归一化」而在 CI 上失败——
// 第一次漏了 stock_age_days，第二次漏了 avg_holding_days。
// 手动列字段名的做法注定还会漏，所以这里改成对规则本身做断言：
// 任何 _days 结尾的字段都必须被 isVolatileKey 命中。
//
// 再加一层：把归一化后的快照反过来扫一遍，确认没有残留的裸数字天数。
func TestGoldenSnapshotHasNoDateDependentFields(t *testing.T) {
	// 1) 规则本身：所有 _days 结尾的字段都必须算易变
	cases := []string{
		"age_days", "stock_age_days", "avg_holding_days", "max_holding_days",
		"_days", "holding_days", "restock_days",
	}
	for _, k := range cases {
		if !isVolatileKey(k) {
			t.Errorf("字段 %q 以 _days 结尾却不被当作易变字段，会随日期变化导致快照失效", k)
		}
	}
	// 2) 不能误伤：这些字段虽然带 day/age 但不是「相对今天的天数」
	for _, k := range []string{
		"age_band", "average_price", "generated_at2", "days_count",
	} {
		if isVolatileKey(k) {
			t.Errorf("字段 %q 被误判为易变字段，会掩盖真正的口径变化", k)
		}
	}
	// generated_at 仍需单独列出（不以 _days 结尾）
	if !isVolatileKey("generated_at") {
		t.Error("generated_at 必须算易变字段")
	}
}

// TestNormalizeSnapshotCoversReportFields 用真实的报表输出验证归一化覆盖完整。
//
// 与 TestGoldenSnapshotHasNoDateDependentFields 的分工：
// 前者测规则，这个测「实际数据里确实没有漏网的易变字段」。
// 做法是把归一化后的 JSON 重新扫一遍，任何 _days 键都应该是占位符。
func TestNormalizeSnapshotCoversReportFields(t *testing.T) {
	h := newExtrasEnv(t)
	goldenFixture(t)
	freezeReportClock(t)
	got := snapshotReports(t, h)

	for name, body := range got {
		var v interface{}
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatalf("%s 快照不是合法 JSON: %v", name, err)
		}
		var walk func(node interface{}, path string)
		walk = func(node interface{}, path string) {
			switch n := node.(type) {
			case map[string]interface{}:
				for k, val := range n {
					if strings.HasSuffix(k, "_days") {
						if s, ok := val.(string); !ok || s != "<volatile>" {
							t.Errorf("%s 里 %s.%s 未被归一化（值=%v），换个日期跑就会失败",
								name, path, k, val)
						}
					}
					walk(val, path+"."+k)
				}
			case []interface{}:
				for i, val := range n {
					walk(val, path+"["+string(rune('0'+i%10))+"]")
				}
			}
		}
		walk(v, name)
	}
}

// TestOperationsReportsGolden 锁定四个经营报表的完整输出。
func TestOperationsReportsGolden(t *testing.T) {
	h := newExtrasEnv(t)
	goldenFixture(t)
	freezeReportClock(t)
	got := snapshotReports(t, h)

	goldenDir := filepath.Join("testdata", "golden")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(goldenDir, 0o755); err != nil {
			t.Fatalf("建目录: %v", err)
		}
	}
	for name, body := range got {
		path := filepath.Join(goldenDir, "operations_"+name+".json")
		if os.Getenv("UPDATE_GOLDEN") == "1" {
			if err := os.WriteFile(path, []byte(body+"\n"), 0o644); err != nil {
				t.Fatalf("写快照 %s: %v", path, err)
			}
			t.Logf("已更新快照 %s", path)
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读快照 %s 失败（首次请用 UPDATE_GOLDEN=1 生成）: %v", path, err)
		}
		if string(want) != body+"\n" {
			t.Errorf("报表 %s 输出与黄金快照不一致\n--- 期望 ---\n%s\n--- 实际 ---\n%s", name, want, body)
		}
	}
}

// TestGroupAllocFromItemsMatchesLoadGroupAlloc 锁定「复用已读明细」与
// 「重新查库」得到的分摊结果完全一致。这是 #14 的前置条件：
// 只有两者逐 id 相等，才允许把 loadGroupAlloc 换成 groupAllocFromItems。
func TestGroupAllocFromItemsMatchesLoadGroupAlloc(t *testing.T) {
	newExtrasEnv(t)
	goldenFixture(t)

	items, err := loadShopItems(defaultShopID)
	if err != nil {
		t.Fatalf("loadShopItems: %v", err)
	}
	fromDB, err := loadGroupAllocChecked(defaultShopID)
	if err != nil {
		t.Fatalf("loadGroupAllocChecked: %v", err)
	}
	fromItems, err := groupAllocFromItems(defaultShopID, items)
	if err != nil {
		t.Fatalf("groupAllocFromItems: %v", err)
	}
	if len(fromDB) != len(fromItems) {
		t.Fatalf("分摊条目数不一致: db=%d items=%d", len(fromDB), len(fromItems))
	}
	for id, want := range fromDB {
		got, ok := fromItems[id]
		if !ok {
			t.Errorf("明细 id=%d 在 groupAllocFromItems 结果中缺失", id)
			continue
		}
		if got != want {
			t.Errorf("明细 id=%d 分摊不一致: db=%v items=%v", id, want, got)
		}
	}
	for id := range fromItems {
		if _, ok := fromDB[id]; !ok {
			t.Errorf("groupAllocFromItems 多出明细 id=%d", id)
		}
	}
}

// TestCollectHoldingInputsMatchesBuildHoldingLots 锁定拆分后两条路径等价：
// collectHoldingInputs + applyHoldingDeductions 必须等于原 buildHoldingLots。
func TestCollectHoldingInputsMatchesBuildHoldingLots(t *testing.T) {
	newExtrasEnv(t)
	goldenFixture(t)

	items, err := loadShopItems(defaultShopID)
	if err != nil {
		t.Fatalf("loadShopItems: %v", err)
	}
	alloc, err := groupAllocFromItems(defaultShopID, items)
	if err != nil {
		t.Fatalf("groupAllocFromItems: %v", err)
	}

	wantLots, wantDed := buildHoldingLots(items, alloc)

	rawLots, gotDed := collectHoldingInputs(items, alloc)
	gotLots := applyHoldingDeductions(rawLots, gotDed)

	if len(wantLots) != len(gotLots) {
		t.Fatalf("批次数量不一致: want=%d got=%d", len(wantLots), len(gotLots))
	}
	for i := range wantLots {
		if wantLots[i] != gotLots[i] {
			t.Errorf("批次[%d] 不一致:\n want=%+v\n  got=%+v", i, wantLots[i], gotLots[i])
		}
	}
	if len(wantDed) != len(gotDed) {
		t.Fatalf("扣减数量不一致: want=%d got=%d", len(wantDed), len(gotDed))
	}
	for i := range wantDed {
		if wantDed[i] != gotDed[i] {
			t.Errorf("扣减[%d] 不一致:\n want=%+v\n  got=%+v", i, wantDed[i], gotDed[i])
		}
	}
}
