package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	maxArchiveBytes   = 512 * 1024 * 1024
	maxArchiveEntries = 5000
	maxArchiveFile    = 256 * 1024 * 1024
)

// extractServerArchive unpacks only agent2api-server and ui/** into destDir.
// It rejects links, special files, traversal paths and oversized payloads.
func extractServerArchive(archivePath, destDir string) error {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("安装包不是有效的 gzip 文件: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	entries := 0
	var total int64
	hasServer := false
	hasUI := false

	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("读取安装包失败: %w", err)
		}
		entries++
		if entries > maxArchiveEntries {
			return errors.New("安装包条目数过多")
		}

		name, isDir, err := normalizeArchiveName(h.Name, h.Typeflag)
		if err != nil {
			return err
		}
		if name == "" {
			continue
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeRegA, tar.TypeDir:
		default:
			return fmt.Errorf("安装包包含不允许的条目类型: %s (type %d)", h.Name, h.Typeflag)
		}

		allowed := name == "agent2api-server" || name == "ui" || strings.HasPrefix(name, "ui/")
		if !allowed {
			// The upstream tarball also carries install.sh and systemd files.
			// They are deliberately ignored for the fnOS deployment.
			continue
		}
		if name == "agent2api-server" && isDir {
			return errors.New("安装包中的 agent2api-server 不是文件")
		}
		if name == "ui" && !isDir {
			return errors.New("安装包中的 ui 不是目录")
		}

		dst := filepath.Join(destDir, filepath.FromSlash(name))
		rel, err := filepath.Rel(destDir, dst)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("安装包路径越界: %s", h.Name)
		}

		if isDir {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			continue
		}

		if h.Size < 0 || h.Size > maxArchiveFile {
			return fmt.Errorf("安装包文件过大: %s", h.Name)
		}
		total += h.Size
		if total > maxArchiveBytes {
			return errors.New("安装包解压总大小超过上限")
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if name == "agent2api-server" {
			mode = 0o755
			hasServer = true
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(tr, maxArchiveFile+1))
		closeErr := out.Close()
		if copyErr != nil {
			return fmt.Errorf("解压 %s 失败: %w", h.Name, copyErr)
		}
		if n != h.Size {
			return fmt.Errorf("解压 %s 大小不一致", h.Name)
		}
		if closeErr != nil {
			return closeErr
		}
		if name == "ui/index.html" {
			hasUI = true
		}
	}

	if !hasServer {
		return errors.New("安装包缺少 agent2api-server")
	}
	if !hasUI {
		return errors.New("安装包缺少 ui/ 目录")
	}
	info, err := os.Stat(filepath.Join(destDir, "agent2api-server"))
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("agent2api-server 不是普通文件")
	}
	return nil
}

func normalizeArchiveName(raw string, typeflag byte) (string, bool, error) {
	if strings.ContainsRune(raw, '\\') || strings.ContainsRune(raw, '\x00') {
		return "", false, fmt.Errorf("安装包包含非法路径: %q", raw)
	}
	isDir := typeflag == tar.TypeDir
	name := raw
	if isDir || strings.HasSuffix(name, "/") {
		isDir = true
		name = strings.TrimRight(name, "/")
	}
	name = strings.TrimPrefix(name, "./")
	if name == "" || name == "." {
		return "", isDir, nil
	}
	if strings.HasPrefix(name, "/") || path.IsAbs(name) {
		return "", false, fmt.Errorf("安装包包含绝对路径: %q", raw)
	}
	cleaned := path.Clean(name)
	if cleaned != name {
		return "", false, fmt.Errorf("安装包包含非规范路径: %q", raw)
	}
	for _, part := range strings.Split(cleaned, "/") {
		if part == ".." || part == "" {
			return "", false, fmt.Errorf("安装包路径越界: %q", raw)
		}
	}
	return cleaned, isDir, nil
}
