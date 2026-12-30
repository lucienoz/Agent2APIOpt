package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

// managerVersion is the shell version; the build script overrides it with -X.
var managerVersion = "1.0.0"

func main() {
	var (
		appDir       = flag.String("app-dir", envOr("TRIM_APPDEST", "."), "fnOS application destination directory")
		dataDir      = flag.String("data-dir", envOr("TRIM_PKGVAR", ""), "fnOS application data directory")
		managerPort  = flag.Int("manager-port", 3066, "management UI listen port")
		backendPort  = flag.Int("backend-port", 3065, "agent2api-server listen port")
		bind         = flag.String("bind", "127.0.0.1", "management UI bind address")
		shellVersion = flag.String("shell-version", envOr("TRIM_APPVER", "dev"), "FPK shell version")
		showVersion  = flag.Bool("version", false, "print manager version and exit")
	)
	flag.Parse()
	if *showVersion {
		fmt.Printf("agent2api-manager %s\n", managerVersion)
		return
	}
	if *dataDir == "" {
		log.Fatal("--data-dir 或 TRIM_PKGVAR 不能为空")
	}

	app, err := NewApp(*appDir, *dataDir, *managerPort, *backendPort, *shellVersion)
	if err != nil {
		log.Fatalf("初始化失败: %v", err)
	}

	addr := net.JoinHostPort(*bind, strconv.Itoa(*managerPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		app.logf("监听管理端口 %s 失败: %v", addr, err)
		fmt.Fprintf(os.Stderr, "监听管理端口 %s 失败: %v\n", addr, err)
		os.Exit(1)
	}
	server := &http.Server{
		Addr:              addr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() {
		err := server.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()

	if err := app.StartGateway(); err != nil {
		app.logf("启动统一网关 Socket 失败: %v", err)
		fmt.Fprintf(os.Stderr, "启动统一网关 Socket 失败: %v\n", err)
		_ = server.Close()
		app.Shutdown()
		os.Exit(1)
	}

	app.Start()
	app.logf("agent2api-manager %s 已启动: shell=%s manager=%s backend=%d", managerVersion, *shellVersion, addr, *backendPort)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	select {
	case sig := <-sigCh:
		app.logf("收到信号 %s，准备退出", sig.String())
	case err := <-serveErr:
		if err != nil {
			app.logf("管理服务异常退出: %v", err)
			fmt.Fprintf(os.Stderr, "管理服务异常退出: %v\n", err)
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = server.Shutdown(shutdownCtx)
	cancel()
	app.StopGateway()
	app.Shutdown()
}
