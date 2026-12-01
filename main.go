package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"cfdata/data"
	"cfdata/internal/config"
	"cfdata/internal/server"
)

//go:embed web/index.html
var webFS embed.FS

func main() {
	var (
		flagPort      int
		flagHost      string
		flagDataDir   string
		flagNoBrowser bool
	)

	flag.IntVar(&flagPort, "port", 8080, "本地 Web 控制台起始端口 (被占用自动顺延)")
	flag.StringVar(&flagHost, "listen", "127.0.0.1", "监听地址 (默认仅本机回环保护配置隐私)")
	flag.StringVar(&flagDataDir, "data-dir", "", "数据与配置目录 (默认为程序所在目录下的 data 文件夹)")
	flag.BoolVar(&flagNoBrowser, "no-browser", false, "启动后不自动打开浏览器")
	flag.Parse()

	if flagDataDir == "" {
		if exe, err := os.Executable(); err == nil {
			flagDataDir = filepath.Join(filepath.Dir(exe), "data")
		} else {
			flagDataDir = "data"
		}
	}

	if err := data.EnsureLocalFiles(flagDataDir); err != nil {
		fmt.Printf("[!] 初始化内置资源文件警告: %v\n", err)
	}

	cfgMgr, err := config.NewManager(flagDataDir)
	if err != nil {
		showFatalError("CFdata-web 启动失败", fmt.Sprintf("加载配置失败: %v", err))
		os.Exit(1)
	}

	srv := server.New(webFS, flagDataDir, cfgMgr)

	// 自动探测可用端口
	var listener net.Listener
	actualPort := flagPort
	for offset := 0; offset < 20; offset++ {
		tryPort := flagPort + offset
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", flagHost, tryPort))
		if err == nil {
			listener = ln
			actualPort = tryPort
			break
		}
	}
	if listener == nil {
		showFatalError("CFdata-web 启动失败", fmt.Sprintf("无法监听端口 %d~%d，请检查端口占用后重试。", flagPort, flagPort+19))
		os.Exit(1)
	}

	displayHost := flagHost
	if displayHost == "0.0.0.0" || displayHost == "" {
		displayHost = "127.0.0.1"
	}
	urlStr := fmt.Sprintf("http://%s:%d", displayHost, actualPort)

	fmt.Println("==================================================")
	fmt.Println("    ⚡ CFdata-Web · Cloudflare 本地优选控制台     ")
	fmt.Println("==================================================")
	fmt.Printf("[*] 控制台地址: %s\n", urlStr)
	fmt.Printf("[*] 数据目录:   %s\n", flagDataDir)
	fmt.Println("[*] 按 Ctrl+C 退出程序")

	if !flagNoBrowser {
		go func() {
			time.Sleep(300 * time.Millisecond)
			openBrowser(urlStr)
		}()
	}

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	serveErrCh := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- err
			stop()
			return
		}
		serveErrCh <- nil
	}()

	runTrayOrWait(ctx, urlStr, flagDataDir, func() {
		fmt.Println("\n[*] 正在关闭服务...")
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutCtx)
	})

	if err := <-serveErrCh; err != nil {
		showFatalError("CFdata-web 异常退出", err.Error())
		os.Exit(1)
	}
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}
