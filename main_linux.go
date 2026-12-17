package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/requestlog"
)

// Linux 前台运行，由终端或 systemd 收集日志，无需图形会话。
type console struct{}

func (console) AppendText(text string) { fmt.Fprint(os.Stderr, text) }
func (console) SetMaxLines(int)        {}

func main() {
	path := flag.String("config", "config.toml", "配置文件路径（相对于当前工作目录）")
	record := flag.Bool("request-log", false, "记录完整入站请求（含密钥和正文），仅用于临时调试")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}

	if err := runLinux(*path, *record); err != nil {
		log.Fatal(err)
	}
}

func runLinux(path string, record bool) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	created, err := config.EnsureConfigFile(path, defaultConfigTemplate)
	if err != nil {
		return fmt.Errorf("无法初始化配置 %s: %w", path, err)
	}
	if created {
		log.Printf("已生成 %s，请设置 allowed_keys、上游 api_key 和模型后重新启动", path)
		return nil
	}

	cfg, err := config.LoadConfig(path)
	if err != nil {
		return fmt.Errorf("配置加载失败 %s: %w", path, err)
	}
	if cfg.Server.Addr == "" {
		return fmt.Errorf("%s 缺少 [server].addr", path)
	}

	ln, err := listenOrError(cfg.Server.Addr)
	if err != nil {
		return err
	}
	defer ln.Close()

	sink := newLogSink(console{}, cfg.Log)
	defer sink.Close()
	defer log.SetOutput(os.Stderr)

	reqPath, pathErr := requestlog.DefaultPath()
	rec := requestlog.New(reqPath, func(err error) { log.Printf("请求日志失败: %v", err) })
	defer rec.Close()
	if record {
		if pathErr != nil {
			return pathErr
		}
		if err := rec.SetEnabled(true); err != nil {
			return err
		}
		log.Printf("警告：正在记录完整请求（含密钥和正文）到 %s", reqPath)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Handler: newProxy(path, cfg, sink, rec)}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	log.Printf("server listening on %s (config: %s)", ln.Addr(), path)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// 让现有请求有机会完成，再次收到中断信号时允许直接退出。
		stop()
		log.Print("正在停止服务，等待现有请求完成")
		timeout, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(timeout); err != nil {
			_ = srv.Close()
			return fmt.Errorf("等待请求结束失败: %w", err)
		}
		return nil
	}
}
