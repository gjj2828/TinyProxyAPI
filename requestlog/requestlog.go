// requestlog/requestlog.go
//
// 本包不认识 GUI，只管请求记录与文件：托盘菜单与中间件的接线由后续任务负责。
//
// 记录的是**入站**请求（代理收到的客户端请求），不记录响应，也不记录出站请求。
//
// Body 原样写入：不格式化、不截断、不脱敏。记录中的敏感信息由使用者自行承担。
package requestlog

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gjj2828/TinyProxyAPI/logfile"
)

// DefaultPath 返回请求日志的默认全路径 <logfile.DefaultDir()>/requests.log。
func DefaultPath() (string, error) {
	dir, err := logfile.DefaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "requests.log"), nil
}

// writeCloser 是 Recorder 依赖的最小写入器接口。
//
// logfile.Writer 天然满足它；用接口类型便于测试注入「写失败的假写入器」。
type writeCloser interface {
	Write(p []byte) (int, error)
	Close() error
}

// Recorder 是请求日志记录器：负责开关、文件生命周期与记录写入。
type Recorder struct {
	// enabled 是开关标志，每请求只做一次原子读。
	enabled atomic.Bool
	// mu 保护 writer 与写操作，避免并发请求的记录块交错。
	mu sync.Mutex

	path    string
	writer  writeCloser
	onError func(error)
}

// New 创建记录器，只保存参数，不打开文件。
//
// 文件在 SetEnabled(true) 时才打开，这样「文件打不开」能当场反馈给用户。
// onError 为 nil 时所有错误只被丢弃、不上报。
func New(path string, onError func(error)) *Recorder {
	return &Recorder{
		path:    path,
		onError: onError,
	}
}

// SetEnabled 设置开关状态。
//
// 开启时打开日志文件（只追加、不轮转）；关闭时释放文件句柄。
// 重复设置同一状态是幂等的。
func (r *Recorder) SetEnabled(enabled bool) error {
	if enabled {
		return r.enable()
	}
	return r.disable()
}

// enable 打开日志文件并置为开启状态。
func (r *Recorder) enable() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.enabled.Load() {
		return nil
	}
	if r.path == "" {
		return errors.New("requestlog: 请求日志路径不可用")
	}

	// maxBytes = 0 表示不按体积轮转，keep = 1 表示只保留当前文件。
	w, err := logfile.New(r.path, 0, 1)
	if err != nil {
		// 打开失败：状态保持关闭，writer 仍为 nil。
		return err
	}
	r.writer = w
	r.enabled.Store(true)
	return nil
}

// disable 关闭日志文件并置为关闭状态。
func (r *Recorder) disable() error {
	r.mu.Lock()
	// 即使 Close 失败也必须置为关闭，否则后续写入会一直失败。
	r.enabled.Store(false)
	w := r.writer
	r.writer = nil
	r.mu.Unlock()

	if w == nil {
		return nil
	}
	return w.Close()
}

// Enabled 返回当前是否处于开启状态。
func (r *Recorder) Enabled() bool {
	return r.enabled.Load()
}

// Close 关闭记录器，等价于 SetEnabled(false)，幂等。
func (r *Recorder) Close() error {
	return r.disable()
}

// record 把一条请求记录追加到日志文件。
//
// 记录块整块一次写入，logfile.Writer 内部有互斥量，多个并发请求的记录块不会交错。
// 写入错误如实返回，由调用方在不持锁时决定是否触发 onError 回调。
func (r *Recorder) record(req *http.Request, body []byte, readErr error) error {
	data := buildRecord(req, body, readErr, time.Now())

	r.mu.Lock()
	defer r.mu.Unlock()

	// 开关在请求途中被关闭时不写半截记录。
	if !r.enabled.Load() || r.writer == nil {
		return nil
	}
	_, err := r.writer.Write(data)
	return err
}

// buildRecord 按固定格式拼装一条请求记录块，行分隔一律 CRLF。
//
// now 由调用方传入，便于测试固定时间戳。
func buildRecord(req *http.Request, body []byte, readErr error, now time.Time) []byte {
	var buf bytes.Buffer

	fmt.Fprintf(&buf, "===== TinyProxyAPI request %s =====\r\n", now.Format("2006-01-02 15:04:05.000"))

	requestURI := req.RequestURI
	if requestURI == "" {
		requestURI = req.URL.RequestURI()
	}
	fmt.Fprintf(&buf, "%s %s %s\r\n", req.Method, requestURI, req.Proto)
	fmt.Fprintf(&buf, "Host: %s\r\n", req.Host)

	if req.ContentLength > 0 {
		fmt.Fprintf(&buf, "Content-Length: %d\r\n", req.ContentLength)
	}
	if len(req.TransferEncoding) > 0 {
		fmt.Fprintf(&buf, "Transfer-Encoding: %s\r\n", strings.Join(req.TransferEncoding, ", "))
	}
	if readErr != nil {
		fmt.Fprintf(&buf, "X-TinyProxyAPI-Body-Read-Error: %s\r\n", readErr.Error())
	}

	// 其余请求头：先克隆再防御性去掉 Host，按字典序逐行输出。
	hdr := req.Header.Clone()
	hdr.Del("Host")
	// bytes.Buffer 不会返回错误，忽略返回值即可。
	_ = hdr.Write(&buf)

	buf.WriteString("\r\n")
	buf.WriteString("----- BODY (" + strconv.Itoa(len(body)) + " bytes) -----\r\n")
	// Body 原始字节紧跟标记行写入，中间不插入任何字符。
	buf.Write(body)
	buf.WriteString("\r\n----- END BODY -----\r\n\r\n")

	return buf.Bytes()
}
