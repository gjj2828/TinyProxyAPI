// requestlog/middleware.go
//
// 本文件提供请求日志的 HTTP 中间件。
//
// 中间件**常驻**在 handler 外层：它不是在开启时才挂上去，而是始终包在 handler 外面，
// 由 Recorder 的开关决定每次请求是否记录。
//
// 关闭态只做一次 atomic.Bool 读就立即放行：不读 Body、不分配缓冲、不写文件。
//
// 记录链路的失败都只经 onError 回调降级告警；读包错误仍原样传给下游，不被记录链路改写。
package requestlog

import (
	"bytes"
	"io"
	"net/http"
)

// Middleware 返回包住 next 的中间件。
//
// 开启时：读取完整请求体、把请求记录进文件、再把请求体替换成可继续读取的回放体，
// 最后交给下游 handler；下游读到的内容与原始请求完全一致。
// 关闭时：只做一次原子读，立即放行，不触碰 Body、不写文件。
func (r *Recorder) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// 关闭态：只读一次开关，随后立刻放行。
		if !r.enabled.Load() {
			next.ServeHTTP(w, req)
			return
		}

		body, readErr := readRequestBody(req)
		// 先替换 Body，再记录：下游无论何时读，拿到的都是原始内容。
		req.Body = newReplayBody(body, readErr)

		// 读包中断也要上报一次，让日志窗口给出告警。
		// 此时不持有 r.mu：下游仍会收到同一个读取错误。
		if readErr != nil {
			r.reportError(readErr)
		}

		// 写失败只上报，绝不影响请求本身。
		if err := r.record(req, body, readErr); err != nil {
			r.reportError(err)
		}

		next.ServeHTTP(w, req)
	})
}

// readRequestBody 读取完整请求体。
//
// req.Body 为 nil 时返回 (nil, nil)。
// 不调用原 body 的 Close()：net/http 服务器在 handler 返回后自行关闭它
// （server.go 的 w.reqBody），提前关闭只会引入多余的 ErrBodyReadAfterClose 噪音。
func readRequestBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	return io.ReadAll(req.Body)
}

// replayBody 是可重复读取的请求体：内含已读到的字节与一个待回放的读取错误。
//
// bytes.Reader 以**命名字段**保存而非内嵌：内嵌会把它的 WriteTo（io.WriterTo）提升到
// *replayBody，io.Copy 于是走 WriteTo 快路径、绕过待回放的读取错误，把「读包中断」
// 改写成「读到了截断内容」。命名字段只暴露 Read/Close，两条读取路径的语义一致。
type replayBody struct {
	// reader 保存已读到的字节。
	reader *bytes.Reader
	// pendingErr 是原始读取失败时的错误，读完字节后回放一次。
	pendingErr error
}

// newReplayBody 用已读到的字节与读取错误构造回放体。
func newReplayBody(body []byte, readErr error) *replayBody {
	return &replayBody{
		reader:     bytes.NewReader(body),
		pendingErr: readErr,
	}
}

// Read 先返回已读到的字节；字节读完后，若存在待回放错误则返回该错误一次，
// 之后返回 io.EOF。
func (b *replayBody) Read(p []byte) (int, error) {
	if b.reader.Len() > 0 {
		return b.reader.Read(p)
	}
	if b.pendingErr != nil {
		err := b.pendingErr
		b.pendingErr = nil
		return 0, err
	}
	return 0, io.EOF
}

// Close 什么也不做：原 body 由 net/http 服务器负责关闭。
func (b *replayBody) Close() error { return nil }

// reportError 把错误交给 onError 回调。
//
// 调用时**不持有** r.mu：record 已经释放锁，回调里可以安全地再操作 Recorder。
func (r *Recorder) reportError(err error) {
	if r.onError == nil {
		return
	}
	r.onError(err)
}
