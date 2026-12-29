package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"
)

const (
	cdnFeedURL     = "https://cdn.agent2api.dev/agent2api/feeds/updates/releases.json"
	apiFeedURL     = "https://agent2api.dev/api/updates/releases.json"
	githubFeedURL  = "https://api.github.com/repos/aimod-cc/Agent2API/releases?per_page=50"
	githubFeedURL2 = "https://api.github.com/repos/Agent2Builder/agent2api-releases/releases?per_page=50"
	maxFeedBytes   = 16 * 1024 * 1024
)

var feedURLs = []string{cdnFeedURL, apiFeedURL, githubFeedURL, githubFeedURL2}

type Asset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
}

type Release struct {
	TagName     string  `json:"tag_name"`
	Name        string  `json:"name"`
	HTMLURL     string  `json:"html_url"`
	Body        string  `json:"body"`
	PublishedAt string  `json:"published_at"`
	Prerelease  bool    `json:"prerelease"`
	Draft       bool    `json:"draft"`
	Assets      []Asset `json:"assets"`

	Version     Version `json:"-"`
	VersionText string  `json:"-"`
}

type feedEnvelope struct {
	Releases []Release `json:"releases"`
}

func fetchReleases(ctx context.Context, proxy string) ([]Release, error) {
	client, err := newHTTPClient(proxy, 35*time.Second)
	if err != nil {
		return nil, err
	}
	var errs []string
	for _, feedURL := range feedURLs {
		releases, err := fetchReleasesFrom(ctx, client, feedURL)
		if err == nil && len(releases) > 0 {
			return releases, nil
		}
		if err == nil {
			err = errors.New("更新源没有返回可用版本")
		}
		errs = append(errs, fmt.Sprintf("%s: %v", feedURL, err))
	}
	return nil, fmt.Errorf("所有更新源均不可用: %s", strings.Join(errs, " | "))
}

func fetchReleasesFrom(ctx context.Context, client *http.Client, feedURL string) ([]Release, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFeedBytes {
		return nil, errors.New("更新源响应过大")
	}
	return parseReleases(data)
}

func parseReleases(data []byte) ([]Release, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, errors.New("更新源响应为空")
	}
	var releases []Release
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal([]byte(trimmed), &releases); err != nil {
			return nil, fmt.Errorf("解析 Release 列表失败: %w", err)
		}
	case '{':
		var env feedEnvelope
		if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
			return nil, fmt.Errorf("解析 Release feed 失败: %w", err)
		}
		releases = env.Releases
	default:
		return nil, errors.New("更新源返回的不是 JSON")
	}

	out := make([]Release, 0, len(releases))
	for _, r := range releases {
		if r.Draft {
			continue
		}
		v, err := ParseVersion(r.TagName)
		if err != nil {
			continue
		}
		r.Version = v
		r.VersionText = v.String()
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, errors.New("没有任何有效版本")
	}
	return out, nil
}

func selectRelease(releases []Release, channel string) (*Release, error) {
	var best *Release
	for i := range releases {
		r := &releases[i]
		if r.Draft {
			continue
		}
		if channel != "beta" && (r.Prerelease || r.Version.IsPrerelease()) {
			continue
		}
		// Skip tags that have no installable Linux server archive for this
		// architecture (upstream sometimes creates tags without assets).
		if _, err := selectServerAsset(r); err != nil {
			continue
		}
		if best == nil || CompareVersions(r.Version, best.Version) > 0 {
			best = r
		}
	}
	if best == nil {
		return nil, fmt.Errorf("%s 通道没有可用版本", channel)
	}
	copied := *best
	return &copied, nil
}

func findReleaseByVersion(releases []Release, versionText string) (*Release, error) {
	want, err := ParseVersion(versionText)
	if err != nil {
		return nil, err
	}
	for i := range releases {
		r := &releases[i]
		if r.Draft {
			continue
		}
		if CompareVersions(r.Version, want) == 0 {
			copied := *r
			return &copied, nil
		}
	}
	return nil, fmt.Errorf("更新源中未找到版本 %s", want.String())
}

func serverAssetName() (string, error) {
	switch runtime.GOARCH {
	case "amd64":
		return "agent2api-server-linux-amd64.tar.gz", nil
	case "arm64":
		return "agent2api-server-linux-arm64.tar.gz", nil
	default:
		return "", fmt.Errorf("不支持当前架构: %s", runtime.GOARCH)
	}
}

func selectServerAsset(r *Release) (*Asset, error) {
	name, err := serverAssetName()
	if err != nil {
		return nil, err
	}
	for i := range r.Assets {
		a := &r.Assets[i]
		if a.Name == name {
			if strings.TrimSpace(a.BrowserDownloadURL) == "" {
				return nil, fmt.Errorf("版本 %s 的 %s 缺少下载地址", r.VersionText, name)
			}
			copied := *a
			return &copied, nil
		}
	}
	return nil, fmt.Errorf("版本 %s 没有适用于当前架构的更新包 %s", r.VersionText, name)
}

func selectChecksumAsset(r *Release, serverAssetName string) *Asset {
	name := serverAssetName + ".sha256"
	for i := range r.Assets {
		a := &r.Assets[i]
		if a.Name == name && strings.TrimSpace(a.BrowserDownloadURL) != "" {
			copied := *a
			return &copied
		}
	}
	return nil
}
