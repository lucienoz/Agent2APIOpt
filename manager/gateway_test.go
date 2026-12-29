package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGatewayPrefixStrip(t *testing.T) {
	p := newGatewayPrefix("/app/agent2apiopt")
	cases := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"/app/agent2apiopt", "/", true},
		{"/app/agent2apiopt/", "/", true},
		{"/app/agent2apiopt/api/session", "/api/session", true},
		{"/app/agent2apioptx/api", "/app/agent2apioptx/api", false},
		{"/other", "/other", false},
	}
	for _, c := range cases {
		got, ok := p.strip(c.in)
		if got != c.want || ok != c.wantOK {
			t.Errorf("strip(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.wantOK)
		}
	}
}

func TestGatewayRewriteHTMLAndScripts(t *testing.T) {
	p := newGatewayPrefix("/app/agent2apiopt")
	in := `<head>` +
		`<script src="islands/ui.js"></script>` +
		`<link href="./css/tokens.css" rel="stylesheet">` +
		`<link rel="manifest" href="manifest.webmanifest">` +
		`<img src="/app/agent2apiopt/keep.png">` +
		`<a href="//cdn.example.com/x">c</a>` +
		`<a href="https://other.example.com/y">d</a>` +
		`<script>document.write('<script src="/i18n/foo.js"><\/script>');</script>` +
		`</head>`
	got := string(p.rewriteHTML([]byte(in)))
	for _, want := range []string{
		`src="/app/agent2apiopt/islands/ui.js"`,
		`href="/app/agent2apiopt/css/tokens.css"`,
		`href="/app/agent2apiopt/manifest.webmanifest"`,
		`src="/app/agent2apiopt/keep.png"`,
		`href="//cdn.example.com/x"`,
		`href="https://other.example.com/y"`,
		`src="/app/agent2apiopt/i18n/foo.js"`,
		`crossorigin="use-credentials"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rewritten HTML missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "/app/agent2apiopt/app/agent2apiopt") {
		t.Errorf("duplicate prefix in HTML:\n%s", got)
	}

	js := `window.location.href = "/login"; location.replace('/m?x=1'); ` +
		`window.location.href="/"; if (x) location.href = e ? "login.html" : "/login"; ` +
		"window.location.href=`/api/panel/oauth/start?provider=${encodeURIComponent(p)}`;" +
		` // location.href='/comment'`
	jsGot := string(p.rewriteNavigationLiterals([]byte(js)))
	for _, want := range []string{
		`window.location.href = "/app/agent2apiopt/login"`,
		`location.replace('/app/agent2apiopt/m?x=1')`,
		`window.location.href="/app/agent2apiopt/"`,
		`location.href = e ? "login.html" : "/app/agent2apiopt/login"`,
		"window.location.href=`/app/agent2apiopt/api/panel/oauth/start?provider=${encodeURIComponent(p)}`",
	} {
		if !strings.Contains(jsGot, want) {
			t.Errorf("navigation rewrite missing %q:\n%s", want, jsGot)
		}
	}

	login := `if (next === '/m') return '/m?from=login'; return '/?from=login';` +
		`var startUrl = '/api/panel/oauth/start?provider=' + encodeURIComponent(provider);`
	loginGot := string(p.rewriteNavigationLiterals([]byte(login)))
	for _, want := range []string{
		`if (next === '/m') return '/app/agent2apiopt/m?from=login';`,
		`return '/app/agent2apiopt/?from=login';`,
		`var startUrl = '/app/agent2apiopt/api/panel/oauth/start?provider='`,
	} {
		if !strings.Contains(loginGot, want) {
			t.Errorf("login rewrite missing %q:\n%s", want, loginGot)
		}
	}
	// Idempotent when applied twice.
	if twice := string(p.rewriteNavigationLiterals([]byte(loginGot))); twice != loginGot {
		t.Errorf("navigation rewrite is not idempotent:\n%s", twice)
	}
}

func TestGatewayRewriteRedirectCookieManifest(t *testing.T) {
	p := newGatewayPrefix("/app/agent2apiopt")
	if got, want := p.rewriteLocation("/login"), "/app/agent2apiopt/login"; got != want {
		t.Fatalf("rewriteLocation = %q, want %q", got, want)
	}
	if got, want := p.rewriteLocation("https://example.com/x"), "https://example.com/x"; got != want {
		t.Fatalf("external Location changed: %q", got)
	}
	cases := map[string]string{
		"agent2api-panel=abc; Path=/; HttpOnly":             "agent2api-panel=abc; Path=/app/agent2apiopt/; HttpOnly",
		"agent2api-panel-rt=abc; Path=/api/panel; HttpOnly": "agent2api-panel-rt=abc; Path=/app/agent2apiopt/api/panel; HttpOnly",
		"a=b; Path=/app/agent2apiopt/x; HttpOnly":           "a=b; Path=/app/agent2apiopt/x; HttpOnly",
		"a=b; HttpOnly": "a=b; HttpOnly",
	}
	for in, want := range cases {
		if got := p.rewriteCookie(in); got != want {
			t.Errorf("rewriteCookie(%q) = %q, want %q", in, got, want)
		}
	}
	manifest := []byte(`{"start_url":"/","scope":"/","icons":[{"src":"/icon.png"}]}`)
	var doc map[string]any
	if err := json.Unmarshal(p.rewriteManifest(manifest), &doc); err != nil {
		t.Fatalf("rewritten manifest is not JSON: %v", err)
	}
	if doc["start_url"] != "/app/agent2apiopt/" || doc["scope"] != "/app/agent2apiopt/" {
		t.Fatalf("manifest paths not rewritten: %#v", doc)
	}
}

func TestGatewayBridgeNavigationGuard(t *testing.T) {
	s := gatewayBridgeScript(newGatewayPrefix("/app/agent2apiopt"))
	for _, want := range []string{
		`data-fn-gateway-bridge="1"`,
		`window.navigation`,
		`ev.preventDefault()`,
		`window.location.assign(P+p+u.search+u.hash)`,
		`x-api-key`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("bridge script missing %q", want)
		}
	}
}

func TestGatewayInjectHeadOrder(t *testing.T) {
	in := `<html><head><script>var apiKey='x';</script></head><body></body></html>`
	got := string(injectHead([]byte(in), `<base href="/app/agent2apiopt/">`))
	baseAt := strings.Index(got, "<base")
	scriptAt := strings.Index(got, "var apiKey")
	if baseAt < 0 || scriptAt < 0 || baseAt > scriptAt {
		t.Fatalf("base tag must be injected before page scripts: %s", got)
	}
}

func TestGatewayDispatcherAuthAndRewrite(t *testing.T) {
	var seenBackendPath, seenBackendQuery, seenBackendPrefix string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			seenBackendPath = r.URL.Path
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<html><head><script src="islands/ui.js"></script></head><body><a href="/login">login</a></body></html>`)
		case "/api/echo":
			seenBackendPath = r.URL.Path
			seenBackendQuery = r.URL.RawQuery
			seenBackendPrefix = r.Header.Get("X-Forwarded-Prefix")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "/redirect":
			w.Header().Set("Location", "/login")
			w.Header().Add("Set-Cookie", "agent2api-panel=abc; Path=/; HttpOnly")
			w.WriteHeader(http.StatusFound)
		case "/islands/ui.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `window.location.href = "/login";`)
		case "/manifest.webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json")
			_, _ = io.WriteString(w, `{"start_url":"/"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer backend.Close()

	var seenManagerPath string
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenManagerPath = r.URL.Path
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<html><head><link rel="stylesheet" href="style.css"></head><body>manager</body></html>`)
	}))
	defer manager.Close()

	h, err := newGatewayDispatcher(manager.URL[len("http://"):], backend.URL[len("http://"):])
	if err != nil {
		t.Fatal(err)
	}

	request := func(path string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://nas.local"+path, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	userHeaders := map[string]string{"X-Trim-Userid": "1000", "X-Trim-Isadmin": "false"}
	adminHeaders := map[string]string{"X-Trim-Userid": "1000", "X-Trim-Isadmin": "true"}

	if rec := request("/app/agent2apiopt/", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("backend without gateway user = %d, want 401", rec.Code)
	}
	rec := request("/app/agent2apiopt/", userHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("backend with gateway user = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<base href="/app/agent2apiopt/">`,
		`data-fn-gateway-bridge="1"`,
		`src="/app/agent2apiopt/islands/ui.js"`,
		`href="/app/agent2apiopt/login"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("backend gateway HTML missing %q:\n%s", want, body)
		}
	}

	if rec := request("/app/agent2apiopt/api/echo?x=1", userHeaders); rec.Code != http.StatusOK {
		t.Fatalf("api echo = %d", rec.Code)
	}
	if seenBackendPath != "/api/echo" || seenBackendQuery != "x=1" || seenBackendPrefix != "/app/agent2apiopt" {
		t.Fatalf("upstream saw path=%q query=%q prefix=%q", seenBackendPath, seenBackendQuery, seenBackendPrefix)
	}

	rec = request("/app/agent2apiopt/redirect", userHeaders)
	if rec.Code != http.StatusFound {
		t.Fatalf("redirect code = %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/app/agent2apiopt/login" {
		t.Fatalf("rewritten Location = %q", got)
	}
	if got := rec.Header().Get("Set-Cookie"); !strings.Contains(got, "Path=/app/agent2apiopt/") {
		t.Fatalf("rewritten cookie = %q", got)
	}

	rec = request("/app/agent2apiopt/islands/ui.js", userHeaders)
	if !strings.Contains(rec.Body.String(), `"/app/agent2apiopt/login"`) {
		t.Fatalf("JS navigation literal not rewritten: %s", rec.Body.String())
	}

	rec = request("/app/agent2apiopt/manifest.webmanifest", userHeaders)
	if !strings.Contains(rec.Body.String(), `"/app/agent2apiopt/"`) {
		t.Fatalf("manifest not rewritten: %s", rec.Body.String())
	}

	if rec := request("/app/agent2apiopt/manager", userHeaders); rec.Code != http.StatusForbidden {
		t.Fatalf("manager for non-admin = %d, want 403", rec.Code)
	}
	rec = request("/app/agent2apiopt/manager", adminHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("manager for admin = %d, body=%s", rec.Code, rec.Body.String())
	}
	if seenManagerPath != "/" {
		t.Fatalf("manager upstream path = %q, want /", seenManagerPath)
	}
	mb := rec.Body.String()
	if !strings.Contains(mb, `<base href="/app/agent2apiopt/manager/">`) || !strings.Contains(mb, `href="/app/agent2apiopt/manager/style.css"`) {
		t.Fatalf("manager gateway HTML not rewritten: %s", mb)
	}
	if rec := request("/app/agent2apiopt/manager/api/status", adminHeaders); rec.Code != http.StatusOK || seenManagerPath != "/api/status" {
		t.Fatalf("manager API path: code=%d upstream=%q", rec.Code, seenManagerPath)
	}
	if rec := request("/app/unknown", adminHeaders); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown gateway path = %d, want 404", rec.Code)
	}
}

func TestGatewayListenUnix(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "app.sock")
	ln, err := listenGatewayUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("%s is not a unix socket", sock)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o, want 600", fi.Mode().Perm())
	}
	_ = ln.Close()
	// A stale socket file must be cleaned up and rebound.
	ln2, err := listenGatewayUnix(sock)
	if err != nil {
		t.Fatalf("re-listen failed: %v", err)
	}
	_ = ln2.Close()
	_ = os.Remove(sock)
}
