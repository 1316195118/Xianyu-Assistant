package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// 从 {"url":"http://host/s/<token>"} 里取出令牌。用 JSON 解析而不是切字符串，
// 否则拼接出的路径一旦带上引号就会被 httptest.NewRequest 直接 panic。
func shareTokenFromBody(t *testing.T, body []byte) string {
	t.Helper()
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("解析响应失败: %v (%s)", err, string(body))
	}
	i := strings.Index(out.URL, "/s/")
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(out.URL[i+3:])
}

// 金额格式：分享页给朋友看的是「¥1,394.50」这种形态，错一位就是十倍差错。
func TestShareMoneyFormat(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0, "¥0.00"},
		{7.5, "¥7.50"},
		{2167.5, "¥2,167.50"},
		{1394.5, "¥1,394.50"},
		{1000000, "¥1,000,000.00"},
		{0.005, "¥0.01"},
		{-1234.565, "-¥1,234.57"},
	}
	for _, c := range cases {
		if got := money(c.in); got != c.want {
			t.Fatalf("money(%v) = %s，期望 %s", c.in, got, c.want)
		}
	}
}

// TestShareTokenValid 验证分享、令牌、有效相关回归场景。
func TestShareTokenValid(t *testing.T) {
	good, err := newShareToken()
	if err != nil {
		t.Fatalf("生成令牌失败: %v", err)
	}
	if !validShareToken(good) {
		t.Fatalf("生成的令牌应合法: %s", good)
	}
	for _, bad := range []string{"", "short", "has space in token xx", "../etc/passwd", strings.Repeat("a", 65)} {
		if validShareToken(bad) {
			t.Fatalf("非法令牌被放行: %q", bad)
		}
	}
}

// 分享挂在联单里：造一张联单并返回 id。
func createShareTestGroup(t *testing.T, title string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO link_groups(shop_id,title,note,created_at,updated_at) VALUES(?,?,?,?,?)`,
		1, title, "", nowStr(), nowStr())
	if err != nil {
		t.Fatalf("建联单失败: %v", err)
	}
	gid, _ := res.LastInsertId()
	return gid
}

// addItemToShareGroup 造一条卖单并挂到指定联单下。
func addItemToShareGroup(t *testing.T, gid int64, product string, sellPrice float64) {
	t.Helper()
	id, err := insertItem(&Item{
		Product: product, SellPrice: sellPrice, SellTime: "2026-12-03 10:00:00",
	}, 1, nowStr())
	if err != nil {
		t.Fatalf("造单据失败: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO group_items(group_id,item_id) VALUES(?,?)`, gid, id); err != nil {
		t.Fatalf("挂联单失败: %v", err)
	}
}

// 分享链接生命周期：生成 → 读取 → 停止，停止后公开页必须打不开。
// 链接按联单隔离：换一张联单要用自己的 id 才有链接。
func TestShareLinkLifecycle(t *testing.T) {
	h := newExtrasEnv(t)
	gid := createShareTestGroup(t, "12 月寄卖批次")

	first := doExtrasReq(h, "GET", "/api/share/groups?group_id="+strconv.FormatInt(gid, 10), nil)
	if !strings.Contains(first.Body.String(), `"active":false`) {
		t.Fatalf("初始不应有链接，实际 %s", first.Body.String())
	}

	created := doExtrasReq(h, "POST", "/api/share/groups", map[string]interface{}{"group_id": gid})
	if created.Code != 200 {
		t.Fatalf("生成链接应 200，实际 %d：%s", created.Code, created.Body.String())
	}
	token := shareTokenFromBody(t, created.Body.Bytes())
	if token == "" {
		t.Fatalf("生成结果缺少链接：%s", created.Body.String())
	}

	// 公开页能打开
	page := httptest.NewRecorder()
	handleSharePage(page, httptest.NewRequest("GET", "/s/"+token, nil))
	if page.Code != 200 {
		t.Fatalf("有效令牌应 200，实际 %d", page.Code)
	}
	if strings.Contains(page.Body.String(), "链接已失效") {
		t.Fatalf("有效令牌不应提示失效")
	}

	// 重新生成：旧令牌立即失效
	created2 := doExtrasReq(h, "POST", "/api/share/groups", map[string]interface{}{"group_id": gid})
	token2 := shareTokenFromBody(t, created2.Body.Bytes())
	if token2 == token || token2 == "" {
		t.Fatalf("重新生成应换新令牌")
	}
	old := httptest.NewRecorder()
	handleSharePage(old, httptest.NewRequest("GET", "/s/"+token, nil))
	if old.Code != http.StatusGone {
		t.Fatalf("旧令牌应 410，实际 %d", old.Code)
	}

	// 停止分享
	if w := doExtrasReq(h, "DELETE", "/api/share/groups?group_id="+strconv.FormatInt(gid, 10), nil); w.Code != 200 {
		t.Fatalf("停止分享应 200，实际 %d", w.Code)
	}
	gone := httptest.NewRecorder()
	handleSharePage(gone, httptest.NewRequest("GET", "/s/"+token2, nil))
	if gone.Code != http.StatusGone {
		t.Fatalf("停止后应 410，实际 %d", gone.Code)
	}
}

// 没有联单就没有分享：缺 id 400，别人的联单 404，不能凭空生成全店链接。
func TestShareRequiresGroup(t *testing.T) {
	h := newExtrasEnv(t)
	if w := doExtrasReq(h, "POST", "/api/share/groups", map[string]interface{}{}); w.Code != 400 {
		t.Fatalf("缺 group_id 应 400，实际 %d：%s", w.Code, w.Body.String())
	}
	if w := doExtrasReq(h, "POST", "/api/share/groups", map[string]interface{}{"group_id": 99999}); w.Code != 404 {
		t.Fatalf("不存在的联单应 404，实际 %d", w.Code)
	}
	if w := doExtrasReq(h, "GET", "/api/share/groups", nil); w.Code != 400 {
		t.Fatalf("GET 缺 group_id 应 400，实际 %d", w.Code)
	}
}

// 每张联单的分享页只列自己的单据，换了 id 生成别的链接也串不到一起。
func TestSharePerGroupIsolation(t *testing.T) {
	h := newExtrasEnv(t)
	gidA := createShareTestGroup(t, "客厅那批")
	gidB := createShareTestGroup(t, "卧室那批")
	addItemToShareGroup(t, gidA, "客厅音箱", 500)
	addItemToShareGroup(t, gidB, "卧室台灯", 300)

	created := doExtrasReq(h, "POST", "/api/share/groups", map[string]interface{}{"group_id": gidA})
	token := shareTokenFromBody(t, created.Body.Bytes())
	page := httptest.NewRecorder()
	handleSharePage(page, httptest.NewRequest("GET", "/s/"+token, nil))
	html := page.Body.String()
	if !strings.Contains(html, "客厅音箱") || !strings.Contains(html, "¥500.00") {
		t.Fatalf("分享页应含本联单单据：%s", html[:min(len(html), 400)])
	}
	if strings.Contains(html, "卧室台灯") || strings.Contains(html, "¥300.00") {
		t.Fatalf("分享页不应出现别的联单的单据")
	}
	if !strings.Contains(html, "客厅那批") {
		t.Fatalf("分享页应带联单名")
	}
}

// 过期令牌与乱猜令牌都必须 410，不能回落到任何真实数据。
func TestSharePageRejectsBadToken(t *testing.T) {
	newExtrasEnv(t)

	for _, tok := range []string{"", "abc", strings.Repeat("z", 43)} {
		w := httptest.NewRecorder()
		handleSharePage(w, httptest.NewRequest("GET", "/s/"+tok, nil))
		if w.Code != http.StatusGone {
			t.Fatalf("令牌 %q 应 410，实际 %d", tok, w.Code)
		}
		if strings.Contains(w.Body.String(), "卖出价") {
			t.Fatalf("拒绝页不应泄露任何金额字段")
		}
	}

	// 过期：直接写一条已过期的记录
	expired, _ := newShareToken()
	if _, err := db.Exec(`INSERT INTO share_links(shop_id, token, created_at, expires_at) VALUES(?,?,?,?)`,
		1, expired, "2020-01-01 00:00:00", "2020-01-02 00:00:00"); err != nil {
		t.Fatalf("插入过期链接失败: %v", err)
	}
	w := httptest.NewRecorder()
	handleSharePage(w, httptest.NewRequest("GET", "/s/"+expired, nil))
	if w.Code != http.StatusGone {
		t.Fatalf("过期令牌应 410，实际 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "已过期") {
		t.Fatalf("过期页应明确提示过期")
	}
}

// 渲染层：合计与逐行金额都要出现，成本与利润按联单口径一起给出。
func TestShareHTMLRendersMoneyFields(t *testing.T) {
	rows := []shareRow{
		{Title: "张三 · 12 月寄卖批次", Date: "2026-12-03", Sales: 773, Goods: 500, Fee: 7.73, Ship: 12, Net: 753.27, Profit: 253.27, Settled: true},
		{Title: "李四 · 12 月寄卖批次", Date: "2026-12-06", Sales: 1394.5, Goods: 900, Fee: 13.95, Ship: 18, Net: 1362.55, Profit: 462.55},
	}
	w := httptest.NewRecorder()
	writeShareHTML(w, "共 2 张联单", "还没有已成交的联单", rows, "2026-12-08 16:52:58")
	html := w.Body.String()

	for _, want := range []string{
		"¥2,167.50", // 卖出合计
		"¥1,400.00", // 货品成本合计
		"¥21.68",    // 手续费合计
		"¥30.00",    // 运费合计
		"¥2,115.82", // 到手合计
		"¥715.82",   // 利润合计
		"¥753.27",   // 第一行到手价
		"¥253.27",   // 第一行利润
		"利润率 33.0%",
		"货品成本",
		"张三 · 12 月寄卖批次",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("分享页缺少 %s", want)
		}
	}
	// 买家昵称、订单号、内部字段一律不出现——金额可以给朋友看，交易对手信息不行。
	for _, forbidden := range []string{"买家1", "买家2", "T1-20261201", "unit_cost", "owner", "备注"} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("分享页不应出现 %q", forbidden)
		}
	}
	if !strings.Contains(html, "noindex") {
		t.Fatalf("分享页必须 noindex，避免被搜索引擎收录")
	}
}

// 亏损必须用绿色且带 neg 类，不能被当成「赚了」渲染成红色。
func TestShareProfitTone(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{120, "pos"},
		{0, "flat"},
		{0.001, "flat"},
		{-0.001, "flat"},
		{-25.5, "neg"},
	}
	for _, c := range cases {
		if got := profitTone(c.in); got != c.want {
			t.Fatalf("profitTone(%v) = %s，期望 %s", c.in, got, c.want)
		}
	}
	if got := profitRateText(0, 100); got != "" {
		t.Fatalf("没有销售额时不应给利润率，实际 %q", got)
	}
	if got := profitRateText(200, 50); got != "25.0%" {
		t.Fatalf("利润率应为 25.0%%，实际 %q", got)
	}
}
