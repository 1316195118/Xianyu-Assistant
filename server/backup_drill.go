package main

// 恢复演练。
//
// 「备份文件存在」和「备份能恢复」是两件完全不同的事：文件可能被截断、
// zip 目录损坏、库结构来自另一代版本、附件丢失。等到真出事那天才发现，
// 就没有第二次机会了。
//
// 所以这里做一次完整演练：解包到临时目录 → 只读打开库 → 跑一致性校验
// → 统计关键表行数 → 对比当前账本。全程不碰线上库和线上附件目录。
//
// 这里可以放心地下重手去校验：演练是用户主动触发的、跑在临时目录里，
// 出错的代价只是「这份备份不能用」这条结论，比线上出问题便宜得多。

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// drillBusy 保证同一时间只跑一次演练（解包大备份会占不少 IO）。
var drillBusy atomic.Bool

// DrillCheck 是演练中的单项检查结果。
type DrillCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	// Fatal 表示这一项失败时整份备份不可用；否则只是提醒。
	Fatal bool `json:"fatal"`
}

// DrillResult 是一次恢复演练的完整结论。
type DrillResult struct {
	Name       string       `json:"name"`
	Source     string       `json:"source"` // main / second
	Size       int64        `json:"size"`
	Created    string       `json:"created"`
	OK         bool         `json:"ok"`
	ElapsedMS  int64        `json:"elapsed_ms"`
	Checks     []DrillCheck `json:"checks"`
	Items      int          `json:"items"`
	Groups     int          `json:"groups"`
	AfterSales int          `json:"after_sales"`
	Snapshots  int          `json:"snapshots"`
	Attach     int          `json:"attachments"`
	// Diff 是演练库与当前账本的行数差异，只做提示，不判定失败。
	DiffItems   int      `json:"diff_items"`
	DiffGroups  int      `json:"diff_groups"`
	DiffAttach  int      `json:"diff_attach"`
	Warnings    []string `json:"warnings"`
	PerformedAt string   `json:"performed_at"`
}

// resolveDrillSource 找到要演练的备份文件：先在主目录找，再找第二目录。
// 返回的 source 用于告诉用户「这份是从哪个位置拿到的」，主目录丢了时这点很关键。
func resolveDrillSource(name string) (path, source string, err error) {
	if !validBackupName(name) {
		return "", "", errors.New("无效文件名")
	}
	mainPath := filepath.Join(backupDir(), name)
	if fileExists(mainPath) {
		return mainPath, "main", nil
	}
	if dir := secondBackupDir(); dir != "" {
		secondPath := filepath.Join(dir, name)
		if fileExists(secondPath) {
			return secondPath, "second", nil
		}
	}
	return "", "", os.ErrNotExist
}

// addCheck 追加一项检查结果，同时维护整体结论。
func addCheck(res *DrillResult, name string, ok bool, fatal bool, detail string) {
	res.Checks = append(res.Checks, DrillCheck{Name: name, OK: ok, Fatal: fatal, Detail: detail})
	if !ok && fatal {
		res.OK = false
	}
}

// drillBackup 对指定备份做一次完整恢复演练。
//
// 校验分三层：
//  1. 文件层：能被 zip 正常打开、大小合理、条目可读。
//  2. 结构层：数据库能打开、核心表存在、能正常查询（不是只有文件头）。
//  3. 内容层：关键表行数与当前账本对比，偏差过大时提醒（不判定为失败）。
func drillBackup(name string) (DrillResult, error) {
	res := DrillResult{
		Name: name, OK: true, Checks: []DrillCheck{}, Warnings: []string{},
		PerformedAt: time.Now().Format("2006-01-02 15:04:05"),
	}
	start := time.Now()
	// 无论中途哪一步 return，都要把耗时和结论填好，界面才能显示「为什么失败」。
	defer func() { res.ElapsedMS = time.Since(start).Milliseconds() }()

	src, source, err := resolveDrillSource(name)
	if err != nil {
		return res, err
	}
	res.Source = source
	info, err := os.Stat(src)
	if err != nil {
		return res, err
	}
	res.Size = info.Size()
	res.Created = info.ModTime().Format("2006-01-02 15:04:05")

	if res.Size == 0 {
		addCheck(&res, "文件大小", false, true, "备份文件是空的（0 字节）")
		res.OK = false
		return res, nil
	}
	addCheck(&res, "文件大小", true, true, fmt.Sprintf("%s", fmtSizeBytes(res.Size)))

	if source == "second" {
		res.Warnings = append(res.Warnings, "这份备份不在主备份目录，是从第二备份目录取到的。")
	}

	tmpDir, err := os.MkdirTemp("", "xy-drill-*")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmpDir)

	// 关键一步：真解包。这一步能抓出「zip 头正常但内容截断」这类最坑的损坏。
	drillDB, attDir, err := extractBackup(src, tmpDir)
	if err != nil {
		addCheck(&res, "解包", false, true, "解包失败："+err.Error())
		res.OK = false
		return res, nil
	}
	addCheck(&res, "解包", true, true, "可正常解压")

	if err := validateBackupDB(drillDB); err != nil {
		addCheck(&res, "数据库结构", false, true, err.Error())
		res.OK = false
		return res, nil
	}
	addCheck(&res, "数据库结构", true, true, "核心表可查询")

	d, err := openSQLiteReadOnly(drillDB)
	if err != nil {
		addCheck(&res, "数据库打开", false, true, err.Error())
		res.OK = false
		return res, nil
	}
	defer d.Close()

	// 完整性检查：SQLite 自带的 quick_check，能发现页级损坏。
	var integrity string
	if err := d.QueryRow("PRAGMA quick_check(1)").Scan(&integrity); err != nil {
		addCheck(&res, "完整性检查", false, false, "无法执行："+err.Error())
	} else if strings.EqualFold(strings.TrimSpace(integrity), "ok") {
		addCheck(&res, "完整性检查", true, false, "SQLite 自检通过")
	} else {
		addCheck(&res, "完整性检查", false, true, "数据库可能损坏："+integrity)
		res.OK = false
	}

	// 行数统计：只读，失败也不判定整体失败（旧版备份可能没有新表）。
	count := func(table string) int {
		n, err := countBackupTable(d, table, true)
		if err != nil {
			return 0
		}
		return n
	}
	res.Items = count("items")
	res.Groups = count("link_groups")
	res.AfterSales = count("after_sales")
	res.Snapshots = count("monthly_snapshots")
	res.Attach = countRegularFiles(attDir)

	if res.Items == 0 {
		addCheck(&res, "记录数量", false, false, "备份里没有交易记录")
		res.Warnings = append(res.Warnings, "这份备份是空账本，恢复后什么都看不到。")
	} else {
		addCheck(&res, "记录数量", true, false, fmt.Sprintf("%d 条记录 / %d 个联单", res.Items, res.Groups))
	}

	// 与当前账本对比：偏差不代表备份坏，但值得提醒。
	curItems, _ := countBackupTable(db, "items", false)
	curGroups, _ := countBackupTable(db, "link_groups", true)
	res.DiffItems = res.Items - curItems
	res.DiffGroups = res.Groups - curGroups
	res.DiffAttach = res.Attach - countRegularFiles(attachmentsDir())
	if res.DiffItems < 0 {
		res.Warnings = append(res.Warnings,
			fmt.Sprintf("比当前账本少 %d 条记录（当前 %d 条），确认不是拿了旧版本演练。", -res.DiffItems, curItems))
	}

	// 附件可用性：抽查前几个文件能否读出内容，能抓出「清单在但文件是 0 字节」。
	if res.Attach > 0 {
		bad := countUnreadableAttachments(attDir, 20)
		if bad == 0 {
			addCheck(&res, "附件可读", true, false, fmt.Sprintf("抽查通过（共 %d 个）", res.Attach))
		} else {
			addCheck(&res, "附件可读", false, false, fmt.Sprintf("%d 个附件无法读取", bad))
			res.Warnings = append(res.Warnings, "部分订单截图在备份里已损坏，恢复后这些图会打不开。")
		}
	} else {
		addCheck(&res, "附件可读", true, false, "没有附件")
	}

	// 演练通过后写一条时间戳，界面可以显示「上次演练成功」。
	if res.OK {
		setSetting("backup_drill_last", res.PerformedAt)
		setSetting("backup_drill_name", name)
		setSetting("backup_drill_source", source)
	}
	return res, nil
}

// countUnreadableAttachments 抽查目录里的附件能否正常读出内容。
// limit<=0 表示全查——演练默认抽查，避免几千张图拖很久。
func countUnreadableAttachments(dir string, limit int) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	bad := 0
	checked := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if limit > 0 && checked >= limit {
			break
		}
		checked++
		info, err := e.Info()
		if err != nil || info.Size() == 0 {
			bad++
			continue
		}
		f, err := os.Open(filepath.Join(dir, e.Name())) // #nosec G304 -- 演练临时目录内。
		if err != nil {
			bad++
			continue
		}
		buf := make([]byte, 16)
		_, rerr := f.Read(buf)
		f.Close()
		if rerr != nil && rerr.Error() != "EOF" {
			bad++
		}
	}
	return bad
}

// fmtSizeBytes 把字节数格式化成人能读的大小。
func fmtSizeBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// handleBackupDrill POST /api/backups/drill {name} 执行演练；
// GET /api/backups/drill 返回上次演练的结论摘要。
//
// 两个方法共用一个路由：它们描述的是同一件事（备份能不能恢复），
// 分两个路径反而容易让前端漏掉「从未演练」这个状态。
//
// 演练是只读操作，但仍然限制为管理员并加并发锁：
// 解包大备份会占 IO，同时跑多个会让磁盘打满、影响正常使用。
func handleBackupDrill(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, map[string]interface{}{
			"last":   getSetting("backup_drill_last"),
			"name":   getSetting("backup_drill_name"),
			"source": getSetting("backup_drill_source"),
			// 备份存在但从未演练过，是「以为安全」的典型状态，前端要单独提示。
			"never_drilled": getSetting("backup_drill_last") == "" && len(listBackupFiles()) > 0,
		})
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !decodeJSONBody(w, r, &in, 4096) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		// 不指定就演练最新一份：用户的真实意图几乎总是「看看现在这份行不行」。
		files := listBackupFiles()
		if len(files) == 0 {
			if second := listSecondBackups(); len(second) > 0 {
				name = second[0].Name
			} else {
				writeError(w, http.StatusNotFound, "还没有任何备份可以演练")
				return
			}
		} else {
			name = files[0].Name
		}
	}
	if !drillBusy.CompareAndSwap(false, true) {
		writeError(w, http.StatusConflict, "正在演练另一份备份，请稍候")
		return
	}
	defer drillBusy.Store(false)

	res, err := drillBackup(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "备份不存在")
			return
		}
		writeError(w, http.StatusBadRequest, "演练失败："+err.Error())
		return
	}
	writeJSON(w, res)
}
