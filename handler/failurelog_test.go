// handler/failurelog_test.go
package handler

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// captureLog 把标准库 log 的输出临时指向一块内存缓冲，
// 返回缓冲区与恢复闭包（测试结束时在 defer 中调用，恢复到默认的 io.Discard，
// 保持包级测试输出干净）。
func captureLog(t *testing.T) (*bytes.Buffer, func()) {
	t.Helper()
	buf := &bytes.Buffer{}
	log.SetOutput(buf)
	return buf, func() { log.SetOutput(io.Discard) }
}

// TestStatusWriterCapturesFirstStatus 验证 statusWriter 只记录首次
// WriteHeader 的状态码，后续调用（如底层再次写入）不改变记录值。
func TestStatusWriterCapturesFirstStatus(t *testing.T) {
	inner := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: inner, outcome: &requestOutcome{}}

	sw.WriteHeader(http.StatusTooManyRequests)
	sw.WriteHeader(http.StatusInternalServerError)

	if got := sw.outcome.status; got != http.StatusTooManyRequests {
		t.Errorf("期望记录首次状态 429，实际 %d", got)
	}
}

// TestStatusWriterDefaultsTo200 验证只写正文、从未显式调用 WriteHeader 时，
// 状态按 200 处理（0 是「未写响应」的哨兵值）。
func TestStatusWriterDefaultsTo200(t *testing.T) {
	inner := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: inner, outcome: &requestOutcome{}}

	if _, err := sw.Write([]byte("hello")); err != nil {
		t.Fatalf("Write 失败：%v", err)
	}
	if got := sw.outcome.status; got != http.StatusOK {
		t.Errorf("只调用 Write 时应记录 200，实际 %d", got)
	}
}

// TestStatusWriterPreservesResponseControllerInterfaces 验证
// http.NewResponseController 能通过 Unwrap 发现底层 writer 的可选接口
// （Flusher / Hijacker 等），流式响应的 flush 语义不被包装破坏。
func TestStatusWriterPreservesResponseControllerInterfaces(t *testing.T) {
	inner := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: inner, outcome: &requestOutcome{}}

	if got := sw.Unwrap(); got != http.ResponseWriter(inner) {
		t.Errorf("Unwrap 应返回原始 writer，实际 %T", got)
	}

	rc := http.NewResponseController(sw)
	if err := rc.Flush(); err != nil {
		t.Errorf("ResponseController.Flush 应经由 Unwrap 找到底层 http.Flusher，实际错误 %v", err)
	}
	if _, _, err := rc.Hijack(); !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("httptest.Recorder 不支持 Hijack，期望 http.ErrNotSupported，实际 %v", err)
	}
}

// TestLogRequestFailureFormatsFields 钉住失败日志的精确行格式：
// 前缀 + 各字段（含 endpoint 端点路径）；空字段写 -；有底层错误时追加 error="..."。
func TestLogRequestFailureFormatsFields(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	// 429 且无底层错误
	logRequestFailure(&requestOutcome{protocol: "openai", endpoint: "/v1/chat/completions", model: "m", platformID: "p", status: http.StatusTooManyRequests})
	line := buf.String()
	want := "proxy request failed: protocol=openai endpoint=/v1/chat/completions model=m platform=p status=429"
	if !strings.Contains(line, want) {
		t.Errorf("失败日志应包含 %q，实际：%s", want, line)
	}

	// 有底层错误时追加 error="..."
	buf.Reset()
	logRequestFailure(&requestOutcome{protocol: "openai", endpoint: "/v1/chat/completions", model: "m", platformID: "p", status: 502, err: errors.New("boom")})
	want2 := "proxy request failed: protocol=openai endpoint=/v1/chat/completions model=m platform=p status=502 error=\"boom\""
	if !strings.Contains(buf.String(), want2) {
		t.Errorf("带错误的失败日志应包含 %q，实际：%s", want2, buf.String())
	}

	// 全部空字段写 -
	buf.Reset()
	logRequestFailure(&requestOutcome{status: http.StatusNotFound})
	want3 := "proxy request failed: protocol=- endpoint=- model=- platform=- status=404"
	if !strings.Contains(buf.String(), want3) {
		t.Errorf("空字段应写 -，期望包含 %q，实际：%s", want3, buf.String())
	}

	// 成功状态不输出
	buf.Reset()
	logRequestFailure(&requestOutcome{protocol: "openai", model: "m", platformID: "p", status: http.StatusOK})
	if buf.Len() != 0 {
		t.Errorf("200 不应输出失败日志，实际：%s", buf.String())
	}

	// 未写响应（状态 0）按 200 处理，不输出
	buf.Reset()
	logRequestFailure(&requestOutcome{status: 0})
	if buf.Len() != 0 {
		t.Errorf("状态 0 应按 200 处理、不输出，实际：%s", buf.String())
	}
}

// statusCodeRecorder 记录收到的全部 WriteHeader 状态码：
// httptest.ResponseRecorder 只认第一次 WriteHeader，无法表达
// 「先 1xx 中间响应、再最终响应」的序列，这里用一个最小实现替代。
type statusCodeRecorder struct {
	header http.Header
	codes  []int
}

func (w *statusCodeRecorder) Header() http.Header { return w.header }

func (w *statusCodeRecorder) Write(p []byte) (int, error) { return len(p), nil }

func (w *statusCodeRecorder) WriteHeader(code int) { w.codes = append(w.codes, code) }

// TestStatusWriterIgnoresInformationalStatus 验证 1xx 中间响应不占用状态记录：
// 上游的 100 Continue 被 ReverseProxy 转发给客户端时，statusWriter 必须把它
// 原样转发给底层 writer，但不能把它当成最终状态码记下来——
// 否则真正失败的状态（如上游 429）会被 100 顶掉，失败日志记出假状态。
func TestStatusWriterIgnoresInformationalStatus(t *testing.T) {
	inner := &statusCodeRecorder{header: http.Header{}}
	sw := &statusWriter{ResponseWriter: inner, outcome: &requestOutcome{}}

	sw.WriteHeader(http.StatusContinue)
	sw.WriteHeader(http.StatusTooManyRequests)

	if got := sw.outcome.status; got != http.StatusTooManyRequests {
		t.Errorf("1xx 中间响应不应占用状态记录，期望记录最终状态 429，实际 %d", got)
	}
	if len(inner.codes) != 2 || inner.codes[0] != http.StatusContinue || inner.codes[1] != http.StatusTooManyRequests {
		t.Errorf("1xx 与最终状态都应原样转发给底层 writer，实际 %v", inner.codes)
	}
}

// TestStatusWriterIgnoresInformationalStatusBeforeImplicit200 验证只收到
// 1xx 中间响应、随后直接写正文时，状态按 200 记录（1xx 不算「已写响应」）。
func TestStatusWriterIgnoresInformationalStatusBeforeImplicit200(t *testing.T) {
	inner := &statusCodeRecorder{header: http.Header{}}
	sw := &statusWriter{ResponseWriter: inner, outcome: &requestOutcome{}}

	sw.WriteHeader(http.StatusEarlyHints)
	if _, err := sw.Write([]byte("hello")); err != nil {
		t.Fatalf("Write 失败：%v", err)
	}

	if got := sw.outcome.status; got != http.StatusOK {
		t.Errorf("1xx 之后写正文应记录 200，实际 %d", got)
	}
}
