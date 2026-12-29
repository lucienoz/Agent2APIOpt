package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

const userAgent = "Agent2APIOpt/1.0 (+https://github.com/aimod-cc/Agent2API)"

func newHTTPClient(proxy string, timeout time.Duration) (*http.Client, error) {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil {
			return nil, fmt.Errorf("代理地址无效: %w", err)
		}
		tr.Proxy = http.ProxyURL(u)
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("重定向次数过多")
			}
			if !allowedAssetURL(req.URL.String()) {
				return fmt.Errorf("请求被重定向到不可信地址: %s", req.URL.Host)
			}
			return nil
		},
	}, nil
}
