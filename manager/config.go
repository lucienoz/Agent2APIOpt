package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
)

type Config struct {
	Channel                  string `json:"channel"`
	CheckIntervalHours       int    `json:"check_interval_hours"`
	InitialCheckDelaySeconds int    `json:"initial_check_delay_seconds"`
	Proxy                    string `json:"proxy"`
	KeepVersions             int    `json:"keep_versions"`
	AutoInstallOnEmpty       bool   `json:"auto_install_on_empty"`
}

func defaultConfig() Config {
	return Config{
		Channel:                  "stable",
		CheckIntervalHours:       6,
		InitialCheckDelaySeconds: 120,
		Proxy:                    "",
		KeepVersions:             3,
		AutoInstallOnEmpty:       true,
	}
}

func (c Config) normalized() Config {
	c.Proxy = strings.TrimSpace(c.Proxy)
	if c.Channel == "" {
		c.Channel = "stable"
	}
	if c.CheckIntervalHours == 0 {
		c.CheckIntervalHours = 6
	}
	if c.InitialCheckDelaySeconds == 0 {
		c.InitialCheckDelaySeconds = 120
	}
	if c.KeepVersions == 0 {
		c.KeepVersions = 3
	}
	return c
}

func (c Config) validate() error {
	if c.Channel != "stable" && c.Channel != "beta" {
		return errors.New("更新通道只能是 stable 或 beta")
	}
	if c.CheckIntervalHours < 1 || c.CheckIntervalHours > 168 {
		return errors.New("检查间隔必须在 1 到 168 小时之间")
	}
	if c.InitialCheckDelaySeconds < 0 || c.InitialCheckDelaySeconds > 3600 {
		return errors.New("首次检查延迟必须在 0 到 3600 秒之间")
	}
	if c.KeepVersions < 2 || c.KeepVersions > 10 {
		return errors.New("保留版本数必须在 2 到 10 之间")
	}
	c.Proxy = strings.TrimSpace(c.Proxy)
	if c.Proxy != "" {
		u, err := url.Parse(c.Proxy)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("代理地址无效: %q", c.Proxy)
		}
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return fmt.Errorf("不支持的代理协议: %s", u.Scheme)
		}
	}
	return nil
}

func loadConfig(path string) (Config, error) {
	cfg := defaultConfig()
	_, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := readJSONFile(path, &cfg); err != nil {
		return defaultConfig(), fmt.Errorf("读取配置失败: %w", err)
	}
	cfg = cfg.normalized()
	if err := cfg.validate(); err != nil {
		return defaultConfig(), err
	}
	return cfg, nil
}

func saveConfig(path string, cfg Config) error {
	cfg = cfg.normalized()
	if err := cfg.validate(); err != nil {
		return err
	}
	return atomicWriteJSON(path, cfg)
}
