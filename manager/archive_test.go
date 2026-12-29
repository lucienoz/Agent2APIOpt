package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

type tarEntry struct {
	name string
	typ  byte
	body string
	link string
}

func makeTarGz(t *testing.T, entries []tarEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Linkname: e.link}
		if e.typ == tar.TypeDir {
			h.Mode = 0o755
		} else if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExtractServerArchiveAllowsOnlyKernelFiles(t *testing.T) {
	archive := makeTarGz(t, []tarEntry{
		{name: "agent2api-server", typ: tar.TypeReg, body: "#!/bin/sh\necho hi\n"},
		{name: "ui/", typ: tar.TypeDir},
		{name: "ui/index.html", typ: tar.TypeReg, body: "<html></html>"},
		{name: "ui/assets/app.js", typ: tar.TypeReg, body: "console.log(1)"},
		{name: "install.sh", typ: tar.TypeReg, body: "should not be extracted"},
		{name: "agent2api.service", typ: tar.TypeReg, body: "ignored"},
	})
	dest := t.TempDir()
	if err := extractServerArchive(archive, dest); err != nil {
		t.Fatal(err)
	}
	if !isRegularFile(filepath.Join(dest, "agent2api-server")) {
		t.Fatal("server missing")
	}
	if _, err := os.Stat(filepath.Join(dest, "install.sh")); !os.IsNotExist(err) {
		t.Fatalf("install.sh should not exist, err=%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "ui/index.html")); err != nil || string(data) != "<html></html>" {
		t.Fatalf("ui/index.html: %v %q", err, data)
	}
	info, err := os.Stat(filepath.Join(dest, "agent2api-server"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("server not executable: %v", info.Mode())
	}
}

func TestExtractServerArchiveRejectsUnsafeEntries(t *testing.T) {
	base := []tarEntry{
		{name: "agent2api-server", typ: tar.TypeReg, body: "bin"},
		{name: "ui/index.html", typ: tar.TypeReg, body: "html"},
	}
	cases := map[string][]tarEntry{
		"traversal": append(append([]tarEntry{}, base...), tarEntry{name: "../evil", typ: tar.TypeReg, body: "x"}),
		"absolute":  append(append([]tarEntry{}, base...), tarEntry{name: "/tmp/evil", typ: tar.TypeReg, body: "x"}),
		"symlink":   append(append([]tarEntry{}, base...), tarEntry{name: "ui/link", typ: tar.TypeSymlink, link: "/etc/passwd"}),
		"hardlink":  append(append([]tarEntry{}, base...), tarEntry{name: "ui/link", typ: tar.TypeLink, link: "agent2api-server"}),
		"no-server": {{name: "ui/index.html", typ: tar.TypeReg, body: "html"}},
		"no-ui":     {{name: "agent2api-server", typ: tar.TypeReg, body: "bin"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			archive := makeTarGz(t, entries)
			if err := extractServerArchive(archive, t.TempDir()); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}
