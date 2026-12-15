package main

// 备份的第二落点。
//
// 为什么需要：主备份目录和数据库在同一个磁盘上。盘坏了、目录被误删、
// 或者容器没挂载持久卷，主备份会和账本一起消失——这正是「有备份但救不了」。
//
// 约束：第二落点只在 BACKUP_DIR_2 配置后才启用，且永远不参与读取业务数据；
// 它是一份只写不读的镜像，唯一会被读的时刻是「主目录那份丢了」时的恢复演练。

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// secondBackupDir 返回第二备份目录；未配置时返回空字符串（功能关闭）。
func secondBackupDir() string {
	d := strings.TrimSpace(os.Getenv("BACKUP_DIR_2"))
	if d == "" {
		return ""
	}
	// 和主目录一样会拖就失去意义，直接拒绝并让调用方看到原因。
	if samePath(d, backupDir()) {
		return ""
	}
	return d
}

// samePath 粗略比较两个路径是否指向同一位置。
// 用 Clean + Abs 而不是 EvalSymlinks：符号链接不存在时也要能判断，
// 这里只需要挡住「主备写成同一个目录」这种明显误配。
func samePath(a, b string) bool {
	ca, errA := filepath.Abs(filepath.Clean(a))
	cb, errB := filepath.Abs(filepath.Clean(b))
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ca == cb
}

// mirrorBackup 把刚生成的备份复制到第二目录，并做大小与内容摘要校验。
//
// 返回错误时调用方只记日志、不改主流程：主备份已经成功，
// 第二份失败属于「冗余降级」，不该让用户以为整个备份没做。
func mirrorBackup(dir, name string) error {
	if dir == "" {
		return nil
	}
	src := filepath.Join(backupDir(), name)
	dst := filepath.Join(dir, name)

	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}

	srcSum, err := fileSHA256(src)
	if err != nil {
		return err
	}
	if err := copyFile(src, dst); err != nil {
		return err
	}
	dstSum, err := fileSHA256(dst)
	if err != nil {
		return err
	}
	if srcSum != dstSum {
		// 复制坏了必须删掉，不能留一个看着存在、实际不可用的备份骗人。
		os.Remove(dst)
		return fmt.Errorf("第二备份校验不一致：%s", name)
	}
	if st, err := os.Stat(dst); err != nil || st.Size() != info.Size() {
		os.Remove(dst)
		return fmt.Errorf("第二备份大小不一致：%s", name)
	}
	return nil
}

// fileSHA256 计算文件内容摘要，用于主备一致性校验。
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- 路径来自备份目录内的固定文件名。
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// listSecondBackups 列出第二目录中的备份文件名，用于界面上展示「另一份在哪」。
func listSecondBackups() []BackupFile {
	dir := secondBackupDir()
	if dir == "" {
		return []BackupFile{}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []BackupFile{}
	}
	out := []BackupFile{}
	for _, e := range entries {
		if e.IsDir() || !validBackupName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		kind := "zip"
		if strings.HasSuffix(e.Name(), ".db") {
			kind = "db"
		}
		out = append(out, BackupFile{
			Name: e.Name(), Size: info.Size(), Kind: kind,
			Created: info.ModTime().Format("2006-01-02 15:04:05"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out
}

// pruneSecond 按与主目录相同的保留份数清理第二目录，避免它无限增长。
func pruneSecond() {
	dir := secondBackupDir()
	if dir == "" {
		return
	}
	files := listSecondBackups()
	keep := backupKeep()
	for i, f := range files {
		if i >= keep {
			os.Remove(filepath.Join(dir, f.Name))
		}
	}
}

// mirrorDecision 判断一次备份是否需要镜像，并给出人话原因（用于状态展示）。
func mirrorDecision() (bool, string) {
	d := strings.TrimSpace(os.Getenv("BACKUP_DIR_2"))
	if d == "" {
		return false, "未配置第二备份目录"
	}
	if secondBackupDir() == "" {
		return false, "第二备份目录与主目录相同，已忽略"
	}
	return true, ""
}

// secondStatus 汇总第二落点的状态，供 /api/backups 返回。
type secondStatus struct {
	Enabled    bool         `json:"enabled"`
	Dir        string       `json:"dir"`
	Note       string       `json:"note"`
	Files      []BackupFile `json:"files"`
	Count      int          `json:"count"`
	LatestName string       `json:"latest_name"`
	// Source 说明最近一次备份在两边是否都在，帮助判断镜像有没有真的生效。
	OnlyInMain    int `json:"only_in_main"`
	OnlyInSecond  int `json:"only_in_second"`
	BothSidesSame int `json:"both_sides_same"`
}

// buildSecondStatus 比对主备两个目录，找出只存在于一侧的文件。
// 只存在于第二目录通常意味着主备份被清理或主盘丢过，值得让用户看见。
func buildSecondStatus() secondStatus {
	dir := secondBackupDir()
	if dir == "" {
		_, note := mirrorDecision()
		return secondStatus{Enabled: false, Note: note, Files: []BackupFile{}}
	}
	second := listSecondBackups()
	main := listBackupFiles()
	mainSet := map[string]bool{}
	for _, f := range main {
		mainSet[f.Name] = true
	}
	secondSet := map[string]bool{}
	for _, f := range second {
		secondSet[f.Name] = true
	}
	st := secondStatus{Enabled: true, Dir: dir, Files: second, Count: len(second)}
	if len(second) > 0 {
		st.LatestName = second[0].Name
	}
	for name := range mainSet {
		if secondSet[name] {
			st.BothSidesSame++
		} else {
			st.OnlyInMain++
		}
	}
	for name := range secondSet {
		if !mainSet[name] {
			st.OnlyInSecond++
		}
	}
	return st
}

// handleBackupMirrorStatus GET /api/backups/mirror
// 单独给一个只读接口，是为了让前端在不触发备份动作的情况下检查冗余状态。
func handleBackupMirrorStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, buildSecondStatus())
}
