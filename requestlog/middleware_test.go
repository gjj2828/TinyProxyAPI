// requestlog/middleware_test.go
//
// 中间件测试：请求体的读取与恢复、记录写入、以及关闭态的快速放行。
package requestlog

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// errBody 是一个「先吐出部分字节、再报错」的请求体，用来模拟读包中断。
type errBody struct {
	data []byte
	err  error
	done bool
}

func (b *errBody) Read(p []byte) (int, error) {
	if !b.done {
		b.done = true
		n := copy(p, b.data)
		return n, nil
	}
	return 0, b.err
}

func (b *errBody) Close() error { return nil }

// TestMiddlewareRestoresBodyForDownstream 断言下游读到的 Body 与原始一致（Review Focus 1）。
func TestMiddlewareRestoresBodyForDownstream(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	original := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"你好"}]}`
	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("下游读取 Body 出错: %v", err)
		}
		seen = string(b)
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(original))
	req.Host = "127.0.0.1:3178"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if seen != original {
		t.Errorf("下游读到的 Body 与原始不一致\n期望: %q\n实际: %q", original, seen)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), original) {
		t.Errorf("记录文件里应包含原始 Body，实际:\n%s", data)
	}
}

// TestMiddlewarePropagatesBodyReadError 断言读包错误原样传给下游（Review Focus 1）。
func TestMiddlewarePropagatesBodyReadError(t *testing.T) {
	dir := t.TempDir()
	rec := New(filepath.Join(dir, "requests.log"), nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	readErr := errors.New("boom")
	var seenErr error
	var seenBytes []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenBytes, seenErr = io.ReadAll(r.Body)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Body = &errBody{data: []byte("partial"), err: readErr}

	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if !errors.Is(seenErr, readErr) {
		t.Errorf("下游应收到同一个读取错误，实际: %v", seenErr)
	}
	if string(seenBytes) != "partial" {
		t.Errorf("下游应收到已读到的部分字节，实际: %q", seenBytes)
	}
}

// TestMiddlewareReportsBodyReadError 断言读包中断时向上游错误处理回调上报一次，
// 同时下游仍收到同一个读取错误与已读到的部分字节。
func TestMiddlewareReportsBodyReadError(t *testing.T) {
	dir := t.TempDir()
	readErr := errors.New("boom")
	var reported []error
	rec := New(filepath.Join(dir, "requests.log"), func(err error) {
		reported = append(reported, err)
	})
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	var seenErr error
	var seenBytes []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenBytes, seenErr = io.ReadAll(r.Body)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Body = &errBody{data: []byte("partial"), err: readErr}

	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if !errors.Is(seenErr, readErr) {
		t.Errorf("下游应收到同一个读取错误，实际: %v", seenErr)
	}
	if string(seenBytes) != "partial" {
		t.Errorf("下游应收到已读到的部分字节，实际: %q", seenBytes)
	}
	if len(reported) != 1 {
		t.Fatalf("读包错误应上报一次，实际 %d 次", len(reported))
	}
	if reported[0] == nil || !strings.Contains(reported[0].Error(), "boom") {
		t.Errorf("上报错误应包含底层原因 boom，实际: %v", reported[0])
	}
}

// TestMiddlewarePropagatesBodyReadErrorThroughIOCopy 断言下游用 io.Copy 读取时，
// 读包错误同样原样传回，不能被改写成「读到了截断内容」。
//
// 这条路径与 io.ReadAll 不同：io.Copy 会优先使用源的 io.WriterTo 实现，
// 回放体不能借道 bytes.Reader 的 WriteTo 绕过待回放的错误。
func TestMiddlewarePropagatesBodyReadErrorThroughIOCopy(t *testing.T) {
	dir := t.TempDir()
	rec := New(filepath.Join(dir, "requests.log"), nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	readErr := errors.New("boom")
	var seenErr error
	var seenN int64
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenN, seenErr = io.Copy(io.Discard, r.Body)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Body = &errBody{data: []byte("partial"), err: readErr}

	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if !errors.Is(seenErr, readErr) {
		t.Errorf("下游用 io.Copy 读取时应收到同一个读取错误，实际: %v", seenErr)
	}
	if seenN != int64(len("partial")) {
		t.Errorf("io.Copy 拷贝到的字节数应为 %d，实际 %d", len("partial"), seenN)
	}
}

// TestMiddlewareRecordsUnknownPath 断言未知路径也会被记录（Review Focus 7）。
func TestMiddlewareRecordsUnknownPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/unknown", strings.NewReader(`{"a":1}`))
	req.Host = "127.0.0.1:3178"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "POST /v1/unknown HTTP/1.1") {
		t.Errorf("未知路径也应被记录，实际:\n%s", data)
	}
	if !strings.Contains(string(data), "----- BODY (7 bytes) -----") {
		t.Errorf("应记录请求体，实际:\n%s", data)
	}
}

// TestMiddlewareDisabledDoesNotReadBody 断言关闭态不读 Body、不写文件（Review Focus 4）。
func TestMiddlewareDisabledDoesNotReadBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil) // 未开启

	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = string(b)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("hello"))
	req.Host = "h"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if seen != "hello" {
		t.Errorf("关闭状态下下游仍应读到完整 Body，实际: %q", seen)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("关闭状态下不应创建请求日志文件")
	}
}

// TestMiddlewareRecordsEmptyBody 断言空 Body 也写出完整记录块（Review Focus 7）。
func TestMiddlewareRecordsEmptyBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Host = "h"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "----- BODY (0 bytes) -----") {
		t.Errorf("空 Body 也应写出 BODY 标记，实际:\n%s", data)
	}
}

// TestMiddlewareWriteFailureDoesNotBreakRequest 断言写入失败不影响请求处理（Review Focus 5）。
func TestMiddlewareWriteFailureDoesNotBreakRequest(t *testing.T) {
	rec := New("x", nil)
	rec.writer = &failingWriter{err: errors.New("disk full")}
	rec.enabled.Store(true)

	warned := 0
	rec.onError = func(error) { warned++ }

	served := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = true
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Host = "h"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if !served {
		t.Error("写入失败时下游 handler 仍必须被调用")
	}
	if warned != 1 {
		t.Errorf("写入失败应上报一次，实际 %d 次", warned)
	}
}

// TestMiddlewareRecordsLargeBody 断言超大 Body 完整记录、不截断（Review Focus 3）。
func TestMiddlewareRecordsLargeBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	big := strings.Repeat("x", 8<<20)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("下游读取超大 Body 出错: %v", err)
		}
		if len(got) != len(big) {
			t.Errorf("下游读到的长度应为 %d，实际 %d", len(big), len(got))
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(big))
	req.Host = "h"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "----- BODY (8388608 bytes) -----") {
		t.Errorf("应完整记录 8MB Body，实际字节数标记缺失:\n%s", data[:min(200, len(data))])
	}
}
