// handler/failurelog.go
package handler

import (
	"fmt"
	"log"
	"net/http"
)

// requestOutcome 记录一次请求的响应元数据，供请求结束时统一输出失败日志。
// 只含响应层面的信息：不记录请求/响应正文（正文由外部挂载的
// requestlog 包负责，本文件不碰它）。
type requestOutcome struct {
	protocol   string // 端点协议（responses/openai/anthropic/gemini），非协议端点为 "-"
	endpoint   string // 客户端请求的原始路径（如 /v1/responses、/v1/alpha/search），未知时 "-"
	model      string // 客户端请求的模型，未解析出来时 "-"
	platformID string // 轮询选中的平台 ID，未选中时 "-"
	status     int    // 最终响应的状态码；1xx 中间响应不计，从未写响应时 0（按 200 处理）
	err        error  // 底层错误（限流器错误、上游连接失败等），可为 nil
}

// dash 把空值显示为 -，失败日志里空字段一律用 dash 占位。
func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// statusWriter 包装 http.ResponseWriter，捕获最终响应的状态码
// 写入 requestOutcome，同时把调用原样转发给底层 writer。
// 1xx 中间响应会被转发但不计入记录值（见 WriteHeader）。
//
// 它刻意不实现 http.Flusher / http.Hijacker 等可选接口：
// http.NewResponseController 在发现底层能力时会先调 Unwrap，
// 取回真正的 writer，因此流式响应的 flush 语义不因包装而改变。
type statusWriter struct {
	http.ResponseWriter
	outcome *requestOutcome
}

// WriteHeader 只记录第一次的状态码（后续调用交给底层，记录值不变），
// 但仍把调用转发给底层 writer。
//
// 1xx 中间响应不占用记录值：客户端带 Expect: 100-continue 时，上游会先回
// 100 Continue，ReverseProxy 把它转发给客户端时先调一次 WriteHeader(100)，
// 随后才是真正的最终响应（如上游的 429）。中间响应不是最终状态，
// 若按「首次 WriteHeader」取值，真正的失败状态会被 100 顶掉，
// 失败日志就会记出与客户端实际收到的状态不一致的假状态。
// 中间响应仍原样转发给底层 writer，客户端照常收到。
func (w *statusWriter) WriteHeader(status int) {
	if w.outcome.status == 0 && status >= 200 {
		w.outcome.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write 在未显式写状态时按 200 记录（Go 约定：Write 前隐式 WriteHeader(200)），
// 然后交给底层 writer。
func (w *statusWriter) Write(p []byte) (int, error) {
	if w.outcome.status == 0 {
		w.outcome.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap 返回包装的原始 writer，让 http.ResponseController 能继续
// 发现 Flusher、Hijacker 等可选接口。
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// logRequestFailure 对最终状态码不在 [200,300) 的请求输出一行失败日志。
// 状态 0（handler 未写任何响应，如限流排队期间客户端断开）按 200 处理，不输出。
// 字段依次为 protocol/endpoint/model/platform/status；endpoint 是客户端请求的原始路径。
// 有底层错误时追加 error="..."；空字段写 -。
// 日志走标准库 log，main.go 已经把 log 的输出接到现有日志出口。
func logRequestFailure(o *requestOutcome) {
	if o == nil {
		return
	}
	// 状态 0 表示 handler 从未写响应（如限流排队期间客户端断开），按 200 处理。
	status := o.status
	if status == 0 {
		status = http.StatusOK
	}
	if status < 200 || status >= 300 {
		line := fmt.Sprintf("proxy request failed: protocol=%s endpoint=%s model=%s platform=%s status=%d",
			dash(o.protocol), dash(o.endpoint), dash(o.model), dash(o.platformID), status)
		if o.err != nil {
			line += fmt.Sprintf(" error=%q", o.err)
		}
		log.Print(line)
	}
}
