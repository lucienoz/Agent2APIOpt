package main

import "testing"

func TestParseAndSelectReleases(t *testing.T) {
	assetName, err := serverAssetName()
	if err != nil {
		t.Fatal(err)
	}
	asset := `{"name":"` + assetName + `","size":123,"browser_download_url":"https://cdn.agent2api.dev/a.tar.gz","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`
	data := []byte(`{
		"schemaVersion": 1,
		"releases": [
			{"tag_name":"v3.7.6","prerelease":false,"body":"old","assets":[]},
			{"tag_name":"v3.7.7","prerelease":false,"body":"stable","assets":[` + asset + `]},
			{"tag_name":"v3.8.0-beta.2","prerelease":true,"body":"beta","assets":[` + asset + `]},
			{"tag_name":"v3.9.0","prerelease":true,"body":"draft","draft":true,"assets":[` + asset + `]},
			{"tag_name":"not-a-version","assets":[]}
		]
	}`)
	releases, err := parseReleases(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 3 {
		t.Fatalf("got %d releases", len(releases))
	}
	stable, err := selectRelease(releases, "stable")
	if err != nil {
		t.Fatal(err)
	}
	if stable.VersionText != "3.7.7" {
		t.Fatalf("stable = %s", stable.VersionText)
	}
	beta, err := selectRelease(releases, "beta")
	if err != nil {
		t.Fatal(err)
	}
	if beta.VersionText != "3.8.0-beta.2" {
		t.Fatalf("beta = %s", beta.VersionText)
	}
	found, err := findReleaseByVersion(releases, "v3.7.7")
	if err != nil || found.VersionText != "3.7.7" {
		t.Fatalf("find release: %v %+v", err, found)
	}
}

func TestSelectReleaseSkipsReleasesWithoutAsset(t *testing.T) {
	assetName, err := serverAssetName()
	if err != nil {
		t.Fatal(err)
	}
	releases := []Release{
		{
			TagName: "v3.7.7", Version: mustVersion(t, "v3.7.7"), VersionText: "3.7.7",
			Assets: []Asset{{Name: assetName, BrowserDownloadURL: "https://cdn.agent2api.dev/a.tar.gz"}},
		},
		{
			TagName: "v3.7.8", Version: mustVersion(t, "v3.7.8"), VersionText: "3.7.8",
			Assets: []Asset{{Name: "some-other-asset.zip", BrowserDownloadURL: "https://cdn.agent2api.dev/b.zip"}},
		},
	}
	selected, err := selectRelease(releases, "stable")
	if err != nil {
		t.Fatal(err)
	}
	if selected.VersionText != "3.7.7" {
		t.Fatalf("expected fallback to release with installable asset, got %s", selected.VersionText)
	}
}

func TestParseGitHubReleaseArray(t *testing.T) {
	data := []byte(`[{"tag_name":"v3.7.7","prerelease":false,"assets":[]},{"tag_name":"v3.8.0-beta.1","prerelease":true,"assets":[]}]`)
	releases, err := parseReleases(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 2 {
		t.Fatalf("got %d", len(releases))
	}
}

func TestSelectServerAsset(t *testing.T) {
	name, err := serverAssetName()
	if err != nil {
		t.Fatal(err)
	}
	r := &Release{
		VersionText: "3.7.7",
		Assets: []Asset{
			{Name: name, BrowserDownloadURL: "https://example.invalid/a.tar.gz"},
			{Name: name + ".sha256", BrowserDownloadURL: "https://example.invalid/a.sha256"},
		},
	}
	a, err := selectServerAsset(r)
	if err != nil || a.Name != name {
		t.Fatalf("asset: %v %+v", err, a)
	}
	c := selectChecksumAsset(r, name)
	if c == nil || c.Name != name+".sha256" {
		t.Fatalf("checksum asset: %+v", c)
	}
}

func TestShouldUpdateNoDowngrade(t *testing.T) {
	cases := []struct {
		current, latest string
		want            bool
	}{
		{"", "3.7.7", true},
		{"3.7.6", "3.7.7", true},
		{"3.7.7", "3.7.7", false},
		{"3.8.0-beta.2", "3.7.7", false}, // switching beta -> stable must not downgrade
		{"3.7.7", "3.8.0-beta.1", true},
		{"3.8.0-beta.1", "3.8.0-beta.2", true},
		{"3.8.0-beta.10", "3.8.0-beta.2", false},
		{"3.7.7", "3.8.0", true},
		{"3.8.0", "3.8.0-beta.1", false},
	}
	for _, tc := range cases {
		if got := shouldUpdate(tc.current, tc.latest); got != tc.want {
			t.Errorf("shouldUpdate(%q, %q) = %v, want %v", tc.current, tc.latest, got, tc.want)
		}
	}
}

func TestSelectReleaseChannelBehavior(t *testing.T) {
	assetName, err := serverAssetName()
	if err != nil {
		t.Fatal(err)
	}
	assets := []Asset{{Name: assetName, BrowserDownloadURL: "https://cdn.agent2api.dev/a.tar.gz"}}
	releases := []Release{
		{TagName: "v3.7.7", Version: mustVersion(t, "v3.7.7"), VersionText: "3.7.7", Assets: assets},
		{TagName: "v3.8.0-beta.2", Prerelease: true, Version: mustVersion(t, "v3.8.0-beta.2"), VersionText: "3.8.0-beta.2", Assets: assets},
		{TagName: "v3.9.0", Version: mustVersion(t, "v3.9.0"), VersionText: "3.9.0", Assets: assets},
	}
	stable, err := selectRelease(releases, "stable")
	if err != nil || stable.VersionText != "3.9.0" {
		t.Fatalf("stable: %v %+v", err, stable)
	}
	beta, err := selectRelease(releases, "beta")
	if err != nil || beta.VersionText != "3.9.0" {
		t.Fatalf("beta should prefer newer stable over older beta: %v %+v", err, beta)
	}
	onlyBeta := []Release{
		{TagName: "v3.7.7", Version: mustVersion(t, "v3.7.7"), VersionText: "3.7.7", Assets: assets},
		{TagName: "v3.8.0-beta.2", Prerelease: true, Version: mustVersion(t, "v3.8.0-beta.2"), VersionText: "3.8.0-beta.2", Assets: assets},
	}
	if r, err := selectRelease(onlyBeta, "stable"); err != nil || r.VersionText != "3.7.7" {
		t.Fatalf("stable should ignore prerelease: %v %+v", err, r)
	}
	if r, err := selectRelease(onlyBeta, "beta"); err != nil || r.VersionText != "3.8.0-beta.2" {
		t.Fatalf("beta should include prerelease: %v %+v", err, r)
	}
}

func mustVersion(t *testing.T, raw string) Version {
	t.Helper()
	v, err := ParseVersion(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestIsDatabaseFile(t *testing.T) {
	for _, name := range []string{"agent2api.db", "agent2api.db-wal", "agent2api.db-shm", "ads.db", "x.sqlite-wal"} {
		if !isDatabaseFile(name) {
			t.Errorf("%s should be treated as database file", name)
		}
	}
	for _, name := range []string{"config.json", "accounts.json", "backend.log", "launcher"} {
		if isDatabaseFile(name) {
			t.Errorf("%s should not be treated as database file", name)
		}
	}
}

func TestParseSHA256Digest(t *testing.T) {
	good := "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	h, err := parseSHA256Digest(good)
	if err != nil || h != good[7:] {
		t.Fatalf("digest: %v %s", err, h)
	}
	for _, bad := range []string{"", "sha256:abc", "md5:" + good[7:], "sha256:zzzz"} {
		if _, err := parseSHA256Digest(bad); err == nil {
			t.Errorf("digest %q should fail", bad)
		}
	}
}
