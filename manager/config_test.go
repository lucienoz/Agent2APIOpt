package main

import (
	"path/filepath"
	"testing"
)

func TestConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Channel != "stable" || cfg.CheckIntervalHours != 6 || cfg.KeepVersions != 3 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	cfg.Channel = "beta"
	cfg.Proxy = "http://127.0.0.1:7890"
	cfg.CheckIntervalHours = 12
	if err := saveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Channel != "beta" || got.Proxy != cfg.Proxy || got.CheckIntervalHours != 12 {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestConfigValidation(t *testing.T) {
	bad := []Config{
		{Channel: "nightly", CheckIntervalHours: 6, KeepVersions: 3},
		{Channel: "stable", CheckIntervalHours: 0, KeepVersions: 3},
		{Channel: "stable", CheckIntervalHours: 200, KeepVersions: 3},
		{Channel: "stable", CheckIntervalHours: 6, KeepVersions: 1},
		{Channel: "stable", CheckIntervalHours: 6, KeepVersions: 3, Proxy: "ftp://example.com"},
		{Channel: "stable", CheckIntervalHours: 6, KeepVersions: 3, Proxy: "not a url"},
	}
	for _, cfg := range bad {
		if err := cfg.validate(); err == nil {
			t.Errorf("config should be invalid: %+v", cfg)
		}
	}
}
