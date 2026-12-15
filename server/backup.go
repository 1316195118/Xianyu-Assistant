package main

import (
	"archive/zip"
	"database/sql"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// backupDir 返回备份目录：优先 BACKUP_DIR 环境变量，否则 DB 同目录下的 backups/
func backupDir() string {
	if d := os.Getenv("BACKUP_DIR"); d != "" {
		return d
	}
	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "xianyu.db"
	}
	return filepath.Join(filepath.Dir(dbPath), "backups")
}

// dbFilePath 当前数据库文件位置（恢复备份时覆盖它）。
func dbFilePath() string {
	if p := os.Getenv("DB_PATH"); p != "" {
		return p
	}
	return "xianyu.db"
}

// backupEnabled 判断自动备份开关是否已启用。
func backupEnabled() bool { return getSetting("backup_enabled") == "1" }

// backupIntervalHours 读取自动备份间隔，非法或过小值按一小时处理。
func backupIntervalHours() int {
	h, _ := strconv.Atoi(getSetting("backup_interval_hours"))
	if h < 1 {
		h = 24
	}
	if h > 720 {
		h = 720
	}
	return h
}

// backupKeep 读取保留备份数量，并限制在允许的清理范围内。
func backupKeep() int {
	n, _ := strconv.Atoi(getSetting("backup_keep"))
	if n < 1 {
		n = 7
	}
	if n > 90 {
		n = 90
	}
	return n
}

// addFileToZip 把单个文件写进 zip。图片已压缩过，store=true 直接存档不再压，
// 免得 CPU 白花还压不小；数据库用 Deflate 能省一半以上体积。
func addFileToZip(zw *zip.Writer, name, path string, store bool) error {
	f, err := os.Open(path) // #nosec G304 -- path 由备份生成器或受控附件列表提供，不接受请求路径。
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	hdr.Name = name
	if store {
		hdr.Method = zip.Store
	} else {
		hdr.Method = zip.Deflate
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return err
}

// createBackup 生成「数据库 + 附件」的完整备份包。
//
// 以前只导出 .db：订单截图在 attachments/ 里，换机或磁盘故障后库里只剩文件名，
// 图片全丢。现在打成一个 zip：xianyu-<时间>-<tag>.zip，内含 xianyu.db 与 attachments/。
// 数据库仍用 VACUUM INTO 取一致性快照（不锁库、不中断服务）。
func createBackup(tag string) (string, error) {
	dir := backupDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	stamp := time.Now().Format("20060102-150405")
	name := fmt.Sprintf("xianyu-%s-%s.zip", stamp, tag)
	path := filepath.Join(dir, name)
	_ = os.Remove(path) // 同秒重名覆盖

	tmp, err := os.CreateTemp(dir, ".vacuum-*.db")
	if err != nil {
		return "", err
	}
	tmpDB := tmp.Name()
	tmp.Close()
	os.Remove(tmpDB) // VACUUM INTO 要求目标文件不存在
	defer os.Remove(tmpDB)

	// VACUUM INTO 不支持绑定参数，路径由本函数生成，转义单引号即可
	escaped := strings.ReplaceAll(tmpDB, "'", "''")
	if _, err := db.Exec("VACUUM INTO '" + escaped + "'"); err != nil {
		return "", err
	}

	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600) // #nosec G304 -- path 位于专用备份目录，文件名由时间戳和固定标签生成。
	if err != nil {
		return "", err
	}
	zw := zip.NewWriter(out)
	fail := func(e error) (string, error) {
		zw.Close()
		out.Close()
		os.Remove(path)
		return "", e
	}
	if err := addFileToZip(zw, "xianyu.db", tmpDB, false); err != nil {
		return fail(err)
	}
	// 附件逐个塞进 attachments/；单个文件失败不阻断整包（与预缓存容错一致）
	if entries, e := os.ReadDir(attachmentsDir()); e == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			_ = addFileToZip(zw, "attachments/"+ent.Name(),
				filepath.Join(attachmentsDir(), ent.Name()), true)
		}
	}
	if err := zw.Close(); err != nil {
		out.Close()
		os.Remove(path)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	setSetting("backup_last", time.Now().Format("2006-01-02 15:04:05"))
	// 第二落点：主备份已经写成功，这里失败只降级不报错——
	// 用户要的是「有一份能用的备份」，第二份坏了不该让整次备份显示失败。
	if dir := secondBackupDir(); dir != "" {
		if err := mirrorBackup(dir, name); err != nil {
			log.Printf("[第二备份失败] %v", err)
			setSetting("backup_mirror_error", err.Error())
			notifyWebhook(webhookBackupFailed("全部店铺", "第二备份失败："+err.Error()))
		} else {
			setSetting("backup_mirror_error", "")
			pruneSecond()
		}
	}
	pruneBackups()
	return name, nil
}

type BackupFile struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Created string `json:"created"`
	Kind    string `json:"kind"` // zip=完整包（库+附件），db=旧版仅数据库
}

// listBackupFiles 列出备份目录中的有效备份，并按修改时间从新到旧排序。
func listBackupFiles() []BackupFile {
	dir := backupDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []BackupFile{}
	}
	out := []BackupFile{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "xianyu-") {
			continue
		}
		kind := ""
		switch {
		case strings.HasSuffix(e.Name(), ".zip"):
			kind = "zip"
		case strings.HasSuffix(e.Name(), ".db"):
			kind = "db"
		default:
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, BackupFile{
			Name: e.Name(), Size: info.Size(), Kind: kind,
			Created: info.ModTime().Format("2006-01-02 15:04:05"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out
}

// pruneBackups 根据保留数量删除最旧的完整备份包和旧版数据库备份。
func pruneBackups() {
	files := listBackupFiles()
	keep := backupKeep()
	for i, f := range files {
		if i >= keep {
			os.Remove(filepath.Join(backupDir(), f.Name))
		}
	}
}

// backupLoop 定时自动备份，启动时先检查一次
func backupLoop() {
	// lastWarn 记录上次「备份过期」提醒时间，避免每轮都推。
	var lastWarn time.Time
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-shutdownCh:
			return
		case <-ticker.C:
		}
		if !backupEnabled() {
			continue
		}
		now := time.Now()
		last, _ := time.ParseInLocation("2006-01-02 15:04:05", getSetting("backup_last"), time.Local)
		if time.Since(last) < time.Duration(backupIntervalHours())*time.Hour {
			continue
		}
		// 「太久了还没备份成」也要提醒：可能是定时任务根本没在跑，或每次都失败。
		// 48 小时是一个保守阈值（默认间隔 24 小时，连续两次没成功就该有人看）。
		if time.Since(last) > 48*time.Hour {
			if now.Sub(lastWarn) > 12*time.Hour {
				notifyWebhook(webhookBackupStale("全部店铺", int(time.Since(last).Hours())))
				lastWarn = now
			}
		}
		if _, err := createBackup("auto"); err != nil {
			fmt.Println("[自动备份失败]", err)
			// 备份失败是「越拖越危险」的问题，必须主动提醒，否则没人会去看日志。
			notifyWebhook(webhookBackupFailed("全部店铺", err.Error()))
			lastWarn = now
		}
	}
}

// handleBackups 提供备份列表、配置修改和立即备份接口。
func handleBackups(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "GET":
		writeJSON(w, map[string]interface{}{
			"enabled":        backupEnabled(),
			"interval_hours": backupIntervalHours(),
			"keep":           backupKeep(),
			"last":           getSetting("backup_last"),
			"dir":            backupDir(),
			"files":          listBackupFiles(),
			"second":         buildSecondStatus(),
			"mirror_error":   getSetting("backup_mirror_error"),
		})
	case "POST":
		name, err := createBackup("manual")
		if err != nil {
			writeServerError(w, "备份", err)
			return
		}
		writeJSON(w, map[string]interface{}{"ok": true, "name": name})
	case "PUT":
		var in struct {
			Enabled       *bool `json:"enabled"`
			IntervalHours *int  `json:"interval_hours"`
			Keep          *int  `json:"keep"`
		}
		if !decodeJSONBody(w, r, &in, maxBackupJSONBody) {
			return
		}
		if in.Enabled != nil {
			v := "0"
			if *in.Enabled {
				v = "1"
			}
			setSetting("backup_enabled", v)
		}
		if in.IntervalHours != nil {
			setSetting("backup_interval_hours", strconv.Itoa(*in.IntervalHours))
		}
		if in.Keep != nil {
			setSetting("backup_keep", strconv.Itoa(*in.Keep))
		}
		writeJSON(w, map[string]bool{"ok": true})
	default:
		writeError(w, 405, "method not allowed")
	}
}

// validBackupName 校验备份文件名：前缀/后缀固定且不含路径分隔符，防目录穿越。
// 删除接口与撤销恢复写回共用同一份校验。
func validBackupName(name string) bool {
	if name == "" ||
		strings.ContainsAny(name, `/\`) ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		!strings.HasPrefix(name, "xianyu-") {
		return false
	}
	return strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".zip")
}

// handleBackupFile 下载 / 删除单个备份。文件名做严格校验，防目录穿越。
func handleBackupFile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/backups/")
	if !validBackupName(name) {
		writeError(w, 400, "无效文件名")
		return
	}
	root, err := os.OpenRoot(backupDir())
	if err != nil {
		writeError(w, 404, "备份不存在")
		return
	}
	defer root.Close()
	switch r.Method {
	case "GET":
		f, err := root.Open(name)
		if err != nil {
			writeError(w, 404, "备份不存在")
			return
		}
		defer f.Close()
		info, _ := f.Stat()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		http.ServeContent(w, r, name, info.ModTime(), f)
	case "DELETE":
		// 删除前把文件内容存成撤销快照；超 64MB 或读失败只记日志，不阻断删除。
		undoToken := snapshotBackupUndo(root, name)
		if err := root.Remove(name); err != nil {
			writeError(w, 404, "备份不存在")
			return
		}
		writeJSON(w, map[string]interface{}{"ok": true, "undo_token": undoToken})
	default:
		writeError(w, 405, "method not allowed")
	}
}

// ---------- 恢复 ----------

// restoreBusy 同一时刻只允许一个恢复：恢复会关闭并重开数据库连接。
var restoreBusy atomic.Bool

const (
	maxRestoreEntryBytes int64 = 2 << 30
	maxRestoreTotalBytes int64 = 4 << 30
)

// restoreEntryFits 判断单个备份条目是否仍在解压大小上限内。
func restoreEntryFits(declared uint64, extracted int64) bool {
	left := maxRestoreTotalBytes - extracted
	return left >= 0 &&
		declared <= uint64(maxRestoreEntryBytes) &&
		declared <= uint64(left)
}

// extractBackup 把备份包解到临时目录，返回其中的数据库文件与附件目录。
// 老格式 .db 直接返回自身路径，没有附件目录。
func extractBackup(path, dstDir string) (dbFile, attDir string, err error) {
	if strings.HasSuffix(path, ".db") {
		return path, "", nil
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", "", err
	}
	defer zr.Close()
	attDir = filepath.Join(dstDir, "attachments")
	var extracted int64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !restoreEntryFits(f.UncompressedSize64, extracted) {
			return "", "", fmt.Errorf("备份包解压后超过安全大小限制")
		}
		name := f.Name
		var target string
		switch {
		case name == "xianyu.db":
			target = filepath.Join(dstDir, "xianyu.db")
		case strings.HasPrefix(name, "attachments/"):
			// 只取 basename：备份包由我们自己生成，仍然防一手 ../ 穿越
			base := filepath.Base(name)
			if base == "" || base == "." || base == ".." {
				continue
			}
			if err := os.MkdirAll(attDir, 0700); err != nil {
				return "", "", err
			}
			target = filepath.Join(attDir, base)
		default:
			continue
		}
		rc, e := f.Open()
		if e != nil {
			return "", "", e
		}
		out, e := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600) // #nosec G304 -- target 位于本次创建的临时目录，压缩包条目只取 basename。
		if e != nil {
			rc.Close()
			return "", "", e
		}
		limit := maxRestoreEntryBytes
		if left := maxRestoreTotalBytes - extracted; left < limit {
			limit = left
		}
		var written int64
		written, e = io.Copy(out, io.LimitReader(rc, limit+1))
		out.Close()
		rc.Close()
		if e != nil {
			return "", "", e
		}
		if written > limit {
			_ = os.Remove(target)
			return "", "", fmt.Errorf("备份包解压后超过安全大小限制")
		}
		extracted += written
	}
	if dbFile = filepath.Join(dstDir, "xianyu.db"); !fileExists(dbFile) {
		return "", "", fmt.Errorf("备份包里没有数据库文件")
	}
	if !dirHasFiles(attDir) {
		attDir = ""
	}
	return dbFile, attDir, nil
}

// fileExists 判断路径是否指向存在的普通文件。
func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// dirHasFiles 判断目录存在且至少包含一个条目。
func dirHasFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

// openSQLiteReadOnly 以只读方式打开一个数据库文件，用于校验备份内容。
func openSQLiteReadOnly(path string) (*sql.DB, error) {
	d, err := sql.Open("sqlite", path+"?_pragma=query_only(1)&_pragma=busy_timeout(3000)")
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(1)
	if err := d.Ping(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// validateBackupDB 只读打开候选数据库，确认它是本应用的库而不是随便一个文件。
func validateBackupDB(path string) error {
	d, err := openSQLiteReadOnly(path)
	if err != nil {
		return err
	}
	defer d.Close()
	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM items").Scan(&n); err != nil {
		return fmt.Errorf("备份里的数据库结构不可用：%w", err)
	}
	return nil
}

// BackupPreview 是一次恢复前的只读差异摘要，帮助用户确认备份是否选错。
type BackupPreview struct {
	Name               string   `json:"name"`
	Kind               string   `json:"kind"`
	Size               int64    `json:"size"`
	Created            string   `json:"created"`
	BackupItems        int      `json:"backup_items"`
	BackupGroups       int      `json:"backup_groups"`
	BackupAttachments  int      `json:"backup_attachments"`
	CurrentItems       int      `json:"current_items"`
	CurrentGroups      int      `json:"current_groups"`
	CurrentAttachments int      `json:"current_attachments"`
	DeltaItems         int      `json:"delta_items"`
	DeltaGroups        int      `json:"delta_groups"`
	DeltaAttachments   int      `json:"delta_attachments"`
	Warnings           []string `json:"warnings"`
}

// countBackupTable 读取备份库中的表行数；旧版备份没有联单表时按零处理。
func countBackupTable(d *sql.DB, table string, optional bool) (int, error) {
	var n int
	err := d.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n)
	if err != nil && optional {
		return 0, nil
	}
	return n, err
}

// countRegularFiles 统计目录第一层的普通文件数，子目录不纳入附件数量。
func countRegularFiles(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			n++
		}
	}
	return n
}

// backupPreviewFor 解包并校验指定备份，只读取统计信息，不修改当前数据库或附件。
func backupPreviewFor(name string) (BackupPreview, error) {
	src := filepath.Join(backupDir(), name)
	info, err := os.Stat(src)
	if err != nil {
		return BackupPreview{}, err
	}
	tmpDir, err := os.MkdirTemp("", "xy-preview-*")
	if err != nil {
		return BackupPreview{}, err
	}
	defer os.RemoveAll(tmpDir)
	backupDB, attDir, err := extractBackup(src, tmpDir)
	if err != nil {
		return BackupPreview{}, err
	}
	if err := validateBackupDB(backupDB); err != nil {
		return BackupPreview{}, err
	}
	d, err := openSQLiteReadOnly(backupDB)
	if err != nil {
		return BackupPreview{}, err
	}
	backupItems, err := countBackupTable(d, "items", false)
	if err != nil {
		d.Close()
		return BackupPreview{}, err
	}
	backupGroups, _ := countBackupTable(d, "link_groups", true)
	d.Close()

	currentItems, err := countBackupTable(db, "items", false)
	if err != nil {
		return BackupPreview{}, err
	}
	currentGroups, _ := countBackupTable(db, "link_groups", true)
	kind := "zip"
	if strings.HasSuffix(name, ".db") {
		kind = "db"
	}
	p := BackupPreview{
		Name: name, Kind: kind, Size: info.Size(),
		Created:            info.ModTime().Format("2006-01-02 15:04:05"),
		BackupItems:        backupItems,
		BackupGroups:       backupGroups,
		BackupAttachments:  countRegularFiles(attDir),
		CurrentItems:       currentItems,
		CurrentGroups:      currentGroups,
		CurrentAttachments: countRegularFiles(attachmentsDir()),
	}
	p.DeltaItems = p.BackupItems - p.CurrentItems
	p.DeltaGroups = p.BackupGroups - p.CurrentGroups
	p.DeltaAttachments = p.BackupAttachments - p.CurrentAttachments
	p.Warnings = []string{}
	if p.Kind == "db" {
		p.Warnings = append(p.Warnings, "这是旧版仅数据库备份，恢复后不会带回订单截图附件。")
	}
	if p.BackupItems == 0 {
		p.Warnings = append(p.Warnings, "备份里没有交易记录，恢复后会得到空账本。")
	}
	if p.DeltaItems < 0 {
		p.Warnings = append(p.Warnings, "备份比当前账本少记录，请确认不是选错旧版本。")
	}
	return p, nil
}

// handleBackupPreview 在恢复前展示备份与当前库的记录、联单和附件差异。
func handleBackupPreview(w http.ResponseWriter, r *http.Request) {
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
	if !validBackupName(in.Name) {
		writeError(w, http.StatusBadRequest, "无效文件名")
		return
	}
	p, err := backupPreviewFor(in.Name)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "备份不存在")
			return
		}
		writeError(w, http.StatusBadRequest, "这份备份不能用于恢复："+err.Error())
		return
	}
	writeJSON(w, p)
}

// handleBackupRestore：POST /api/backups/restore {name}
//
// 步骤：校验备份可用 → 先给当前状态做一份 pre-restore 备份 → 关闭连接
//
//	→ 覆盖数据库与附件 → 重新打开连接。任何一步失败都尽量把旧库放回去，
//
// 不让服务停在「库文件半截」的状态。
func handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeError(w, 405, "method not allowed")
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !decodeJSONBody(w, r, &in, 4096) {
		return
	}
	if !validBackupName(in.Name) {
		writeError(w, 400, "无效文件名")
		return
	}
	src := filepath.Join(backupDir(), in.Name)
	if !fileExists(src) {
		writeError(w, 404, "备份不存在")
		return
	}
	if !restoreBusy.CompareAndSwap(false, true) {
		writeError(w, 409, "正在恢复另一份备份，请稍候")
		return
	}
	defer restoreBusy.Store(false)

	tmpDir, err := os.MkdirTemp("", "xy-restore-*")
	if err != nil {
		writeServerError(w, "准备恢复", err)
		return
	}
	defer os.RemoveAll(tmpDir)

	restoreDB, attDir, err := extractBackup(src, tmpDir)
	if err != nil {
		writeServerError(w, "解包备份", err)
		return
	}
	if err := validateBackupDB(restoreDB); err != nil {
		writeError(w, 400, "这份备份不能用于恢复："+err.Error())
		return
	}
	// 先给当前状态留退路；失败就中止，不在没有退路的情况下覆盖数据
	if _, err := createBackup("pre-restore"); err != nil {
		writeServerError(w, "恢复前自动备份", err)
		return
	}

	dbPath := dbFilePath()
	oldTmp := filepath.Join(tmpDir, "old.db")
	if err := copyFile(dbPath, oldTmp); err != nil {
		writeServerError(w, "暂存当前数据库", err)
		return
	}

	db.Close()
	if err := copyFile(restoreDB, dbPath); err != nil {
		// 放回旧库，保持服务可用；回滚本身失败必须告诉调用方，否则服务会带着半个库继续跑
		if rbErr := rollbackDB(oldTmp); rbErr != nil {
			log.Printf("恢复备份失败后回滚数据库也失败：%v", rbErr)
			writeError(w, 500, "恢复失败，且回滚旧库也失败，请用 pre-restore 备份手动恢复："+rbErr.Error())
			return
		}
		writeServerError(w, "写入备份数据库", err)
		return
	}
	restoredAtts := 0
	if attDir != "" {
		restoredAtts = copyAttachments(attDir)
	}
	if err := initDB(); err != nil {
		if rbErr := rollbackDB(oldTmp); rbErr != nil {
			log.Printf("恢复后打开数据库失败且回滚也失败：%v", rbErr)
			writeError(w, 500, "恢复后打开数据库失败，且回滚旧库也失败，请用 pre-restore 备份手动恢复："+rbErr.Error())
			return
		}
		writeServerError(w, "重新打开数据库", err)
		return
	}
	apiReadCache.clearAll()

	var items int
	if err := db.QueryRow("SELECT COUNT(*) FROM items").Scan(&items); err != nil {
		// 计数只用于回显，读不到不影响恢复结果，但要留下痕迹便于排查
		log.Printf("恢复完成后统计记录数失败：%v", err)
	}
	writeJSON(w, map[string]interface{}{
		"ok": true, "items": items, "attachments": restoredAtts,
	})
}

// rollbackDB 把恢复前的数据库副本放回原位并重新打开，失败时返回具体原因，
// 让调用方能把「恢复失败且回滚失败」这种最坏情况如实告诉用户。
func rollbackDB(oldTmp string) error {
	if err := copyFile(oldTmp, dbFilePath()); err != nil {
		return fmt.Errorf("写回旧库失败：%w", err)
	}
	if err := initDB(); err != nil {
		return fmt.Errorf("重新打开旧库失败：%w", err)
	}
	return nil
}

// copyFile 覆盖式复制，失败时删除半截目标，避免留下损坏文件。
func copyFile(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- src 由恢复流程传入固定数据库文件或受控临时路径。
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600) // #nosec G304 -- dst 由恢复流程传入固定数据库文件或受控临时路径。
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	return out.Close()
}

// copyAttachments 把备份里的附件补回附件目录（同名覆盖，不动多余文件）。
func copyAttachments(srcDir string) int {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return 0
	}
	dstDir := attachmentsDir()
	if err := os.MkdirAll(dstDir, 0700); err != nil {
		return 0
	}
	n := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		if copyFile(filepath.Join(srcDir, ent.Name()), filepath.Join(dstDir, ent.Name())) == nil {
			n++
		}
	}
	return n
}
