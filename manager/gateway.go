package main

// fnOS unified-gateway adapter.
//
// Sub-path proxying, HTML/JS/Cookie rewriting and the browser bridge script
// are adapted from the approach used by sushazhi/fnos-agent2api's fngateway
// (MIT License, Copyright (c) 2026 yukihana), which verified the upstream
// Agent2API panel behavior behind the fnOS unified gateway.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	gatewayBackendPrefix = "/app/agent2apiopt"
	gatewayManagerPrefix = gatewayBackendPrefix + "/manager"
	gatewayBackendSocket = "agent2api.sock"
	gatewayManagerSocket = "manager.sock"
)

// gatewayPrefix is a public mount path such as "/app/agent2apiopt".
type gatewayPrefix struct {
	Path string
}

func newGatewayPrefix(p string) gatewayPrefix {
	return gatewayPrefix{Path: strings.TrimRight(strings.TrimSpace(p), "/")}
}

func hasPathPrefix(value, prefix string) bool {
	return value == prefix || strings.HasPrefix(value, prefix+"/")
}

// strip removes the mount path (idempotently) and returns an internal path
// beginning with "/".
func (p gatewayPrefix) strip(value string) (string, bool) {
	ok := false
	for {
		if value == p.Path {
			return "/", true
		}
		if strings.HasPrefix(value, p.Path+"/") {
			value = value[len(p.Path):]
			ok = true
			continue
		}
		break
	}
	if value == "" {
		value = "/"
	}
	return value, ok
}

var (
	htmlAttrRe     = regexp.MustCompile(`(?i)\b(src|href|action|poster)\s*=\s*(["'])([^"']*)`)
	schemeRe       = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.\-]*:`)
	cookiePathRe   = regexp.MustCompile(`(?i)\bpath\s*=\s*(/[^;,]*)`)
	manifestLinkRe = regexp.MustCompile(`(?i)<link[^>]*rel\s*=\s*["']manifest["'][^>]*>`)
	jsHTMLAttrRe   = regexp.MustCompile(`(?i)([\s"'(])(src|href|action|poster)(\s*=\s*\\?["'])(/[^/"'][^"']*)`)
	// Matches direct assignments as well as simple expressions such as
	// `location.href = cond ? "login.html" : "/login"`, and template literals.
	navigationLiteralRe = regexp.MustCompile(
		`((?:(?:window|top|self|parent)\s*\.\s*)?location\s*\.\s*(?:href\s*=\s*|(?:assign|replace)\s*\(\s*))` +
			`([^;{}\n]*?)(["'\x60])(/(?:[^/"'\x60\r\n\\][^"'\x60\r\n\\]*)?)(["'\x60])`)
)

func (p gatewayPrefix) shouldRewrite(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "#") || strings.HasPrefix(v, "?") {
		return false
	}
	if strings.HasPrefix(v, "//") || schemeRe.MatchString(v) {
		return false
	}
	rel := strings.TrimPrefix(v, "./")
	return !hasPathPrefix(rel, p.Path)
}

func (p gatewayPrefix) rewriteHTML(body []byte) []byte {
	if p.Path == "" {
		return body
	}
	s := htmlAttrRe.ReplaceAllStringFunc(string(body), func(m string) string {
		sub := htmlAttrRe.FindStringSubmatch(m)
		if len(sub) != 4 {
			return m
		}
		attr, quote, val := sub[1], sub[2], sub[3]
		if !p.shouldRewrite(val) {
			return m
		}
		clean := path.Clean("/" + strings.TrimPrefix(strings.TrimSpace(val), "./"))
		return attr + "=" + quote + p.Path + clean
	})
	s = manifestLinkRe.ReplaceAllStringFunc(s, func(m string) string {
		if strings.Contains(strings.ToLower(m), "crossorigin") {
			return m
		}
		return strings.TrimSuffix(m, ">") + ` crossorigin="use-credentials">`
	})
	return []byte(p.rewriteScriptHTMLAttrs(s))
}

// rewriteScriptHTMLAttrs handles markup embedded in JavaScript strings, e.g.
// document.write('<script src="/i18n/foo.js">').
func (p gatewayPrefix) rewriteScriptHTMLAttrs(s string) string {
	if p.Path == "" || !strings.Contains(s, "/") {
		return s
	}
	comments := jsCommentSpans(s)
	spans := jsHTMLAttrRe.FindAllStringSubmatchIndex(s, -1)
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, ix := range spans {
		if inAnySpan(comments, ix[0]) {
			continue
		}
		val := s[ix[8]:ix[9]]
		if hasPathPrefix(val, p.Path) {
			continue
		}
		b.WriteString(s[last:ix[0]])
		b.WriteString(s[ix[2]:ix[3]])
		b.WriteString(s[ix[4]:ix[5]])
		b.WriteString(s[ix[6]:ix[7]])
		b.WriteString(p.Path)
		b.WriteString(val)
		last = ix[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// jsCommentSpans performs a minimal string-aware scan so "https://" inside a
// JS string does not look like a line comment.
func jsCommentSpans(s string) [][2]int {
	var spans [][2]int
	var prevSig byte
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			if end := strings.Index(s[i+2:], "*/"); end >= 0 {
				next := i + 2 + end + 2
				spans = append(spans, [2]int{i, next})
				i = next
			} else {
				spans = append(spans, [2]int{i, len(s)})
				i = len(s)
			}
			continue
		case c == '/' && i+1 < len(s) && s[i+1] == '/':
			if end := strings.IndexByte(s[i:], '\n'); end >= 0 {
				spans = append(spans, [2]int{i, i + end})
				i += end
			} else {
				spans = append(spans, [2]int{i, len(s)})
				i = len(s)
			}
			continue
		case c == '"' || c == '\'' || c == '`':
			quote := c
			i++
			for i < len(s) {
				if s[i] == '\\' {
					i += 2
					continue
				}
				if s[i] == quote {
					i++
					break
				}
				i++
			}
			prevSig = quote
			continue
		case c == '/' && regexMayStart(prevSig):
			i++
			inClass := false
			closed := false
			for i < len(s) {
				ch := s[i]
				if ch == '\\' {
					i += 2
					continue
				}
				if ch == '[' {
					inClass = true
				} else if ch == ']' {
					inClass = false
				} else if ch == '/' && !inClass {
					i++
					closed = true
					break
				} else if ch == '\n' {
					break
				}
				i++
			}
			if closed {
				prevSig = '/'
			} else {
				prevSig = c
			}
			continue
		default:
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				prevSig = c
			}
			i++
		}
	}
	return spans
}

func regexMayStart(prevSig byte) bool {
	switch prevSig {
	case 0, '(', ',', '=', ':', '[', '!', '&', '|', '?', '{', '}', ';', '+', '-', '*', '%', '<', '>', '~', '^':
		return true
	}
	return false
}

func inAnySpan(spans [][2]int, pos int) bool {
	for _, sp := range spans {
		if pos >= sp[0] && pos < sp[1] {
			return true
		}
	}
	return false
}

func (p gatewayPrefix) rewriteNavigationLiterals(body []byte) []byte {
	if p.Path == "" {
		return body
	}
	out := navigationLiteralRe.ReplaceAllFunc(body, func(m []byte) []byte {
		sub := navigationLiteralRe.FindSubmatch(m)
		if len(sub) != 6 {
			return m
		}
		val := string(sub[4])
		if hasPathPrefix(val, p.Path) {
			return m
		}
		return []byte(string(sub[1]) + string(sub[2]) + string(sub[3]) + p.Path + val + string(sub[5]))
	})
	// Upstream login/OAuth code also builds navigation targets in helper
	// functions (postLoginTarget/startUrl) instead of assigning a literal
	// directly to location.href. Rewrite the few safe, unambiguous literals so
	// they stay under the gateway prefix instead of jumping to the fnOS root.
	s := string(out)
	for _, pair := range [][2]string{
		{`'/?from=login'`, `'` + p.Path + `/?from=login'`},
		{`"/?from=login"`, `"` + p.Path + `/?from=login"`},
		{"`/?from=login`", "`" + p.Path + "/?from=login`"},
		{`'/m?from=login'`, `'` + p.Path + `/m?from=login'`},
		{`"/m?from=login"`, `"` + p.Path + `/m?from=login"`},
		{"`/m?from=login`", "`" + p.Path + "/m?from=login`"},
		{`'/index.html'`, `'` + p.Path + `/index.html'`},
		{`"/index.html"`, `"` + p.Path + `/index.html"`},
		{`'/login'`, `'` + p.Path + `/login'`},
		{`"/login"`, `"` + p.Path + `/login"`},
		{`'/api/panel/oauth/start?provider='`, `'` + p.Path + `/api/panel/oauth/start?provider='`},
		{`"/api/panel/oauth/start?provider="`, `"` + p.Path + `/api/panel/oauth/start?provider="`},
	} {
		s = strings.ReplaceAll(s, pair[0], pair[1])
	}
	// Guard against running twice over an already-prefixed literal.
	s = strings.ReplaceAll(s, p.Path+p.Path, p.Path)
	return []byte(s)
}

func (p gatewayPrefix) baseTag() string {
	if p.Path == "" {
		return ""
	}
	return `<base href="` + p.Path + `/">`
}

func injectHead(body []byte, snippet string) []byte {
	if snippet == "" {
		return body
	}
	s := string(body)
	if idx := strings.Index(strings.ToLower(s), "<head>"); idx >= 0 {
		at := idx + len("<head>")
		return []byte(s[:at] + snippet + s[at:])
	}
	return []byte(snippet + s)
}

func (p gatewayPrefix) rewriteLocation(loc string) string {
	if loc == "" || !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") {
		return loc
	}
	if hasPathPrefix(loc, p.Path) {
		return loc
	}
	return p.Path + loc
}

func (p gatewayPrefix) rewriteCookie(v string) string {
	return cookiePathRe.ReplaceAllStringFunc(v, func(m string) string {
		sub := cookiePathRe.FindStringSubmatch(m)
		if len(sub) != 2 {
			return m
		}
		val := strings.TrimSpace(sub[1])
		if hasPathPrefix(val, p.Path) {
			return "Path=" + val
		}
		if val == "/" {
			return "Path=" + p.Path + "/"
		}
		return "Path=" + p.Path + val
	})
}

func isManifestType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return ct == "application/manifest+json" || ct == "application/manifest"
}

func isJavaScriptType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return ct == "text/javascript" || ct == "application/javascript" || ct == "application/x-javascript"
}

const maxManifestRewriteBytes = 1 << 20

func (p gatewayPrefix) rewriteManifest(body []byte) []byte {
	if p.Path == "" || len(body) > maxManifestRewriteBytes {
		return body
	}
	var doc any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return body
	}
	root, ok := doc.(map[string]any)
	if !ok {
		return body
	}
	changed := false
	fix := func(v any) (any, bool) {
		s, ok := v.(string)
		if !ok {
			return v, false
		}
		trimmed := strings.TrimSpace(s)
		if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") || hasPathPrefix(trimmed, p.Path) {
			return v, false
		}
		rest, tail := trimmed, ""
		if i := strings.IndexAny(rest, "?#"); i >= 0 {
			rest, tail = rest[:i], rest[i:]
		}
		clean := path.Clean("/" + strings.TrimPrefix(rest, "/"))
		if clean == "/" {
			return p.Path + "/" + tail, true
		}
		return p.Path + clean + tail, true
	}
	setKey := func(m map[string]any, key string) {
		if v, ok := fix(m[key]); ok {
			m[key] = v
			changed = true
		}
	}
	for _, k := range []string{"start_url", "scope", "id"} {
		setKey(root, k)
	}
	for _, k := range []string{"icons", "screenshots"} {
		if arr, ok := root[k].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					setKey(m, "src")
				}
			}
		}
	}
	if shortcuts, ok := root["shortcuts"].([]any); ok {
		for _, item := range shortcuts {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			setKey(m, "url")
			if arr, ok := m["icons"].([]any); ok {
				for _, ic := range arr {
					if im, ok := ic.(map[string]any); ok {
						setKey(im, "src")
					}
				}
			}
		}
	}
	if !changed {
		return body
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return body
	}
	return buf.Bytes()
}

type gatewayProxyOptions struct {
	Prefix       gatewayPrefix
	InternalAddr string
	Timeout      time.Duration
	RewriteHTML  bool
	Bridge       func() string
	Prepare      func(*http.Request)
}

func newGatewayProxy(opt gatewayProxyOptions) (http.Handler, error) {
	if strings.TrimSpace(opt.InternalAddr) == "" {
		return nil, errors.New("gateway: 内部服务地址为空")
	}
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	target := &url.URL{Scheme: "http", Host: opt.InternalAddr}
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.FlushInterval = -1
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("gateway proxy error %s %s: %v", r.Method, r.URL.Path, err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8">`+
			`<title>Agent2API 服务不可达</title>`+
			`<body style="font-family:system-ui;padding:40px;background:#0f1115;color:#e6e6e6">`+
			`<h2>Agent2API 服务暂时不可达</h2>`+
			`<p>内核可能仍在首次下载、启动或更新中，请稍候刷新；若持续出现，请打开 Agent2APIOpt 管理页查看状态，或在飞牛应用中心重启应用。</p>`+
			`<pre style="color:#888">`+htmlEscape(err.Error())+`</pre></body>`)
	}
	rp.Transport = &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		MaxIdleConns:          64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
		ResponseHeaderTimeout: timeout,
	}
	origDirector := rp.Director
	rp.Director = func(req *http.Request) {
		origDirector(req)
		if opt.Prefix.Path != "" {
			internal, _ := opt.Prefix.strip(req.URL.Path)
			if !strings.HasPrefix(internal, "/") {
				internal = "/" + internal
			}
			req.URL.Path = internal
			if req.URL.RawPath != "" {
				rawInternal, _ := opt.Prefix.strip(req.URL.RawPath)
				if !strings.HasPrefix(rawInternal, "/") {
					rawInternal = "/" + rawInternal
				}
				req.URL.RawPath = rawInternal
			}
		}
		req.Header.Del("Accept-Encoding")
		req.Header.Del("If-None-Match")
		req.Header.Del("If-Modified-Since")
		req.Header.Del("X-Forwarded-Host")
		req.Header.Del("X-Forwarded-Proto")
		req.Header.Set("X-Forwarded-Prefix", opt.Prefix.Path)
		if opt.Prepare != nil {
			opt.Prepare(req)
		}
	}
	rp.ModifyResponse = func(resp *http.Response) error {
		if !opt.RewriteHTML {
			tuneGatewaySSE(resp)
			return nil
		}
		if loc := resp.Header.Get("Location"); loc != "" {
			resp.Header.Set("Location", opt.Prefix.rewriteLocation(loc))
		}
		if cookies, ok := resp.Header["Set-Cookie"]; ok {
			for i, c := range cookies {
				cookies[i] = opt.Prefix.rewriteCookie(c)
			}
		}
		if tuneGatewaySSE(resp) {
			return nil
		}
		ct := resp.Header.Get("Content-Type")
		switch {
		case strings.HasPrefix(strings.ToLower(ct), "text/html"):
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				return err
			}
			body = opt.Prefix.rewriteHTML(body)
			body = opt.Prefix.rewriteNavigationLiterals(body)
			snippet := opt.Prefix.baseTag()
			if opt.Bridge != nil {
				snippet += opt.Bridge()
			}
			body = injectHead(body, snippet)
			resp.Body = io.NopCloser(bytes.NewReader(body))
			resp.ContentLength = int64(len(body))
			resp.Header.Set("Content-Length", fmt.Sprint(len(body)))
			resp.Header.Set("Cache-Control", "no-store")
			resp.Header.Del("Content-Security-Policy")
			resp.Header.Del("Content-Security-Policy-Report-Only")
		case isManifestType(ct):
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				return err
			}
			fixed := opt.Prefix.rewriteManifest(body)
			if !bytes.Equal(fixed, body) {
				resp.Body = io.NopCloser(bytes.NewReader(fixed))
				resp.ContentLength = int64(len(fixed))
				resp.Header.Set("Content-Length", fmt.Sprint(len(fixed)))
				resp.Header.Set("Cache-Control", "no-store")
			} else {
				resp.Body = io.NopCloser(bytes.NewReader(body))
			}
		case isJavaScriptType(ct):
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				return err
			}
			fixed := opt.Prefix.rewriteNavigationLiterals(body)
			if !bytes.Equal(fixed, body) {
				resp.Body = io.NopCloser(bytes.NewReader(fixed))
				resp.ContentLength = int64(len(fixed))
				resp.Header.Set("Content-Length", fmt.Sprint(len(fixed)))
				resp.Header.Set("Cache-Control", "no-store")
			} else {
				resp.Body = io.NopCloser(bytes.NewReader(body))
			}
		}
		if isServiceWorkerRequest(resp.Request) {
			if resp.Header.Get("Service-Worker-Allowed") == "" {
				resp.Header.Set("Service-Worker-Allowed", opt.Prefix.Path+"/")
			}
		}
		return nil
	}
	return rp, nil
}

func tuneGatewaySSE(resp *http.Response) bool {
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return false
	}
	resp.Header.Set("Cache-Control", "no-cache, no-transform")
	resp.Header.Set("X-Accel-Buffering", "no")
	resp.Header.Del("Content-Length")
	return true
}

func isServiceWorkerRequest(req *http.Request) bool {
	if req == nil || req.URL == nil {
		return false
	}
	p := req.URL.Path
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	return p == "sw.js"
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// gatewayUserID extracts the user id injected by the fnOS unified gateway.
func gatewayUserID(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get("X-Trim-Userid"))
}

func gatewayIsAdmin(r *http.Request) bool {
	if gatewayUserID(r) == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("X-Trim-Isadmin"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func writeGatewayDenied(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8">`+
		`<title>`+htmlEscape(title)+`</title>`+
		`<body style="font-family:system-ui;padding:40px;background:#0f1115;color:#e6e6e6">`+
		`<h2>`+htmlEscape(title)+`</h2><p>`+htmlEscape(detail)+`</p></body>`)
}

// newGatewayDispatcher routes both declared gateway prefixes on either unix
// socket. fnOS routes by the longest matching gatewayPrefix; handling both
// prefixes in one dispatcher keeps the two sockets robust regardless of how
// the gateway chooses its target socket.
func newGatewayDispatcher(managerAddr, backendAddr string) (http.Handler, error) {
	managerProxy, err := newGatewayProxy(gatewayProxyOptions{
		Prefix:       newGatewayPrefix(gatewayManagerPrefix),
		InternalAddr: managerAddr,
		RewriteHTML:  true,
	})
	if err != nil {
		return nil, err
	}
	backendProxy, err := newGatewayProxy(gatewayProxyOptions{
		Prefix:       newGatewayPrefix(gatewayBackendPrefix),
		InternalAddr: backendAddr,
		RewriteHTML:  true,
		Bridge: func() string {
			return gatewayBridgeScript(newGatewayPrefix(gatewayBackendPrefix))
		},
	})
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case hasPathPrefix(r.URL.Path, gatewayManagerPrefix):
			if !gatewayIsAdmin(r) {
				writeGatewayDenied(w, http.StatusForbidden, "仅飞牛管理员可访问 Agent2APIOpt 管理页", "请使用飞牛管理员账号登录后从桌面入口打开。")
				return
			}
			managerProxy.ServeHTTP(w, r)
		case hasPathPrefix(r.URL.Path, gatewayBackendPrefix):
			if gatewayUserID(r) == "" {
				writeGatewayDenied(w, http.StatusUnauthorized, "需要飞牛登录会话", "请先登录飞牛 fnOS，再从桌面入口打开 Agent2API。")
				return
			}
			backendProxy.ServeHTTP(w, r)
		default:
			writeGatewayDenied(w, http.StatusNotFound, "未找到应用网关路径", "请通过飞牛桌面入口访问 Agent2API 或 Agent2APIOpt 管理页。")
		}
	}), nil
}

func listenGatewayUnix(socketPath string) (net.Listener, error) {
	if fi, err := os.Lstat(socketPath); err == nil {
		if fi.IsDir() {
			return nil, fmt.Errorf("网关 Socket 路径是目录: %s", socketPath)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, fmt.Errorf("清理旧 Socket %s 失败: %w", socketPath, err)
		}
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("监听 Unix Socket %s 失败: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("设置 Socket 权限失败: %w", err)
	}
	return ln, nil
}

// StartGateway opens the two unix sockets declared in ui/config. The manager
// process owns them for its whole lifetime.
func (a *App) StartGateway() error {
	if strings.TrimSpace(a.appDir) == "" {
		return errors.New("gateway: appDir 为空")
	}
	dispatcher, err := newGatewayDispatcher(
		net.JoinHostPort("127.0.0.1", fmt.Sprint(a.managerPort)),
		net.JoinHostPort("127.0.0.1", fmt.Sprint(a.backendPort)),
	)
	if err != nil {
		return err
	}
	sockets := []string{
		filepath.Join(a.appDir, gatewayBackendSocket),
		filepath.Join(a.appDir, gatewayManagerSocket),
	}
	a.gatewayMu.Lock()
	defer a.gatewayMu.Unlock()
	for _, sock := range sockets {
		ln, err := listenGatewayUnix(sock)
		if err != nil {
			a.stopGatewayLocked()
			return err
		}
		srv := &http.Server{
			Handler:           dispatcher,
			ReadHeaderTimeout: 30 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		a.gatewaySockets = append(a.gatewaySockets, sock)
		a.gatewayServers = append(a.gatewayServers, srv)
		go func(s *http.Server, l net.Listener, p string) {
			if err := s.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				a.logf("统一网关 Socket 服务退出 (%s): %v", p, err)
			}
		}(srv, ln, sock)
		a.logf("统一网关入口就绪: unix:%s → %s / %s", sock, gatewayBackendPrefix, gatewayManagerPrefix)
	}
	return nil
}

func (a *App) stopGatewayLocked() {
	for _, srv := range a.gatewayServers {
		_ = srv.Close()
	}
	for _, sock := range a.gatewaySockets {
		_ = os.Remove(sock)
	}
	a.gatewayServers = nil
	a.gatewaySockets = nil
}

func (a *App) StopGateway() {
	a.gatewayMu.Lock()
	defer a.gatewayMu.Unlock()
	a.stopGatewayLocked()
}
