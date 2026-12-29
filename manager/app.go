package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

var errUpdateBusy = errors.New("已有更新或安装任务正在进行")

type App struct {
	appDir       string
	dataDir      string
	launcherDir  string
	runtimeDir   string
	versionsDir  string
	stagingDir   string
	backupsDir   string
	configPath   string
	statePath    string
	updaterLog   string
	managerPort  int
	backendPort  int
	shellVersion string

	logFile *os.File
	logger  *log.Logger
	backend *Backend

	mu          sync.Mutex
	cfg         Config
	state       PersistentState
	updating    bool
	updateStage string
	updateProg  string

	checkMu sync.Mutex
	wakeCh  chan struct{}

	// backendMu serializes kernel start/stop sequences between the supervisor
	// and an in-progress update.
	backendMu sync.Mutex

	ctx         context.Context
	cancel      context.CancelFunc
	taskMu      sync.Mutex
	tasksClosed bool
	updateWG    sync.WaitGroup

	gatewayMu      sync.Mutex
	gatewayServers []*http.Server
	gatewaySockets []string
}

func NewApp(appDir, dataDir string, managerPort, backendPort int, shellVersion string) (*App, error) {
	launcherDir := filepath.Join(dataDir, "launcher")
	a := &App{
		appDir:       appDir,
		dataDir:      dataDir,
		launcherDir:  launcherDir,
		runtimeDir:   filepath.Join(launcherDir, "runtime"),
		versionsDir:  filepath.Join(launcherDir, "runtime", "versions"),
		stagingDir:   filepath.Join(launcherDir, "staging"),
		backupsDir:   filepath.Join(launcherDir, "backups"),
		configPath:   filepath.Join(launcherDir, "config.json"),
		statePath:    filepath.Join(launcherDir, "state.json"),
		updaterLog:   filepath.Join(launcherDir, "updater.log"),
		managerPort:  managerPort,
		backendPort:  backendPort,
		shellVersion: shellVersion,
		wakeCh:       make(chan struct{}, 1),
	}
	for _, d := range []string{a.dataDir, a.launcherDir, a.runtimeDir, a.versionsDir, a.stagingDir, a.backupsDir} {
		if err := ensureDir(d, 0o755); err != nil {
			return nil, err
		}
	}
	_ = os.RemoveAll(a.stagingDir)
	_ = ensureDir(a.stagingDir, 0o755)
	logFile, err := os.OpenFile(a.updaterLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开日志失败: %w", err)
	}
	a.logFile = logFile
	a.logger = log.New(io.MultiWriter(os.Stdout, logFile), "", log.LstdFlags|log.Lmsgprefix)

	cfg, err := loadConfig(a.configPath)
	if err != nil {
		a.logf("配置读取失败，使用默认配置: %v", err)
		cfg = defaultConfig()
	}
	if err := saveConfig(a.configPath, cfg); err != nil {
		a.logf("保存默认配置失败: %v", err)
	}
	a.cfg = cfg

	if err := readJSONFile(a.statePath, &a.state); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.logf("状态文件读取失败，将重新生成: %v", err)
		a.state = PersistentState{}
	}
	a.mu.Lock()
	a.reconcileCurrentLocked()
	a.mu.Unlock()
	_ = atomicWriteJSON(a.statePath, a.state)

	a.backend = NewBackend(appDir, dataDir, launcherDir, backendPort, a.logger)
	a.ctx, a.cancel = context.WithCancel(context.Background())
	return a, nil
}

func (a *App) logf(format string, args ...any) {
	if a.logger != nil {
		a.logger.Printf(format, args...)
	}
}

func (a *App) saveStateLocked() {
	if err := atomicWriteJSON(a.statePath, a.state); err != nil {
		a.logf("保存状态文件失败: %v", err)
	}
}

func (a *App) readCurrentVersion() string {
	link := filepath.Join(a.runtimeDir, "current")
	target, err := os.Readlink(link)
	if err != nil {
		return ""
	}
	base := filepath.Base(filepath.Clean(target))
	if base == "" || base == "." || base == ".." || strings.Contains(base, string(filepath.Separator)) {
		return ""
	}
	if _, err := ParseVersion(base); err != nil {
		return ""
	}
	if !isRegularFile(filepath.Join(a.versionsDir, base, "agent2api-server")) {
		return ""
	}
	return base
}

func (a *App) reconcileCurrentLocked() {
	cv := a.readCurrentVersion()
	a.state.CurrentVersion = cv
	if a.state.LatestVersion != "" {
		a.state.UpdateAvailable = shouldUpdate(cv, a.state.LatestVersion)
	} else {
		a.state.UpdateAvailable = cv == ""
	}
}

func shouldUpdate(current, latest string) bool {
	if latest == "" {
		return false
	}
	lv, err := ParseVersion(latest)
	if err != nil {
		return false
	}
	if current == "" {
		return true
	}
	cv, err := ParseVersion(current)
	if err != nil {
		return true
	}
	return CompareVersions(lv, cv) > 0
}

func (a *App) switchCurrent(version string) error {
	if _, err := ParseVersion(version); err != nil {
		return err
	}
	versionDir := filepath.Join(a.versionsDir, version)
	if !isRegularFile(filepath.Join(versionDir, "agent2api-server")) {
		return fmt.Errorf("版本目录缺少 agent2api-server: %s", versionDir)
	}
	tmpLink := filepath.Join(a.runtimeDir, fmt.Sprintf(".current-%d-%d", os.Getpid(), time.Now().UnixNano()))
	if err := os.Symlink(filepath.Join("versions", version), tmpLink); err != nil {
		return err
	}
	defer os.Remove(tmpLink)
	current := filepath.Join(a.runtimeDir, "current")
	if err := os.Rename(tmpLink, current); err != nil {
		return fmt.Errorf("切换 current 失败: %w", err)
	}
	return nil
}

func (a *App) clearCurrent() error {
	current := filepath.Join(a.runtimeDir, "current")
	if err := os.Remove(current); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (a *App) status() StatusResponse {
	a.mu.Lock()
	state := a.state
	if state.LatestRelease != nil {
		r := *state.LatestRelease
		state.LatestRelease = &r
	}
	if state.LastUpdate != nil {
		u := *state.LastUpdate
		state.LastUpdate = &u
	}
	cfg := a.cfg
	updating := a.updating
	stage := a.updateStage
	progress := a.updateProg
	a.mu.Unlock()

	return StatusResponse{
		ShellVersion:    a.shellVersion,
		CurrentVersion:  state.CurrentVersion,
		LatestVersion:   state.LatestVersion,
		UpdateAvailable: state.UpdateAvailable,
		Channel:         cfg.Channel,
		Config:          cfg,
		LatestRelease:   state.LatestRelease,
		LastCheckAt:     state.LastCheckAt,
		LastCheckError:  state.LastCheckError,
		LastUpdate:      state.LastUpdate,
		BackendRunning:  a.backend.IsRunning(),
		BackendPID:      a.backend.PID(),
		BackendVersion:  a.backend.Version(),
		BackendError:    a.backend.LastError(),
		Updating:        updating,
		UpdateStage:     stage,
		UpdateProgress:  progress,
		ManagerPort:     a.managerPort,
		BackendPort:     a.backendPort,
		DataDir:         a.dataDir,
		RuntimeDir:      a.runtimeDir,
		ManagerLog:      filepath.Join(a.dataDir, "manager.log"),
		UpdaterLog:      a.updaterLog,
		Arch:            runtime.GOARCH,
	}
}

func (a *App) Start() {
	a.backend.CleanupStale()
	go a.checkerLoop()
	a.mu.Lock()
	needBootstrap := a.state.CurrentVersion == "" && a.cfg.AutoInstallOnEmpty
	a.mu.Unlock()
	if needBootstrap && a.startUpdateTask(a.ctx, "", true) {
		a.logf("未检测到已安装内核，开始自动下载最新内核")
	}
	go a.supervisorLoop()
}

func (a *App) Shutdown() {
	a.taskMu.Lock()
	a.tasksClosed = true
	a.taskMu.Unlock()
	a.cancel()
	done := make(chan struct{})
	go func() {
		a.updateWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		a.logf("等待更新任务结束超时，继续停止内核")
	}
	_ = a.backend.Stop(65 * time.Second)
	if a.logFile != nil {
		_ = a.logFile.Close()
	}
}

func (a *App) supervisorLoop() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	var backoff time.Duration
	var nextAttempt time.Time
	for {
		select {
		case <-a.ctx.Done():
			return
		default:
		}
		if time.Now().After(nextAttempt) {
			if err := a.ensureBackendRunning(); err != nil {
				if backoff == 0 {
					backoff = 5 * time.Second
				} else {
					backoff *= 2
					if backoff > 60*time.Second {
						backoff = 60 * time.Second
					}
				}
				nextAttempt = time.Now().Add(backoff)
				a.logf("内核守护失败，%s 后重试: %v", backoff, err)
			} else {
				backoff = 0
				nextAttempt = time.Time{}
			}
		}
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) ensureBackendRunning() error {
	a.backendMu.Lock()
	defer a.backendMu.Unlock()

	a.mu.Lock()
	if a.updating || a.state.CurrentVersion == "" {
		a.mu.Unlock()
		return nil
	}
	cv := a.state.CurrentVersion
	if a.backend.IsRunning() {
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()

	if !portAvailable(a.backendPort) {
		err := fmt.Errorf("端口 %d 已被占用，请先停止占用该端口的服务（例如旧 Agent2API 应用）", a.backendPort)
		a.backend.setLastError(err.Error())
		return err
	}

	versionDir := filepath.Join(a.versionsDir, cv)
	if err := a.backend.EnsureStarted(cv, versionDir); err != nil {
		return err
	}
	pid := a.backend.PID()
	ctx, cancel := context.WithTimeout(a.ctx, 50*time.Second)
	defer cancel()
	if err := a.backend.WaitHealthy(ctx, cv, 45*time.Second); err != nil {
		if a.ctx.Err() == nil && pid > 0 {
			_ = a.backend.StopPID(pid, 10*time.Second)
		}
		return err
	}
	return nil
}

func (a *App) checkerLoop() {
	first := true
	for {
		delay := 0 * time.Second
		a.mu.Lock()
		cfg := a.cfg
		a.mu.Unlock()
		if first {
			delay = time.Duration(cfg.InitialCheckDelaySeconds) * time.Second
		} else {
			delay = time.Duration(cfg.CheckIntervalHours) * time.Hour
		}
		timer := time.NewTimer(delay)
		select {
		case <-a.ctx.Done():
			timer.Stop()
			return
		case <-a.wakeCh:
			timer.Stop()
		case <-timer.C:
		}
		ctx, cancel := context.WithTimeout(a.ctx, 90*time.Second)
		if err := a.CheckNow(ctx); err != nil && a.ctx.Err() == nil {
			a.logf("自动检查更新失败: %v", err)
		}
		cancel()
		first = false
	}
}

func (a *App) CheckNow(ctx context.Context) error {
	a.checkMu.Lock()
	defer a.checkMu.Unlock()

	a.mu.Lock()
	channel := a.cfg.Channel
	proxy := a.cfg.Proxy
	a.mu.Unlock()

	releases, err := fetchReleases(ctx, proxy)
	now := nowString()
	if err != nil {
		a.mu.Lock()
		a.state.LastCheckAt = now
		a.state.LastCheckError = err.Error()
		a.saveStateLocked()
		a.mu.Unlock()
		return err
	}
	rel, err := selectRelease(releases, channel)
	if err != nil {
		a.mu.Lock()
		a.state.LastCheckAt = now
		a.state.LastCheckError = err.Error()
		a.saveStateLocked()
		a.mu.Unlock()
		return err
	}
	a.mu.Lock()
	a.state.LastCheckAt = now
	a.state.LastCheckError = ""
	a.state.LatestVersion = rel.VersionText
	a.state.LatestRelease = releaseSummary(rel)
	a.state.UpdateAvailable = shouldUpdate(a.state.CurrentVersion, rel.VersionText)
	a.saveStateLocked()
	a.mu.Unlock()
	a.logf("检查更新完成: channel=%s latest=%s current=%s updateAvailable=%v", channel, rel.VersionText, a.status().CurrentVersion, shouldUpdate(a.status().CurrentVersion, rel.VersionText))
	return nil
}

func (a *App) UpdateConfig(next Config) error {
	next = next.normalized()
	if err := next.validate(); err != nil {
		return err
	}
	if err := saveConfig(a.configPath, next); err != nil {
		return err
	}
	a.mu.Lock()
	changedChannel := next.Channel != a.cfg.Channel
	a.cfg = next
	a.state.UpdateAvailable = shouldUpdate(a.state.CurrentVersion, a.state.LatestVersion)
	a.saveStateLocked()
	a.mu.Unlock()
	a.logf("配置已更新: channel=%s interval=%dh proxy=%t keep=%d", next.Channel, next.CheckIntervalHours, next.Proxy != "", next.KeepVersions)
	if changedChannel {
		a.wakeChecker()
	}
	return nil
}

func (a *App) wakeChecker() {
	select {
	case a.wakeCh <- struct{}{}:
	default:
	}
}

func (a *App) beginUpdate() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.updating {
		return false
	}
	a.updating = true
	a.updateStage = "准备更新"
	a.updateProg = ""
	return true
}

func (a *App) endUpdate() {
	a.mu.Lock()
	a.updating = false
	a.updateStage = ""
	a.updateProg = ""
	a.mu.Unlock()
}

func (a *App) setProgress(stage, progress string) {
	a.mu.Lock()
	a.updateStage = stage
	a.updateProg = progress
	a.mu.Unlock()
	a.logf("[%s] %s", stage, progress)
}

// startUpdateTask registers an update goroutine unless the app is shutting
// down or another update is already running. Registering under taskMu keeps
// updateWG.Add from racing with Shutdown's Wait.
func (a *App) startUpdateTask(ctx context.Context, target string, bootstrap bool) bool {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if a.tasksClosed {
		return false
	}
	if !a.beginUpdate() {
		return false
	}
	a.updateWG.Add(1)
	go a.runUpdateWrapper(ctx, target, bootstrap)
	return true
}

func (a *App) StartUpdate(target string) error {
	if !a.startUpdateTask(a.ctx, target, false) {
		return errUpdateBusy
	}
	return nil
}

func (a *App) isUpdating() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.updating
}
