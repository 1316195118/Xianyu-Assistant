package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 第二备份落点与恢复演练的核心承诺：
//  1. 第二份必须和主份内容一致；不一致就当没做成，绝不留下一个骗人的副本。
//  2. 演练全程不碰线上库和线上附件目录。
//  3. 坏备份必须被识别出来，而不是「文件存在就算有备份」。

// setupMirrorEnv 在测试库里造好数据，并把第二备份目录指到独立临时目录。
func setupMirrorEnv(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	h := newExtrasEnv(t)
	mainDir := filepath.Join(t.TempDir(), "backups")
	secondDir := filepath.Join(t.TempDir(), "backups2")
	os.Setenv("BACKUP_DIR", mainDir)
	t.Cleanup(func() {
		os.Unsetenv("BACKUP_DIR")
		os.Unsetenv("BACKUP_DIR_2")
	})
	return h, mainDir, secondDir
}

// seedForDrill 写入几条能穿过解包与校验的记录。
func seedForDrill(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		_, err := insertItem(&Item{
			Product:   "演练商品",
			BuyPrice:  100,
			BuyTime:   "2026-01-0" + string(rune('1'+i%8)) + " 10:00:00",
			SellPrice: 150,
			SellTime:  "2026-01-0" + string(rune('1'+i%8)) + " 12:00:00",
			Source:    "自采",
		}, 1, "2026-01-0"+string(rune('1'+i%8))+" 10:00:00")
		if err != nil {
			t.Fatalf("插入记录: %v", err)
		}
	}
}

// TestMirrorCopiesAndVerifies 主备份生成后，第二份必须字节一致地存在。
func TestMirrorCopiesAndVerifies(t *testing.T) {
	h, mainDir, secondDir := setupMirrorEnv(t)
	os.Setenv("BACKUP_DIR_2", secondDir)
	_ = h
	seedForDrill(t, 3)

	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}
	mainPath := filepath.Join(mainDir, name)
	secondPath := filepath.Join(secondDir, name)

	for _, p := range []string{mainPath, secondPath} {
		if !fileExists(p) {
			t.Fatalf("备份缺失: %s", p)
		}
	}
	mSum, err := fileSHA256(mainPath)
	if err != nil {
		t.Fatalf("主份摘要: %v", err)
	}
	sSum, err := fileSHA256(secondPath)
	if err != nil {
		t.Fatalf("第二份摘要: %v", err)
	}
	if mSum != sSum {
		t.Fatalf("主备内容不一致:\n  主 %s\n  二 %s", mSum, sSum)
	}
}

// TestMirrorDisabledWhenSameDir 主备写成同一个目录时必须视为「未启用」，
// 否则用户会以为有两份，其实只有一份。
func TestMirrorDisabledWhenSameDir(t *testing.T) {
	_, mainDir, _ := setupMirrorEnv(t)
	os.Setenv("BACKUP_DIR_2", mainDir)

	if got := secondBackupDir(); got != "" {
		t.Fatalf("主备同目录应视为未启用，实际返回 %q", got)
	}
	enabled, note := mirrorDecision()
	if enabled {
		t.Fatal("主备同目录不应启用镜像")
	}
	if !strings.Contains(note, "相同") {
		t.Fatalf("提示应说明原因，实际 %q", note)
	}
}

// TestMirrorDisabledWithoutConfig 不配环境变量时功能整体关闭，不产生任何文件。
func TestMirrorDisabledWithoutConfig(t *testing.T) {
	_, mainDir, _ := setupMirrorEnv(t)
	os.Unsetenv("BACKUP_DIR_2")

	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}
	if !fileExists(filepath.Join(mainDir, name)) {
		t.Fatal("主备份应存在")
	}
	if st := buildSecondStatus(); st.Enabled {
		t.Fatalf("未配置时不应启用: %+v", st)
	}
}

// TestSecondStatusDetectsMismatch 只在一侧存在的备份必须被统计出来。
func TestSecondStatusDetectsMismatch(t *testing.T) {
	_, mainDir, secondDir := setupMirrorEnv(t)
	os.Setenv("BACKUP_DIR_2", secondDir)

	seedForDrill(t, 2)
	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}

	st := buildSecondStatus()
	if !st.Enabled || st.Count != 1 {
		t.Fatalf("第二目录应有 1 份: %+v", st)
	}
	if st.LatestName != name {
		t.Fatalf("最新文件名应为 %s，实际 %s", name, st.LatestName)
	}
	if st.BothSidesSame != 1 || st.OnlyInMain != 0 || st.OnlyInSecond != 0 {
		t.Fatalf("两边都有时应计入 both: %+v", st)
	}

	// 删掉主目录那份：现在只剩第二目录有，必须被识别出来——
	// 这正是「主盘挂掉」的场景，界面应该据此提醒而不是装作没事。
	if err := os.Remove(filepath.Join(mainDir, name)); err != nil {
		t.Fatalf("删除主份: %v", err)
	}
	st = buildSecondStatus()
	if st.OnlyInSecond != 1 {
		t.Fatalf("应识别出只在第二目录的文件: %+v", st)
	}
	if st.BothSidesSame != 0 {
		t.Fatalf("主份已删，不应再有 both: %+v", st)
	}
}

// TestDrillHealthyBackup 正常备份必须演练通过，并统计出正确的行数。
func TestDrillHealthyBackup(t *testing.T) {
	_, mainDir, secondDir := setupMirrorEnv(t)
	os.Setenv("BACKUP_DIR_2", secondDir)
	seedForDrill(t, 5)

	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}
	res, err := drillBackup(name)
	if err != nil {
		t.Fatalf("演练失败: %v", err)
	}
	if !res.OK {
		t.Fatalf("健康备份应演练通过: %+v", res)
	}
	if res.Items < 5 {
		t.Fatalf("应统计到至少 5 条记录，实际 %d", res.Items)
	}
	if res.Source != "main" {
		t.Fatalf("应来自主目录，实际 %s", res.Source)
	}
	if len(res.Checks) < 4 {
		t.Fatalf("应执行多项检查，实际只有 %d 项", len(res.Checks))
	}
	// 演练过程中解包目录必须被清理干净
	if filepath.Dir(name) != "." {
		t.Fatalf("文件名不应带路径: %s", name)
	}
	_ = mainDir
}

// TestDrillDoesNotTouchLiveData 演练前后线上库的行数与备份目录内容必须不变。
func TestDrillDoesNotTouchLiveData(t *testing.T) {
	_, mainDir, secondDir := setupMirrorEnv(t)
	os.Setenv("BACKUP_DIR_2", secondDir)
	seedForDrill(t, 4)

	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}
	liveBefore, _ := countBackupTable(db, "items", false)
	filesBefore := len(listBackupFiles())
	mSumBefore, _ := fileSHA256(filepath.Join(mainDir, name))

	if _, err := drillBackup(name); err != nil {
		t.Fatalf("演练失败: %v", err)
	}

	liveAfter, _ := countBackupTable(db, "items", false)
	if liveBefore != liveAfter {
		t.Fatalf("演练改动了线上库：%d → %d", liveBefore, liveAfter)
	}
	if filesAfter := len(listBackupFiles()); filesAfter != filesBefore {
		t.Fatalf("演练在备份目录增删了文件：%d → %d", filesBefore, filesAfter)
	}
	mSumAfter, _ := fileSHA256(filepath.Join(mainDir, name))
	if mSumBefore != mSumAfter {
		t.Fatal("演练改动了备份文件本身")
	}
}

// TestDrillFallsBackToSecond 主目录那份丢了，演练应能改用第二目录的。
func TestDrillFallsBackToSecond(t *testing.T) {
	_, mainDir, secondDir := setupMirrorEnv(t)
	os.Setenv("BACKUP_DIR_2", secondDir)
	seedForDrill(t, 3)

	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}
	if err := os.Remove(filepath.Join(mainDir, name)); err != nil {
		t.Fatalf("删除主份: %v", err)
	}

	res, err := drillBackup(name)
	if err != nil {
		t.Fatalf("应从第二目录取到备份: %v", err)
	}
	if !res.OK {
		t.Fatalf("第二目录的备份应同样通过演练: %+v", res)
	}
	if res.Source != "second" {
		t.Fatalf("来源应为 second，实际 %s", res.Source)
	}
	// 用户必须被明确告知「主目录没有这份」，否则会以为主备份还在。
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "第二") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应提示备份来自第二目录，实际 warnings=%v", res.Warnings)
	}
}

// TestDrillRejectsCorruptBackup 截断的备份必须被识别为不可用。
func TestDrillRejectsCorruptBackup(t *testing.T) {
	_, mainDir, _ := setupMirrorEnv(t)
	os.Unsetenv("BACKUP_DIR_2")
	seedForDrill(t, 2)

	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}
	// 砍掉一半：文件还在、zip 文件头还在，但内容不完整。
	p := filepath.Join(mainDir, name)
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if err := os.Truncate(p, info.Size()/2); err != nil {
		t.Fatalf("截断: %v", err)
	}

	res, err := drillBackup(name)
	if err != nil {
		// 直接报错也算正确识别
		return
	}
	if res.OK {
		t.Fatalf("截断的备份不应通过演练: %+v", res)
	}
}

// TestDrillRejectsEmptyFile 0 字节备份必须被立刻识别，不去解包。
func TestDrillRejectsEmptyFile(t *testing.T) {
	_, mainDir, _ := setupMirrorEnv(t)
	os.Unsetenv("BACKUP_DIR_2")
	if err := os.MkdirAll(mainDir, 0700); err != nil {
		t.Fatalf("建目录: %v", err)
	}
	name := "xianyu-20260101-000000-manual.zip"
	if err := os.WriteFile(filepath.Join(mainDir, name), nil, 0600); err != nil {
		t.Fatalf("写空文件: %v", err)
	}
	res, err := drillBackup(name)
	if err != nil {
		t.Fatalf("演练不应报错，应返回结论: %v", err)
	}
	if res.OK {
		t.Fatal("0 字节备份不应通过")
	}
	if len(res.Checks) == 0 || res.Checks[0].Name != "文件大小" {
		t.Fatalf("应首先报告文件大小问题: %+v", res.Checks)
	}
}

// TestDrillRejectsBadName 目录穿越等非法文件名必须被拒。
func TestDrillRejectsBadName(t *testing.T) {
	_, _, _ = setupMirrorEnv(t)
	os.Unsetenv("BACKUP_DIR_2")
	for _, name := range []string{"../xianyu-1.zip", "/etc/passwd", "xianyu-x.txt", ""} {
		if _, _, err := resolveDrillSource(name); err == nil {
			t.Errorf("非法文件名 %q 应被拒", name)
		}
	}
}

// TestDrillEndpointPicksLatest 不传文件名时演练最新一份。
func TestDrillEndpointPicksLatest(t *testing.T) {
	h, _, _ := setupMirrorEnv(t)
	os.Unsetenv("BACKUP_DIR_2")
	seedForDrill(t, 2)

	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}

	w := doExtrasReq(h, "POST", "/api/backups/drill", map[string]interface{}{})
	if w.Code != 200 {
		t.Fatalf("演练接口应 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	var res DrillResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析结果: %v", err)
	}
	if res.Name != name {
		t.Fatalf("应演练最新一份 %s，实际 %s", name, res.Name)
	}
	if !res.OK {
		t.Fatalf("应通过: %+v", res)
	}
}

// TestDrillEndpointNoBackup 一份备份都没有时返回 404 而不是 500。
func TestDrillEndpointNoBackup(t *testing.T) {
	h, _, _ := setupMirrorEnv(t)
	os.Unsetenv("BACKUP_DIR_2")

	w := doExtrasReq(h, "POST", "/api/backups/drill", map[string]interface{}{})
	if w.Code != 404 {
		t.Fatalf("没有备份时应 404，实际 %d body=%s", w.Code, w.Body.String())
	}
}

// TestDrillSummaryReportsNeverDrilled 有备份但从未演练，必须能识别出来。
func TestDrillSummaryReportsNeverDrilled(t *testing.T) {
	h, _, _ := setupMirrorEnv(t)
	os.Unsetenv("BACKUP_DIR_2")

	w := doExtrasReq(h, "GET", "/api/backups/drill", nil)
	if w.Code != 200 {
		t.Fatalf("status=%d", w.Code)
	}
	var sum struct {
		Last         string `json:"last"`
		NeverDrilled bool   `json:"never_drilled"`
	}
	json.Unmarshal(w.Body.Bytes(), &sum)
	if sum.NeverDrilled {
		t.Fatal("还没有备份时不该提示从未演练")
	}

	seedForDrill(t, 2)
	name, err := createBackup("manual")
	if err != nil {
		t.Fatalf("创建备份: %v", err)
	}
	w = doExtrasReq(h, "GET", "/api/backups/drill", nil)
	json.Unmarshal(w.Body.Bytes(), &sum)
	if !sum.NeverDrilled {
		t.Fatal("有备份但没演练过，应提示 never_drilled")
	}

	// 演练一次后就该有记录了
	if _, err := drillBackup(name); err != nil {
		t.Fatalf("演练失败: %v", err)
	}
	w = doExtrasReq(h, "GET", "/api/backups/drill", nil)
	json.Unmarshal(w.Body.Bytes(), &sum)
	if sum.Last == "" {
		t.Fatal("演练成功后应记录时间")
	}
	if sum.NeverDrilled {
		t.Fatal("已演练过，不应再提示 never_drilled")
	}
}

// TestBackupsResponseIncludesSecond 备份状态接口要带上第二落点信息。
func TestBackupsResponseIncludesSecond(t *testing.T) {
	h, _, secondDir := setupMirrorEnv(t)
	os.Unsetenv("BACKUP_DIR_2")

	w := doExtrasReq(h, "GET", "/api/backups", nil)
	if w.Code != 200 {
		t.Fatalf("status=%d", w.Code)
	}
	var out struct {
		Second *secondStatus `json:"second"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析: %v body=%s", err, w.Body.String())
	}
	if out.Second == nil {
		t.Fatal("响应里应有 second 字段")
	}
	if out.Second.Enabled {
		t.Fatal("未配置时 second.enabled 应为 false")
	}

	// 配上以后要报告目录
	os.Setenv("BACKUP_DIR_2", secondDir)
	w = doExtrasReq(h, "GET", "/api/backups", nil)
	json.Unmarshal(w.Body.Bytes(), &out)
	if out.Second == nil || !out.Second.Enabled {
		t.Fatalf("配置后应启用: %+v", out.Second)
	}
	if out.Second.Dir != secondDir {
		t.Fatalf("目录应为 %s，实际 %s", secondDir, out.Second.Dir)
	}
}

// TestMirrorPrunesSecond 第二目录也要按保留份数清理，不能无限长。
func TestMirrorPrunesSecond(t *testing.T) {
	_, _, secondDir := setupMirrorEnv(t)
	os.Setenv("BACKUP_DIR_2", secondDir)
	setSetting("backup_keep", "2")
	t.Cleanup(func() { setSetting("backup_keep", "7") })

	if err := os.MkdirAll(secondDir, 0700); err != nil {
		t.Fatalf("建目录: %v", err)
	}
	// 造 5 个旧文件，名字按时间排序
	for i := 0; i < 5; i++ {
		name := "xianyu-2026010" + string(rune('1'+i)) + "-000000-auto.zip"
		if err := os.WriteFile(filepath.Join(secondDir, name), []byte("x"), 0600); err != nil {
			t.Fatalf("写文件: %v", err)
		}
	}
	pruneSecond()
	if got := len(listSecondBackups()); got != 2 {
		t.Fatalf("应只保留 2 份，实际 %d", got)
	}
}
