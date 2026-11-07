// requestlog/requestlog_test.go
//
// 本包只管文件与请求内容，不认识 GUI。
package requestlog

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestDefaultPathUsesRequestsLogName 断言默认文件名与目录来源。
func TestDefaultPathUsesRequestsLogName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TINYPROXYAPI_HOME", home)
	got, err := DefaultPath()
	if err != nil {
		t.Fatalf("DefaultPath 返回错误: %v", err)
	}
	want := filepath.Join(home, ".tinyproxyapi", "logs", "requests.log")
	if got != want {
		t.Errorf("DefaultPath = %q, want %q", got, want)
	}
}

// TestBuildRecordExactFormat 锁定记录块的精确字节（Review Focus 6、7）。
func TestBuildRecordExactFormat(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?x=1", strings.NewReader(""))
	req.Host = "127.0.0.1:3178"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-xxx")

	body := []byte(`{"model":"gpt-4o-mini"}`)
	got := string(buildRecord(req, body, nil, time.Date(2026, 11, 7, 8, 40, 12, 123000000, time.Local)))

	want := "===== TinyProxyAPI request 2026-11-07 08:40:12.123 =====\r\n" +
		"POST /v1/chat/completions?x=1 HTTP/1.1\r\n" +
		"Host: 127.0.0.1:3178\r\n" +
		"Authorization: Bearer sk-xxx\r\n" +
		"Content-Type: application/json\r\n" +
		"\r\n" +
		"----- BODY (23 bytes) -----\r\n" +
		`{"model":"gpt-4o-mini"}` +
		"\r\n----- END BODY -----\r\n\r\n"
	if got != want {
		t.Errorf("buildRecord 输出与规格不符\n期望:\n%q\n实际:\n%q", want, got)
	}
}

// TestBuildRecordAddsContentLengthAndTransferEncoding 断言两个补全头（Review Focus 6）。
func TestBuildRecordAddsContentLengthAndTransferEncoding(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Host = "127.0.0.1:3178"
	req.ContentLength = 23
	req.TransferEncoding = []string{"chunked"}

	got := string(buildRecord(req, []byte("abc"), nil, time.Date(2026, 11, 7, 8, 40, 12, 0, time.Local)))
	if !strings.Contains(got, "Content-Length: 23\r\n") {
		t.Errorf("应补出 Content-Length 行，实际:\n%q", got)
	}
	if !strings.Contains(got, "Transfer-Encoding: chunked\r\n") {
		t.Errorf("应补出 Transfer-Encoding 行，实际:\n%q", got)
	}
	// 补全的头必须排在 Host 之后、其余请求头之前
	if strings.Index(got, "Host:") > strings.Index(got, "Content-Length:") {
		t.Errorf("Content-Length 应排在 Host 之后，实际:\n%q", got)
	}
	if strings.Index(got, "Transfer-Encoding:") < strings.Index(got, "Content-Length:") {
		t.Errorf("Transfer-Encoding 应排在 Content-Length 之后，实际:\n%q", got)
	}
}

// TestBuildRecordMarksBodyReadError 断言读包错误的标记行（Review Focus 1）。
func TestBuildRecordMarksBodyReadError(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Host = "127.0.0.1:3178"
	got := string(buildRecord(req, []byte("partial"), errors.New("boom"), time.Date(2026, 11, 7, 8, 40, 12, 0, time.Local)))
	if !strings.Contains(got, "X-TinyProxyAPI-Body-Read-Error: boom\r\n") {
		t.Errorf("应写出读取错误标记行，实际:\n%q", got)
	}
	if !strings.Contains(got, "----- BODY (7 bytes) -----\r\npartial\r\n") {
		t.Errorf("应原样写出已读到的部分字节，实际:\n%q", got)
	}
}

// TestBuildRecordKeepsRawBodyBytes 断言 Body 字节不被规范化（Review Focus 3）。
func TestBuildRecordKeepsRawBodyBytes(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Host = "h"
	raw := []byte("a\r\nb\n\xff\xfe") // 含 CRLF、LF 与非法 UTF-8
	got := buildRecord(req, raw, nil, time.Date(2026, 11, 7, 8, 40, 12, 0, time.Local))
	if !bytes.Contains(got, raw) {
		t.Errorf("Body 原始字节必须原样出现，实际:\n%q", got)
	}
	if !strings.Contains(string(got), "----- BODY (7 bytes) -----") {
		t.Errorf("字节数标记应等于原始长度，实际:\n%q", got)
	}
}

// TestBuildRecordKeepsMultiValueHeaders 断言多值头逐值保留、不合并（Review Focus 6）。
func TestBuildRecordKeepsMultiValueHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Host = "h"
	req.Header.Add("X-Trace", "first")
	req.Header.Add("X-Trace", "second")

	got := string(buildRecord(req, nil, nil, time.Date(2026, 11, 7, 8, 40, 12, 0, time.Local)))
	if !strings.Contains(got, "X-Trace: first\r\n") || !strings.Contains(got, "X-Trace: second\r\n") {
		t.Errorf("多值头的每个值都应单独成行，实际:\n%q", got)
	}
}

// TestRecordAppendsAcrossRecorders 断言追加语义与跨「重启」续写（Review Focus 4）。
func TestRecordAppendsAcrossRecorders(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")

	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true) 失败: %v", err)
	}
	if !rec.Enabled() {
		t.Fatal("开启后 Enabled 应为 true")
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader(""))
	req.Host = "h"
	if err := rec.record(req, nil, nil); err != nil {
		t.Fatalf("record 失败: %v", err)
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	// 第二次运行（新的 Recorder，同一个文件）必须继续追加，而不是覆盖
	rec2 := New(path, nil)
	if err := rec2.SetEnabled(true); err != nil {
		t.Fatalf("第二次 SetEnabled(true) 失败: %v", err)
	}
	if err := rec2.record(req, nil, nil); err != nil {
		t.Fatalf("第二次 record 失败: %v", err)
	}
	_ = rec2.Close()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取请求日志失败: %v", err)
	}
	if n := strings.Count(string(data), "===== TinyProxyAPI request "); n != 2 {
		t.Errorf("文件里应有两段记录，实际 %d 段:\n%s", n, data)
	}
}

// TestRecordSkippedWhenDisabled 断言关闭状态下不写文件（Review Focus 4）。
func TestRecordSkippedWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader(""))
	req.Host = "h"
	if err := rec.record(req, []byte("x"), nil); err != nil {
		t.Fatalf("关闭状态下 record 不应报错: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("关闭状态下不应创建文件")
	}
}

// TestSetEnabledFailureKeepsDisabled 断言打不开文件时状态不变（Review Focus 5）。
func TestSetEnabledFailureKeepsDisabled(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	rec := New(filepath.Join(blocker, "requests.log"), nil)
	if err := rec.SetEnabled(true); err == nil {
		t.Fatal("目录不可用时 SetEnabled(true) 应返回错误")
	}
	if rec.Enabled() {
		t.Error("打开失败后必须保持关闭状态")
	}
}

// TestSetEnabledEmptyPath 断言路径不可用时给出明确错误。
func TestSetEnabledEmptyPath(t *testing.T) {
	rec := New("", nil)
	if err := rec.SetEnabled(true); err == nil {
		t.Fatal("路径为空时 SetEnabled(true) 应返回错误")
	}
	if rec.Enabled() {
		t.Error("路径为空时必须保持关闭状态")
	}
}

// TestRecordReportsWriteError 断言写入失败被如实返回（Review Focus 5）。
func TestRecordReportsWriteError(t *testing.T) {
	rec := New("x", nil)
	rec.writer = &failingWriter{err: errors.New("disk full")}
	rec.enabled.Store(true)
	req := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader(""))
	req.Host = "h"
	err := rec.record(req, nil, nil)
	if err == nil {
		t.Fatal("写入失败时 record 应返回错误")
	}
	if !strings.Contains(err.Error(), "disk full") {
		t.Errorf("错误信息应包含底层原因，实际: %v", err)
	}
}

// failingWriter 是一个「写入必失败」的假写入器。
type failingWriter struct{ err error }

func (w *failingWriter) Write(p []byte) (int, error) { return 0, w.err }
func (w *failingWriter) Close() error                { return nil }

// TestConcurrentRecordsDoNotInterleave 断言并发记录块不交错（Review Focus 2）。
func TestConcurrentRecordsDoNotInterleave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf("payload-%02d", i))
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
			req.Host = "h"
			if err := rec.record(req, payload, nil); err != nil {
				t.Errorf("record 失败: %v", err)
			}
		}(i)
	}
	wg.Wait()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if got := strings.Count(content, "===== TinyProxyAPI request "); got != n {
		t.Errorf("应写入 %d 段记录，实际 %d 段", n, got)
	}
	if got := strings.Count(content, "----- END BODY -----"); got != n {
		t.Errorf("应写入 %d 个记录块结束标记，实际 %d 个（记录可能交错）", n, got)
	}
	for i := 0; i < n; i++ {
		payload := fmt.Sprintf("payload-%02d", i)
		if !strings.Contains(content, "----- BODY (10 bytes) -----\r\n"+payload+"\r\n----- END BODY -----") {
			t.Errorf("记录块 %s 被破坏或交错", payload)
		}
	}
}
