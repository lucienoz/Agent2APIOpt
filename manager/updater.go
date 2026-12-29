package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type updateResult struct {
	Version     string
	FromVersion string
	BackupDir   string
	RolledBack  bool
	Message     string
}

func (a *App) runUpdateWrapper(ctx context.Context, target string, bootstrap bool) {
	defer a.updateWG.Done()
	defer a.endUpdate()

	started := nowString()
	res, err := a.runUpdate(ctx, target, bootstrap)
	finished := nowString()

	a.mu.Lock()
	a.reconcileCurrentLocked()
	version := res.Version
	if version == "" {
		version = target
	}
	rec := &UpdateRecord{
		Version:     version,
		FromVersion: res.FromVersion,
		Status:      "success",
		Message:     res.Message,
		StartedAt:   started,
		FinishedAt:  finished,
		BackupDir:   res.BackupDir,
		RolledBack:  res.RolledBack,
	}
	if err != nil {
		rec.Status = "failed"
		rec.Error = err.Error()
		if res.Message != "" {
			rec.Message = res.Message
		}
	}
	a.state.LastUpdate = rec
	a.reconcileCurrentLocked()
	a.saveStateLocked()
	from := res.FromVersion
	a.mu.Unlock()

	if err != nil {
		a.logf("更新任务失败: %v", err)
		return
	}
	a.logf("更新任务成功: %s -> %s", from, version)
}

func (a *App) runUpdate(ctx context.Context, target string, bootstrap bool) (updateResult, error) {
	a.mu.Lock()
	cfg := a.cfg
	current := a.state.CurrentVersion
	a.mu.Unlock()

	res := updateResult{FromVersion: current, Version: target}
	fail := func(err error) (updateResult, error) {
		return res, err
	}

	a.setProgress("检查更新源", "正在获取 Release 信息")
	releases, err := fetchReleases(ctx, cfg.Proxy)
	if err != nil {
		return fail(err)
	}
	selected, err := selectRelease(releases, cfg.Channel)
	if err != nil {
		return fail(err)
	}
	rel := selected
	if strings.TrimSpace(target) != "" {
		rel, err = findReleaseByVersion(releases, target)
		if err != nil {
			return fail(err)
		}
		if CompareVersions(rel.Version, selected.Version) != 0 {
			return fail(fmt.Errorf("目标版本 %s 不是当前 %s 通道的最新版本 %s", rel.VersionText, cfg.Channel, selected.VersionText))
		}
	}
	res.Version = rel.VersionText
	if !bootstrap && current != "" {
		cv, err := ParseVersion(current)
		if err == nil && CompareVersions(rel.Version, cv) <= 0 {
			return fail(fmt.Errorf("当前已安装 %s，无需安装 %s", current, rel.VersionText))
		}
	}

	asset, err := selectServerAsset(rel)
	if err != nil {
		return fail(err)
	}

	stageDir, err := os.MkdirTemp(a.stagingDir, "update-"+rel.VersionText+"-")
	if err != nil {
		return fail(fmt.Errorf("创建临时目录失败: %w", err))
	}
	defer os.RemoveAll(stageDir)

	client, err := newHTTPClient(cfg.Proxy, 20*time.Minute)
	if err != nil {
		return fail(err)
	}

	a.setProgress("下载更新", fmt.Sprintf("正在获取 %s 的 %s", rel.VersionText, asset.Name))
	expected, err := resolveChecksum(ctx, client, rel, asset)
	if err != nil {
		return fail(err)
	}
	archivePath := filepath.Join(stageDir, asset.Name)
	actual, written, err := downloadToFile(ctx, client, asset.BrowserDownloadURL, archivePath, maxInstallerBytes)
	if err != nil {
		return fail(err)
	}
	if asset.Size > 0 && written != asset.Size {
		return fail(fmt.Errorf("安装包大小不一致: 期望 %d，实际 %d", asset.Size, written))
	}
	if !strings.EqualFold(actual, expected) {
		return fail(fmt.Errorf("安装包 sha256 校验失败: 期望 %s，实际 %s", expected, actual))
	}

	a.setProgress("校验通过", fmt.Sprintf("sha256 %s", actual[:12]+"…"))
	extractDir := filepath.Join(stageDir, "extract")
	if err := extractServerArchive(archivePath, extractDir); err != nil {
		return fail(err)
	}

	a.setProgress("安装新版本", "正在准备版本目录")
	finalDir := filepath.Join(a.versionsDir, rel.VersionText)
	if err := os.RemoveAll(finalDir); err != nil {
		return fail(fmt.Errorf("清理旧版本目录失败: %w", err))
	}
	if err := os.Rename(extractDir, finalDir); err != nil {
		return fail(fmt.Errorf("写入版本目录失败: %w", err))
	}

	if err := ctx.Err(); err != nil {
		return fail(err)
	}

	// From here on the backend lifecycle is mutated. Hold backendMu until the
	// update (or its rollback) finishes so the supervisor cannot start or stop
	// a different version concurrently.
	a.backendMu.Lock()
	defer a.backendMu.Unlock()

	a.setProgress("停止内核", "正在优雅停止 agent2api-server")
	if err := a.backend.Stop(65 * time.Second); err != nil {
		_ = a.restoreOldBackend(current)
		return fail(fmt.Errorf("停止旧内核失败: %w", err))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}

	a.setProgress("备份数据库", "正在保存 SQLite 数据库快照")
	backupDir, backupErr := a.backupDatabase(current, rel.VersionText)
	if backupErr != nil {
		_ = a.restoreOldBackend(current)
		return fail(fmt.Errorf("备份数据库失败: %w", backupErr))
	}
	res.BackupDir = backupDir

	a.setProgress("切换版本", fmt.Sprintf("current -> %s", rel.VersionText))
	if err := a.switchCurrent(rel.VersionText); err != nil {
		_ = a.restoreOldBackend(current)
		return fail(err)
	}

	rollback := func(cause error) (updateResult, error) {
		a.logf("新版本启动失败，开始回滚: %v", cause)
		a.setProgress("回滚旧版本", "正在恢复 previous 版本")
		_ = a.backend.Stop(15 * time.Second)
		if current == "" {
			_ = a.clearCurrent()
			res.RolledBack = true
			res.Message = "新版本启动失败，已清理版本指针"
			a.mu.Lock()
			a.reconcileCurrentLocked()
			a.saveStateLocked()
			a.mu.Unlock()
			return res, cause
		}
		if err := a.switchCurrent(current); err != nil {
			a.logf("回滚版本指针失败: %v", err)
			return res, fmt.Errorf("%v；回滚版本指针失败: %w", cause, err)
		}
		a.mu.Lock()
		a.reconcileCurrentLocked()
		a.saveStateLocked()
		a.mu.Unlock()
		if err := a.restoreOldBackend(current); err != nil {
			a.logf("回滚后重启旧内核失败: %v", err)
			return res, fmt.Errorf("%v；回滚后旧内核启动失败: %w", cause, err)
		}
		res.RolledBack = true
		res.Message = "新版本启动失败，已自动回滚旧内核"
		return res, cause
	}

	a.setProgress("启动新内核", fmt.Sprintf("正在启动 %s", rel.VersionText))
	if err := a.backend.EnsureStarted(rel.VersionText, finalDir); err != nil {
		return rollback(fmt.Errorf("启动新内核失败: %w", err))
	}
	healthCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	err = a.backend.WaitHealthy(healthCtx, rel.VersionText, 50*time.Second)
	cancel()
	if err != nil {
		return rollback(fmt.Errorf("新内核健康检查失败: %w", err))
	}

	a.setProgress("清理旧版本", "保留最近的内核版本")
	a.pruneVersions(cfg.KeepVersions, rel.VersionText)
	a.mu.Lock()
	updateLatest := a.state.LatestVersion == ""
	if !updateLatest {
		if lv, err := ParseVersion(a.state.LatestVersion); err != nil || CompareVersions(rel.Version, lv) >= 0 {
			updateLatest = true
		}
	}
	if updateLatest {
		a.state.LatestVersion = rel.VersionText
		a.state.LatestRelease = releaseSummary(rel)
	}
	a.mu.Unlock()
	res.Message = "更新完成"
	return res, nil
}

func (a *App) restoreOldBackend(version string) error {
	if version == "" {
		return nil
	}
	dir := filepath.Join(a.versionsDir, version)
	if err := a.backend.EnsureStarted(version, dir); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	if err := a.backend.WaitHealthy(ctx, version, 50*time.Second); err != nil {
		_ = a.backend.Stop(10 * time.Second)
		return err
	}
	return nil
}

func (a *App) backupDatabase(from, to string) (string, error) {
	entries, err := os.ReadDir(a.dataDir)
	if err != nil {
		return "", err
	}
	var files []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		if isDatabaseFile(name) {
			files = append(files, name)
		}
	}
	if len(files) == 0 {
		return "", nil
	}
	fromLabel := from
	if fromLabel == "" {
		fromLabel = "empty"
	}
	dirName := fmt.Sprintf("%s-%s-to-%s", timestampForPath(time.Now()), fromLabel, to)
	backupDir := filepath.Join(a.backupsDir, dirName)
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return "", err
	}
	for _, name := range files {
		if err := copyFile(filepath.Join(backupDir, name), filepath.Join(a.dataDir, name), 0o644); err != nil {
			_ = os.RemoveAll(backupDir)
			return "", fmt.Errorf("复制 %s 失败: %w", name, err)
		}
	}
	if a.logger != nil {
		a.logger.Printf("数据库已备份: %s (%d 个文件)", backupDir, len(files))
	}
	return backupDir, nil
}

// isDatabaseFile matches SQLite databases and their WAL/journal sidecars
// (for example agent2api.db, agent2api.db-wal, agent2api.db-shm, ads.db).
func isDatabaseFile(name string) bool {
	lower := strings.ToLower(name)
	for _, ext := range []string{".db", ".sqlite", ".sqlite3"} {
		if strings.HasSuffix(lower, ext) || strings.Contains(lower, ext+"-") {
			return true
		}
	}
	return false
}

func (a *App) pruneVersions(keep int, current string) {
	if keep < 2 {
		keep = 2
	}
	entries, err := os.ReadDir(a.versionsDir)
	if err != nil {
		return
	}
	type verDir struct {
		name string
		ver  Version
	}
	var versions []verDir
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		v, err := ParseVersion(e.Name())
		if err != nil {
			continue
		}
		versions = append(versions, verDir{name: e.Name(), ver: v})
	}
	sort.Slice(versions, func(i, j int) bool {
		return CompareVersions(versions[i].ver, versions[j].ver) > 0
	})
	keepSet := map[string]bool{current: true}
	for _, v := range versions {
		if len(keepSet) >= keep {
			break
		}
		keepSet[v.name] = true
	}
	for _, v := range versions {
		if keepSet[v.name] {
			continue
		}
		path := filepath.Join(a.versionsDir, v.name)
		if err := os.RemoveAll(path); err != nil {
			a.logf("清理旧版本 %s 失败: %v", v.name, err)
		} else {
			a.logf("已清理旧版本 %s", v.name)
		}
	}
}

func (a *App) tailUpdaterLog(lines int) []string {
	out, err := tailLines(a.updaterLog, lines)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []string{}
		}
		return []string{err.Error()}
	}
	return out
}
