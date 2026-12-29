package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestHelperProcess is re-executed as the fake agent2api-server binary.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	behavior := os.Getenv("FAKE_A2A_BEHAVIOR")
	if behavior == "exit" {
		fmt.Fprintln(os.Stderr, "fake agent2api-server exiting immediately")
		os.Exit(1)
	}
	port := os.Getenv("AGENT2API_PROXY_PORT")
	if port == "" {
		os.Exit(2)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if behavior == "unhealthy" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	ln, err := net.Listen("tcp", ":"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake agent2api-server listen failed:", err)
		os.Exit(1)
	}
	_ = http.Serve(ln, mux)
	os.Exit(0)
}

type fakeVersion struct {
	tag         string
	prerelease  bool
	behavior    string
	badDigest   bool
	wrongSize   bool
	archiveOnce []byte
	digestHex   string
	size        int64
	summary     string
}

type fakeUpstream struct {
	t        *testing.T
	mu       sync.Mutex
	versions []*fakeVersion
	srv      *httptest.Server
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	u := &fakeUpstream{t: t}
	u.srv = httptest.NewServer(http.HandlerFunc(u.handle))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *fakeUpstream) add(tag string, prerelease bool, behavior string) {
	u.t.Helper()
	archive := buildFakeServerArchive(u.t, behavior)
	sum := sha256.Sum256(archive)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.versions = append(u.versions, &fakeVersion{
		tag:         tag,
		prerelease:  prerelease,
		behavior:    behavior,
		archiveOnce: archive,
		digestHex:   hex.EncodeToString(sum[:]),
		size:        int64(len(archive)),
		summary:     "fake release " + tag,
	})
}

func (u *fakeUpstream) latest() *fakeVersion {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.versions) == 0 {
		return nil
	}
	return u.versions[len(u.versions)-1]
}

func (u *fakeUpstream) handle(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case r.URL.Path == "/releases.json":
		releases := make([]map[string]any, 0, len(u.versions))
		for i := len(u.versions) - 1; i >= 0; i-- {
			v := u.versions[i]
			assetName, err := serverAssetName()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			digest := "sha256:" + v.digestHex
			if v.badDigest {
				digest = "sha256:" + strings.Repeat("0", 64)
			}
			size := v.size
			if v.wrongSize {
				size = v.size + 1
			}
			releases = append(releases, map[string]any{
				"tag_name":     v.tag,
				"name":         v.tag,
				"body":         v.summary,
				"html_url":     "https://example.invalid/releases/" + v.tag,
				"published_at": "2026-12-01T00:00:00Z",
				"prerelease":   v.prerelease,
				"draft":        false,
				"assets": []map[string]any{
					{
						"name":                 assetName,
						"size":                 size,
						"browser_download_url": u.srv.URL + "/dl/" + v.tag + "/" + assetName,
						"digest":               digest,
					},
				},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": 1, "releases": releases})
	case strings.HasPrefix(r.URL.Path, "/dl/"):
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/dl/"), "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		for _, v := range u.versions {
			if v.tag == parts[0] {
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(v.archiveOnce)
				return
			}
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

func buildFakeServerArchive(t *testing.T, behavior string) []byte {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexport GO_WANT_HELPER_PROCESS=1\nexport FAKE_A2A_BEHAVIOR=%s\nexec %q -test.run='^TestHelperProcess$'\n", behavior, exe)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	addFile := func(name, body string, mode int64) {
		t.Helper()
		h := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(body))}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	addDir := func(name string) {
		t.Helper()
		h := &tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	addDir("ui/")
	addDir("ui/assets/")
	addFile("agent2api-server", script, 0o755)
	addFile("ui/index.html", "<html><body>fake agent2api UI</body></html>", 0o644)
	addFile("ui/assets/app.js", "console.log('fake ui');", 0o644)
	// These upstream files must not reach the version directory.
	addFile("install.sh", "#!/bin/sh\necho should-not-run\n", 0o755)
	addFile("agent2api.service", "[Service]\nExecStart=/opt/agent2api/agent2api-server\n", 0o644)
	addFile("agent2api.env.example", "AGENT2API_PROXY_PORT=3065\n", 0o644)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func newIntegrationApp(t *testing.T, upstream *fakeUpstream) *App {
	t.Helper()
	oldAllow := allowLoopbackHTTP
	oldFeeds := feedURLs
	allowLoopbackHTTP = true
	feedURLs = []string{upstream.srv.URL + "/releases.json"}
	t.Cleanup(func() {
		allowLoopbackHTTP = oldAllow
		feedURLs = oldFeeds
	})
	dataDir := t.TempDir()
	app, err := NewApp(t.TempDir(), dataDir, 3066, freePort(t), "test-shell")
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

func waitIdleAfterUpdate(t *testing.T, app *App, version string) {
	t.Helper()
	waitFor(t, 40*time.Second, "update "+version+" to finish", func() bool {
		st := app.status()
		return !st.Updating && st.LastUpdate != nil && st.LastUpdate.Version == version
	})
}

func TestBootstrapAndSuccessfulUpdate(t *testing.T) {
	up := newFakeUpstream(t)
	up.add("v1.0.0", false, "ok")
	app := newIntegrationApp(t, up)
	defer app.Shutdown()

	app.Start()
	waitFor(t, 30*time.Second, "bootstrap install 1.0.0", func() bool {
		st := app.status()
		return !st.Updating && st.CurrentVersion == "1.0.0" && st.BackendRunning && st.BackendVersion == "1.0.0"
	})
	st := app.status()
	if !st.BackendRunning || st.BackendPort == 3065 {
		t.Fatalf("unexpected backend state during test: %+v", st)
	}
	if st.UpdateAvailable {
		t.Fatalf("should not report update available right after installing latest: %+v", st)
	}

	// Create database files that the next update must back up.
	dbDir := app.dataDir
	dbName := filepath.Join(dbDir, "agent2api.db")
	walName := filepath.Join(dbDir, "agent2api.db-wal")
	if err := os.WriteFile(dbName, []byte("db-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(walName, []byte("wal-v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	up.add("v1.1.0", false, "ok")
	if err := app.CheckNow(app.ctx); err != nil {
		t.Fatal(err)
	}
	st = app.status()
	if st.LatestVersion != "1.1.0" || !st.UpdateAvailable {
		t.Fatalf("expected update available: %+v", st)
	}

	if err := app.StartUpdate(""); err != nil {
		t.Fatal(err)
	}
	waitIdleAfterUpdate(t, app, "1.1.0")

	st = app.status()
	if st.CurrentVersion != "1.1.0" || !st.BackendRunning || st.BackendVersion != "1.1.0" {
		t.Fatalf("update did not activate 1.1.0: %+v", st)
	}
	if st.UpdateAvailable {
		t.Fatalf("update should not remain available after update: %+v", st)
	}
	lu := st.LastUpdate
	if lu == nil || lu.Status != "success" || lu.FromVersion != "1.0.0" || lu.RolledBack {
		t.Fatalf("unexpected update record: %+v", lu)
	}
	if lu.BackupDir == "" {
		t.Fatalf("expected database backup directory")
	}
	for name, want := range map[string]string{"agent2api.db": "db-v1", "agent2api.db-wal": "wal-v1"} {
		got, err := os.ReadFile(filepath.Join(lu.BackupDir, name))
		if err != nil || string(got) != want {
			t.Fatalf("backup %s = %q, err=%v", name, got, err)
		}
	}
	for _, name := range []string{"agent2api.db", "agent2api.db-wal"} {
		got, err := os.ReadFile(filepath.Join(dbDir, name))
		if err != nil || string(got) != map[string]string{"agent2api.db": "db-v1", "agent2api.db-wal": "wal-v1"}[name] {
			t.Fatalf("live db %s changed unexpectedly: %q err=%v", name, got, err)
		}
	}

	// Version directories contain only kernel files; upstream install scripts are ignored.
	for _, version := range []string{"1.0.0", "1.1.0"} {
		dir := filepath.Join(app.versionsDir, version)
		for _, rel := range []string{"agent2api-server", "ui/index.html", "ui/assets/app.js"} {
			if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
				t.Fatalf("version %s missing %s: %v", version, rel, err)
			}
		}
		for _, rel := range []string{"install.sh", "agent2api.service", "agent2api.env.example"} {
			if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
				t.Fatalf("version %s should not contain %s (err=%v)", version, rel, err)
			}
		}
	}
	target, err := os.Readlink(filepath.Join(app.runtimeDir, "current"))
	if err != nil || target != filepath.Join("versions", "1.1.0") {
		t.Fatalf("current symlink = %q err=%v", target, err)
	}
}

func TestFailedHealthRollsBackKernelButKeepsData(t *testing.T) {
	up := newFakeUpstream(t)
	up.add("v1.0.0", false, "ok")
	app := newIntegrationApp(t, up)
	defer app.Shutdown()

	app.Start()
	waitFor(t, 30*time.Second, "bootstrap install 1.0.0", func() bool {
		st := app.status()
		return !st.Updating && st.CurrentVersion == "1.0.0" && st.BackendRunning
	})

	dbName := filepath.Join(app.dataDir, "agent2api.db")
	if err := os.WriteFile(dbName, []byte("db-live-must-not-rollback"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The new kernel exits immediately, so startup/health check fails.
	up.add("v1.1.0", false, "exit")
	if err := app.CheckNow(app.ctx); err != nil {
		t.Fatal(err)
	}
	if err := app.StartUpdate(""); err != nil {
		t.Fatal(err)
	}
	waitIdleAfterUpdate(t, app, "1.1.0")

	st := app.status()
	lu := st.LastUpdate
	if lu == nil || lu.Status != "failed" || !lu.RolledBack {
		t.Fatalf("expected failed update with rollback: %+v", lu)
	}
	if st.CurrentVersion != "1.0.0" || !st.BackendRunning || st.BackendVersion != "1.0.0" {
		t.Fatalf("expected old kernel 1.0.0 running after rollback: %+v", st)
	}
	target, err := os.Readlink(filepath.Join(app.runtimeDir, "current"))
	if err != nil || target != filepath.Join("versions", "1.0.0") {
		t.Fatalf("current symlink after rollback = %q err=%v", target, err)
	}
	// Database must be backed up but never automatically restored.
	if lu.BackupDir == "" {
		t.Fatalf("expected backup dir for failed update")
	}
	got, err := os.ReadFile(dbName)
	if err != nil || string(got) != "db-live-must-not-rollback" {
		t.Fatalf("live db should not be rolled back: %q err=%v", got, err)
	}
	backupGot, err := os.ReadFile(filepath.Join(lu.BackupDir, "agent2api.db"))
	if err != nil || string(backupGot) != "db-live-must-not-rollback" {
		t.Fatalf("backup db mismatch: %q err=%v", backupGot, err)
	}
	// Both version directories remain for inspection.
	if !isRegularFile(filepath.Join(app.versionsDir, "1.1.0", "agent2api-server")) {
		t.Fatalf("new version directory should remain on disk after rollback")
	}
}

func TestChecksumMismatchIsRejected(t *testing.T) {
	up := newFakeUpstream(t)
	up.add("v1.0.0", false, "ok")
	up.latest().badDigest = true

	app := newIntegrationApp(t, up)
	defer app.Shutdown()
	app.Start()

	waitFor(t, 30*time.Second, "bootstrap checksum failure to finish", func() bool {
		st := app.status()
		return !st.Updating && st.LastUpdate != nil && st.LastUpdate.Version == "1.0.0"
	})
	st := app.status()
	if st.LastUpdate.Status != "failed" || !strings.Contains(st.LastUpdate.Error, "sha256") {
		t.Fatalf("expected sha256 failure: %+v", st.LastUpdate)
	}
	if st.CurrentVersion != "" || st.BackendRunning {
		t.Fatalf("no kernel should be installed after checksum failure: %+v", st)
	}
	entries, err := os.ReadDir(app.versionsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("versions dir should be empty after checksum failure, got %d entries", len(entries))
	}
}

func TestSizeMismatchIsRejected(t *testing.T) {
	up := newFakeUpstream(t)
	up.add("v1.0.0", false, "ok")
	up.latest().wrongSize = true

	app := newIntegrationApp(t, up)
	defer app.Shutdown()
	app.Start()

	waitFor(t, 30*time.Second, "bootstrap size failure to finish", func() bool {
		st := app.status()
		return !st.Updating && st.LastUpdate != nil && st.LastUpdate.Version == "1.0.0"
	})
	st := app.status()
	if st.LastUpdate.Status != "failed" || !strings.Contains(st.LastUpdate.Error, "大小不一致") {
		t.Fatalf("expected size failure: %+v", st.LastUpdate)
	}
	if st.CurrentVersion != "" || st.BackendRunning {
		t.Fatalf("no kernel should be installed after size failure: %+v", st)
	}
}

// TestExtractRealUpstreamArchive is opt-in: set REAL_A2A_ARCHIVE to a real
// agent2api-server-linux-*.tar.gz to verify the whitelist against upstream.
func TestExtractRealUpstreamArchive(t *testing.T) {
	archive := os.Getenv("REAL_A2A_ARCHIVE")
	if archive == "" {
		t.Skip("REAL_A2A_ARCHIVE not set")
	}
	dest := t.TempDir()
	if err := extractServerArchive(archive, dest); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"agent2api-server", "ui/index.html"} {
		if _, err := os.Stat(filepath.Join(dest, rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	for _, rel := range []string{"install.sh", "agent2api.service", "agent2api.env.example"} {
		if _, err := os.Stat(filepath.Join(dest, rel)); !os.IsNotExist(err) {
			t.Fatalf("%s should be skipped", rel)
		}
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("unexpected top-level entries in extracted dir: %v", names)
	}
}
