package main

import (
	"archive/zip"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 备份包必须同时带数据库与附件；恢复后数据与截图都要回来。
// 这条链路以前完全没人管：只备份 .db，换机后所有订单截图都是 404。
func TestBackupZipAndRestore(t *testing.T) {
	h := newExtrasEnv(t)

	id, err := insertItem(&Item{Product: "备份测试商品", SellPrice: 120, SellTime: "2026-12-01 10:00:00"}, 1, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	attName := "1_deadbeef.jpg"
	if err := os.MkdirAll(attachmentsDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attachmentsDir(), attName), []byte("fake-image"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE items SET attachment=? WHERE id=?`, attName, id); err != nil {
		t.Fatal(err)
	}

	// 生成备份
	w := doExtrasReq(h, "POST", "/api/backups", nil)
	if w.Code != 200 {
		t.Fatalf("备份失败 %d：%s", w.Code, w.Body.String())
	}
	var created struct {
		Name string `json:"name"`
	}
	json.Unmarshal(w.Body.Bytes(), &created)
	if !strings.HasSuffix(created.Name, ".zip") {
		t.Fatalf("新备份应为 zip（含附件），实际 %s", created.Name)
	}

	// 包里应有 database 与 attachments/
	zr, err := zip.OpenReader(filepath.Join(backupDir(), created.Name))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	zr.Close()
	if !names["xianyu.db"] {
		t.Fatalf("备份包缺少数据库文件")
	}
	if !names["attachments/"+attName] {
		t.Fatalf("备份包缺少附件，实际内容：%v", names)
	}

	// 恢复前预览必须给出备份与当前库的差异，但不改变任何数据。
	w = doExtrasReq(h, "POST", "/api/backups/preview", map[string]interface{}{"name": created.Name})
	if w.Code != 200 {
		t.Fatalf("备份预览失败 %d：%s", w.Code, w.Body.String())
	}
	var preview BackupPreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.BackupItems != 1 || preview.BackupAttachments != 1 ||
		preview.CurrentItems != 1 || preview.CurrentAttachments != 1 {
		t.Fatalf("备份预览计数不正确：%+v", preview)
	}

	// 破坏现场：删记录、删附件
	if _, err := db.Exec(`DELETE FROM items`); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(attachmentsDir(), attName)); err != nil {
		t.Fatal(err)
	}

	// 恢复
	w = doExtrasReq(h, "POST", "/api/backups/restore", map[string]interface{}{"name": created.Name})
	if w.Code != 200 {
		t.Fatalf("恢复失败 %d：%s", w.Code, w.Body.String())
	}
	var cnt int
	if err := db.QueryRow(`SELECT COUNT(*) FROM items WHERE product='备份测试商品'`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("恢复后记录没回来：count=%d err=%v", cnt, err)
	}
	if _, err := os.Stat(filepath.Join(attachmentsDir(), attName)); err != nil {
		t.Fatalf("恢复后附件没回来：%v", err)
	}

	// 备份对账：最新一份应能读出条目数（zip 也能数）
	w = doExtrasReq(h, "GET", "/api/backup/verify", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"consistent"`) {
		t.Fatalf("备份对账失败：%d %s", w.Code, w.Body.String())
	}

	// 非法文件名必须拦下（目录穿越与控制字符注入）
	for _, bad := range []string{
		"../xianyu.db", "xianyu-../x.zip", "other.zip",
		"xianyu-2026\nWARN fake.zip", "xianyu-\x00.zip",
	} {
		if validBackupName(bad) {
			t.Fatalf("非法备份名被放行: %q", bad)
		}
	}
}

// 恢复必须拒绝不是本应用数据库的文件，不能把服务搞成打不开的状态。
func TestRestoreRejectsBrokenBackup(t *testing.T) {
	newExtrasEnv(t)
	bad := filepath.Join(backupDir(), "xianyu-20260101-000000-bad.zip")
	os.MkdirAll(backupDir(), 0755)
	f, err := os.Create(bad)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("xianyu.db")
	w.Write([]byte("this is not a sqlite database"))
	zw.Close()
	f.Close()

	req := httptest.NewRequest("POST", "/api/backups/restore", strings.NewReader(`{"name":"`+filepath.Base(bad)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handleBackupRestore(rr, req)
	if rr.Code != 400 {
		t.Fatalf("损坏的备份应 400，实际 %d：%s", rr.Code, rr.Body.String())
	}
	// 拒绝之后数据库必须还能用
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM items").Scan(&n); err != nil {
		t.Fatalf("拒绝恢复后数据库不可用：%v", err)
	}
}

// TestRestoreZipSizeLimit 验证恢复包不会因声明超大或累计超限而耗尽磁盘。
func TestRestoreZipSizeLimit(t *testing.T) {
	if restoreEntryFits(uint64(maxRestoreEntryBytes+1), 0) {
		t.Fatal("单个超大条目应被拒绝")
	}
	if restoreEntryFits(uint64(maxRestoreTotalBytes), 1) {
		t.Fatal("累计超大备份应被拒绝")
	}
	if !restoreEntryFits(1024, 0) {
		t.Fatal("正常大小的备份条目应放行")
	}
}
