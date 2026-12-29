package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const maxInstallerBytes = 256 * 1024 * 1024

// Tests use httptest servers on loopback. Production keeps this false.
var allowLoopbackHTTP = false

func allowedAssetURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" && allowLoopbackHTTP {
		ip := net.ParseIP(host)
		if host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return true
		}
	}
	if u.Scheme != "https" {
		return false
	}
	switch host {
	case "cdn.agent2api.dev", "agent2api.dev", "api.github.com", "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return strings.HasSuffix(host, ".githubusercontent.com")
}

func parseSHA256Digest(digest string) (string, error) {
	digest = strings.TrimSpace(digest)
	parts := strings.SplitN(digest, ":", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "sha256") {
		return "", errors.New("不支持的摘要格式")
	}
	h := strings.ToLower(strings.TrimSpace(parts[1]))
	if !isHexSHA256(h) {
		return "", errors.New("sha256 摘要格式无效")
	}
	return h, nil
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func resolveChecksum(ctx context.Context, client *http.Client, release *Release, asset *Asset) (string, error) {
	if strings.TrimSpace(asset.Digest) != "" {
		h, err := parseSHA256Digest(asset.Digest)
		if err == nil {
			return h, nil
		}
	}
	checksumAsset := selectChecksumAsset(release, asset.Name)
	if checksumAsset == nil {
		return "", fmt.Errorf("版本 %s 的 %s 缺少 sha256 校验值", release.VersionText, asset.Name)
	}
	if !allowedAssetURL(checksumAsset.BrowserDownloadURL) {
		return "", fmt.Errorf("校验文件下载地址不可信: %s", checksumAsset.BrowserDownloadURL)
	}
	data, _, err := downloadToMemory(ctx, client, checksumAsset.BrowserDownloadURL, 64*1024)
	if err != nil {
		return "", fmt.Errorf("下载 sha256 校验文件失败: %w", err)
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return "", errors.New("sha256 校验文件为空")
	}
	h := strings.ToLower(fields[0])
	if !isHexSHA256(h) {
		return "", errors.New("sha256 校验文件内容无效")
	}
	return h, nil
}

func downloadToMemory(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) ([]byte, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(data)) > maxBytes {
		return nil, 0, errors.New("响应内容过大")
	}
	return data, int64(len(data)), nil
}

func downloadToFile(ctx context.Context, client *http.Client, rawURL, dst string, maxBytes int64) (string, int64, error) {
	if !allowedAssetURL(rawURL) {
		return "", 0, fmt.Errorf("下载地址不可信: %s", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", 0, fmt.Errorf("下载失败 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if resp.ContentLength > maxBytes {
		return "", 0, fmt.Errorf("安装包过大: %d 字节", resp.ContentLength)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", 0, err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	success := false
	defer func() {
		_ = f.Close()
		if !success {
			_ = os.Remove(dst)
		}
	}()

	h := sha256.New()
	w := io.MultiWriter(f, h)
	written, copyErr := io.Copy(w, io.LimitReader(resp.Body, maxBytes+1))
	if copyErr != nil {
		return "", 0, copyErr
	}
	if written > maxBytes {
		return "", 0, fmt.Errorf("安装包超过大小上限 %d", maxBytes)
	}
	if err := f.Sync(); err != nil {
		return "", 0, err
	}
	if err := f.Close(); err != nil {
		return "", 0, err
	}
	success = true
	return hex.EncodeToString(h.Sum(nil)), written, nil
}
