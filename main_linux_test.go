package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLinuxInitConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := runLinux(path, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Fatalf("密钥文件权限为 %o，期望 0600", mode)
	}
	if err := os.WriteFile(path, []byte("[broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runLinux(path, false); err == nil {
		t.Fatal("无效配置应阻止启动")
	}
}

// 用独立子进程接收真实信号，避免给测试进程或日常运行的代理发信号。
func TestLinuxService(t *testing.T) {
	if os.Getenv("TINYPROXYAPI_TEST_CHILD") == "1" {
		if err := runLinux("test.toml", false); err != nil {
			t.Fatal(err)
		}
		return
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "test.toml")
	writeConfig := func(key string) {
		t.Helper()
		data := fmt.Sprintf("allowed_keys = [%q]\n[server]\naddr = \"127.0.0.1:0\"\n[models]\ntest = \"example\"\n", key)
		if err := os.WriteFile(path+".tmp", []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("first")

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLinuxService$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TINYPROXYAPI_TEST_CHILD=1", "TINYPROXYAPI_HOME="+dir)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	logDir := filepath.Join(dir, ".tinyproxyapi", "logs")
	waitLog := func(pattern string) string {
		t.Helper()
		re := regexp.MustCompile(pattern)
		for {
			data, _ := os.ReadFile(filepath.Join(logDir, "tinyproxyapi.log"))
			if match := re.FindString(string(data)); match != "" {
				return match
			}
			select {
			case <-ctx.Done():
				t.Fatalf("等待 %q 超时，日志：%s", pattern, data)
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	addr := waitLog(`127\.0\.0\.1:[0-9]+`)
	check := func(key string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/v1/models", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || (want == 200 && !strings.Contains(string(body), "test")) {
			t.Fatalf("请求失败：%s %s %v", resp.Status, body, err)
		}
	}
	check("first", 200)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitLog("config reloaded successfully")
	writeConfig("second")
	waitLog("(?s)config reloaded successfully.*config reloaded successfully")
	check("first", 401)
	check("second", 200)
	if err := os.WriteFile(path, []byte("[broken"), 0600); err != nil {
		t.Fatal(err)
	}
	waitLog("failed to reload config")
	check("second", 200)

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(logDir, "requests.log")); !os.IsNotExist(err) {
		t.Fatal("默认不应记录请求正文")
	}
}
