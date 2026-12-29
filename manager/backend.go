package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Backend struct {
	appDir      string
	dataDir     string
	launcherDir string
	port        int
	logger      *log.Logger

	opMu sync.Mutex
	mu   sync.Mutex

	cmd       *exec.Cmd
	done      chan struct{}
	version   string
	pid       int
	startedAt time.Time
	stopping  bool
	lastErr   string
}

func NewBackend(appDir, dataDir, launcherDir string, port int, logger *log.Logger) *Backend {
	return &Backend{
		appDir:      appDir,
		dataDir:     dataDir,
		launcherDir: launcherDir,
		port:        port,
		logger:      logger,
	}
}

func (b *Backend) pidFilePath() string {
	return filepath.Join(b.launcherDir, "backend.pid")
}

func (b *Backend) logFilePath() string {
	return filepath.Join(b.launcherDir, "backend.log")
}

func (b *Backend) IsRunning() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cmd != nil
}

func (b *Backend) PID() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cmd == nil || b.cmd.Process == nil {
		return 0
	}
	return b.cmd.Process.Pid
}

func (b *Backend) Version() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.version
}

func (b *Backend) LastError() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastErr
}

func (b *Backend) StartedAt() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.startedAt
}

func (b *Backend) EnsureStarted(version, versionDir string) error {
	b.opMu.Lock()
	defer b.opMu.Unlock()

	b.mu.Lock()
	running := b.cmd != nil
	runningVersion := b.version
	b.mu.Unlock()
	if running {
		if runningVersion != version {
			return fmt.Errorf("agent2api-server 正在运行版本 %s，无法直接切换到 %s", runningVersion, version)
		}
		return nil
	}

	bin := filepath.Join(versionDir, "agent2api-server")
	if !isRegularFile(bin) {
		return fmt.Errorf("内核文件不存在: %s", bin)
	}
	logFile, err := os.OpenFile(b.logFilePath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("打开内核日志失败: %w", err)
	}

	cmd := exec.Command(bin)
	cmd.Dir = versionDir
	cmd.Env = backendEnv(os.Environ(), b.dataDir, filepath.Join(versionDir, "ui"), b.port)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		b.setLastError(fmt.Sprintf("启动 agent2api-server 失败: %v", err))
		return err
	}
	done := make(chan struct{})
	b.mu.Lock()
	b.cmd = cmd
	b.done = done
	b.version = version
	b.pid = cmd.Process.Pid
	b.startedAt = time.Now()
	b.stopping = false
	b.lastErr = ""
	b.mu.Unlock()
	_ = os.WriteFile(b.pidFilePath(), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644)
	if b.logger != nil {
		b.logger.Printf("agent2api-server 已启动 version=%s pid=%d port=%d", version, cmd.Process.Pid, b.port)
	}
	go b.wait(cmd, done, logFile)
	return nil
}

func (b *Backend) wait(cmd *exec.Cmd, done chan struct{}, logFile *os.File) {
	err := cmd.Wait()
	_ = logFile.Close()

	b.mu.Lock()
	if b.cmd == cmd {
		wasStopping := b.stopping
		b.cmd = nil
		b.done = nil
		b.version = ""
		b.pid = 0
		b.stopping = false
		if wasStopping {
			b.lastErr = ""
		} else if err != nil {
			b.lastErr = fmt.Sprintf("agent2api-server 异常退出: %v", err)
		} else {
			b.lastErr = "agent2api-server 已退出"
		}
	}
	b.mu.Unlock()
	removePIDFileIfMatches(b.pidFilePath(), cmd.Process.Pid)
	if b.logger != nil {
		if err != nil {
			b.logger.Printf("agent2api-server 已退出: %v", err)
		} else {
			b.logger.Printf("agent2api-server 已退出")
		}
	}
	close(done)
}

func removePIDFileIfMatches(path string, pid int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if strings.TrimSpace(string(data)) == strconv.Itoa(pid) {
		_ = os.Remove(path)
	}
}

func (b *Backend) setLastError(msg string) {
	b.mu.Lock()
	b.lastErr = msg
	b.mu.Unlock()
}

func (b *Backend) Stop(timeout time.Duration) error {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	return b.stopLocked(timeout)
}

// StopPID stops the backend only if the running process still has the given
// PID. It prevents a stale health-check failure from killing a newer backend.
func (b *Backend) StopPID(pid int, timeout time.Duration) error {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	b.mu.Lock()
	current := b.pid
	b.mu.Unlock()
	if pid <= 0 || current != pid {
		return nil
	}
	return b.stopLocked(timeout)
}

func portAvailable(port int) bool {
	if port <= 0 || port > 65535 {
		return false
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func (b *Backend) stopLocked(timeout time.Duration) error {
	b.mu.Lock()
	cmd := b.cmd
	done := b.done
	if cmd == nil {
		b.mu.Unlock()
		return nil
	}
	b.stopping = true
	pid := cmd.Process.Pid
	b.mu.Unlock()

	if b.logger != nil {
		b.logger.Printf("正在停止 agent2api-server pid=%d", pid)
	}
	signalProcessGroup(pid, syscall.SIGTERM)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		if b.logger != nil {
			b.logger.Printf("agent2api-server 未在 %s 内退出，发送 SIGKILL", timeout)
		}
		signalProcessGroup(pid, syscall.SIGKILL)
		select {
		case <-done:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("等待 agent2api-server 退出超时")
		}
	}
}

func signalProcessGroup(pid int, sig syscall.Signal) {
	if pid <= 1 {
		return
	}
	if err := syscall.Kill(-pid, sig); err != nil {
		_ = syscall.Kill(pid, sig)
	}
}

func (b *Backend) WaitHealthy(ctx context.Context, version string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
	}
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", b.port)
	last := ""
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if !b.IsRunning() {
			if msg := b.LastError(); msg != "" {
				return errors.New(msg)
			}
			return errors.New("agent2api-server 未在运行")
		}
		if b.Version() != "" && b.Version() != version {
			return fmt.Errorf("当前运行版本为 %s，期望 %s", b.Version(), version)
		}
		reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, healthURL, nil)
		if err == nil {
			resp, reqErr := client.Do(req)
			if reqErr == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					cancel()
					return nil
				}
				last = fmt.Sprintf("健康检查返回 HTTP %d", resp.StatusCode)
			} else {
				last = reqErr.Error()
			}
		}
		cancel()
		time.Sleep(500 * time.Millisecond)
	}
	if last == "" {
		last = "等待健康检查超时"
	}
	return fmt.Errorf("内核健康检查失败: %s", last)
}

func backendEnv(base []string, dataDir, uiDir string, port int) []string {
	overrides := map[string]string{
		"AGENT2API_PROXY_HOME":     dataDir,
		"AGENT2API_UI_DIR":         uiDir,
		"AGENT2API_HOST":           "0.0.0.0",
		"AGENT2API_PROXY_PORT":     strconv.Itoa(port),
		"AGENT2API_SELF_UPDATE":    "0",
		"AGENT2API_SYSTEMD_UPDATE": "0",
		"AGENT2API_WINDOWS_UPDATE": "0",
	}
	prefixes := make([]string, 0, len(overrides))
	for k := range overrides {
		prefixes = append(prefixes, k+"=")
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		skip := false
		for _, p := range prefixes {
			if strings.HasPrefix(kv, p) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

func (b *Backend) CleanupStale() {
	pidPath := b.pidFilePath()
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		_ = os.Remove(pidPath)
		return
	}
	if !isOurBackendPID(pid, b.launcherDir) {
		_ = os.Remove(pidPath)
		return
	}
	if b.logger != nil {
		b.logger.Printf("发现残留的 agent2api-server pid=%d，正在清理", pid)
	}
	signalProcessGroup(pid, syscall.SIGTERM)
	for i := 0; i < 20; i++ {
		if syscall.Kill(pid, 0) != nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		signalProcessGroup(pid, syscall.SIGKILL)
	}
	_ = os.Remove(pidPath)
}

func isOurBackendPID(pid int, launcherDir string) bool {
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err == nil {
		text := strings.ReplaceAll(string(cmdline), "\x00", " ")
		return strings.Contains(text, filepath.Join(launcherDir, "runtime", "versions"))
	}
	// Non-Linux development environments: do not risk killing an unrelated PID.
	return false
}
