// logfile/logfile.go
//
// 本包只管日志文件，完全不认识 GUI：托盘程序的日志窗口由 tray 包负责，
// 本包仅提供文件侧的换行规范化、启动标记、按体积轮转的写入器与默认路径解析。
//
// 换行规范化的唯一实现放在这里（ToCRLF），tray 与 main 都调用它，
// 避免各处各写一份导致行数统计不一致。
//
// 轮转按「文件体积」而非「启动次数」进行：写入时若「当前大小 + 本次写入长度」
// 超过上限，就把当前文件改名成备份并另起新文件，保留固定份数的备份。
package logfile

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ToCRLF 把字符串里的换行统一成 CRLF。
//
// 顺序固定为三步：先把 CRLF 还原成 LF，再把裸 CR 换成 LF，最后把 LF 换成 CRLF。
// 若直接对 LF 做替换，"\r\n" 会变成 "\r\r\n"，多出来的 CR 会被控件吃掉，
// 导致窗口里的行数比实际少一行。
func ToCRLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\n", "\r\n")
	return s
}

// StartupMarker 返回启动标记行，用于在日志文件开头区分不同次运行。
func StartupMarker(now time.Time) string {
	return "===== TinyProxyAPI started " + now.Format("2006-01-02 15:04:05") + " =====\r\n"
}

// envHomeDir 是覆盖家目录的环境变量名，语义与 state 包的同名常量一致：
// 设为非空时，本包与 state 包的默认落盘根目录都改为该值。
const envHomeDir = "TINYPROXYAPI_HOME"

// DefaultDir 返回日志目录 ~/.tinyproxyapi/logs。
//
// 降级顺序与 state.DefaultPath 一致：TINYPROXYAPI_HOME（非空）→ 家目录 →
// 可执行文件所在目录 → 系统临时目录。
// 任何一步都返回绝对路径；三步全失败时返回错误。
func DefaultDir() (string, error) {
	if root := os.Getenv(envHomeDir); root != "" {
		if abs, absErr := filepath.Abs(root); absErr == nil {
			return filepath.Join(abs, ".tinyproxyapi", "logs"), nil
		}
		// Abs 失败只可能是 os.Getwd 失败；此时忽略该变量，继续走降级链
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".tinyproxyapi", "logs"), nil
	}

	// 降级：可执行文件所在目录
	if exe, err := os.Executable(); err == nil && exe != "" {
		dir := filepath.Dir(exe)
		if abs, absErr := filepath.Abs(dir); absErr == nil {
			dir = abs
		}
		return filepath.Join(dir, "logs"), nil
	}

	// 最终兜底：系统临时目录
	if tmp := os.TempDir(); tmp != "" {
		return filepath.Join(tmp, ".tinyproxyapi", "logs"), nil
	}

	return "", fmt.Errorf("logfile: 无法确定日志目录（家目录、可执行文件目录、临时目录均不可用）")
}

// DefaultPath 返回日志文件的默认全路径 <DefaultDir()>/tinyproxyapi.log。
func DefaultPath() (string, error) {
	dir, err := DefaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tinyproxyapi.log"), nil
}

// RotateError 表示**轮转**失败。
//
// 轮转失败与写入失败必须能区分：轮转失败时本次内容**已经落盘**（写到了当前
// 文件里），写入通道仍然是好的；只有写入失败才意味着数据真的丢了。
// 调用方（main 的 logSink）据此决定是"只告警、继续写"还是"连续失败后放弃
// 文件日志"。
//
// 用 errors.As 识别：
//
//	var re *logfile.RotateError
//	if errors.As(err, &re) { /* 轮转失败 */ }
//
// 本包**不调用 log 包**（会与 outMu 形成死锁），失败信息只通过返回值传递。
type RotateError struct {
	// Err 是底层的轮转错误。
	Err error
}

// Error 实现 error 接口。
func (e *RotateError) Error() string {
	if e == nil || e.Err == nil {
		return "logfile: 轮转失败"
	}
	return "logfile: 轮转失败: " + e.Err.Error()
}

// Unwrap 让 errors.Is / errors.As 能继续看到底层错误。
func (e *RotateError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Writer 是按体积轮转的日志文件写入器。
//
// 备份命名为 path.1、path.2……，当前文件就是 path 本身。keep 是「含当前文件的
// 总份数」：keep = 3 表示当前文件加上 .1、.2 共三份，磁盘占用上界 keep×maxBytes。
type Writer struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	size     int64
	maxBytes int64
	keep     int
	closed   bool
}

// New 打开（或创建）日志文件并返回写入器。
//
// maxBytes <= 0 表示不按体积轮转，文件只增不减，仅供排障使用。
// keep < 1 归一为 1（连当前文件都保不住意味着写完即丢，等价于关闭日志文件）。
// 目录不存在会自动创建；打不开文件则返回错误，由调用方决定如何降级。
func New(path string, maxBytes int64, keep int) (*Writer, error) {
	if keep < 1 {
		keep = 1
	}

	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("logfile: 创建日志目录 %s 失败: %w", dir, err)
		}
	}

	file, err := openLog(path)
	if err != nil {
		return nil, err
	}

	// 续写时不能把已有内容算丢：以文件当前大小作为起始大小。
	//
	// Stat 失败时按 0 处理（下次写入触发轮转即可纠正），**有意不记日志**：
	// 本包不能 import log（log 包的输出会经过 logSink，而 logSink 内部再调
	// log.* 会自锁），失败信息只能通过返回值传递。
	size := int64(0)
	if st, statErr := file.Stat(); statErr == nil {
		size = st.Size()
	}

	return &Writer{
		path:     path,
		file:     file,
		size:     size,
		maxBytes: maxBytes,
		keep:     keep,
	}, nil
}

// openLog 以「追加」方式打开日志文件。
func openLog(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return nil, fmt.Errorf("logfile: 打开日志文件 %s 失败: %w", path, err)
	}
	return file, nil
}

// Write 写入日志内容。
//
// 写入前先判断是否需要轮转：maxBytes > 0 且「当前大小 + 本次写入长度」超过上限时，
// 先轮转再写。写入失败返回错误，绝不 panic、也不吞掉错误。
//
// 轮转失败（例如备份文件被其它进程占用）时：**内容仍会追加到当前文件**
// （数据没有丢），返回的错误是 *RotateError，可用 errors.As 识别。
// 调用方据此只告警、继续写——轮转失败不应让日志就此停摆。
// 若轮转失败的同时写入也失败，则返回写入错误（那才是真的丢数据）。
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return 0, fmt.Errorf("logfile: 写入器已关闭")
	}
	if w.file == nil {
		return 0, fmt.Errorf("logfile: 日志文件未打开")
	}

	if w.maxBytes > 0 && w.size+int64(len(p)) > w.maxBytes {
		if rotErr := w.rotate(); rotErr != nil {
			// 轮转失败：写入通道已尽力恢复（见 recover），本次内容仍追加到当前文件。
			n, wErr := w.writeLocked(p)
			if wErr != nil {
				// 写入也失败：这次是真的丢数据，返回写入错误（而不是轮转错误）。
				return n, wErr
			}
			// 数据已落盘，只有轮转失败——用 RotateError 标明区别。
			return n, &RotateError{Err: rotErr}
		}
	}

	return w.writeLocked(p)
}

// writeLocked 把内容追加到当前文件并更新大小。调用方必须持有锁。
func (w *Writer) writeLocked(p []byte) (int, error) {
	if w.file == nil {
		return 0, fmt.Errorf("logfile: 日志文件未打开")
	}

	n, err := w.file.Write(p)
	w.size += int64(n)
	if err != nil {
		return n, fmt.Errorf("logfile: 写入 %s 失败: %w", w.path, err)
	}
	return n, nil
}

// rotate 轮转日志文件：关闭当前文件 → 清理越界备份 → 后移备份 → 当前文件改名成 .1
// → 重新打开新文件。
//
// 重开新文件用追加而非截断：万一改名失败，当前文件的内容不能丢。
//
// 轮转过程中任何一步失败，都会调用 recover 尽力用 APPEND 重开当前文件，
// 保证写入通道不会因为一次失败的轮转而永久失效。
func (w *Writer) rotate() error {
	if w.file != nil {
		// 先把句柄摘下来再 Close：Close 失败时若还留着 w.file，
		// recover() 会因为 "w.file != nil" 直接返回，写入器就永久停在
		// "文件已关闭但还挂着句柄"的状态，后续写入全部失败。
		old := w.file
		w.file = nil
		if err := old.Close(); err != nil {
			// 关闭失败：尽力用 APPEND 重开当前文件，保证写入通道不失效。
			w.recover()
			return fmt.Errorf("logfile: 关闭日志文件 %s 失败: %w", w.path, err)
		}
	}

	if err := w.rotateFiles(); err != nil {
		// 轮转失败：尽力恢复写入通道，错误照常返回给调用方。
		w.recover()
		return err
	}

	w.size = 0
	return nil
}

// rotateFiles 只做文件层面的轮转，不负责失败恢复。调用方必须持有锁。
func (w *Writer) rotateFiles() error {
	// 清理索引 >= keep 的历史备份。keep 在运行期被调小后，越界的备份必须一并
	// 删除，否则磁盘上的份数会超过 keep，占用上界 keep×maxBytes 也会被破坏。
	if err := removeStaleBackups(w.path, w.keep); err != nil {
		return err
	}

	if w.keep <= 1 {
		// 只保留当前文件：把旧内容删掉，等价于清空重写。
		if err := os.Remove(w.path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("logfile: 删除日志文件 %s 失败: %w", w.path, err)
		}
	} else {
		// 先删掉最老的备份槽位，再把其余备份整体后移一位。
		for i := w.keep - 1; i >= 2; i-- {
			if err := os.Remove(backupPath(w.path, i)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("logfile: 删除备份 %s 失败: %w", backupPath(w.path, i), err)
			}
		}
		for i := w.keep - 2; i >= 1; i-- {
			from, to := backupPath(w.path, i), backupPath(w.path, i+1)
			if err := os.Rename(from, to); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("logfile: 备份改名 %s → %s 失败: %w", from, to, err)
			}
		}
		if err := os.Rename(w.path, backupPath(w.path, 1)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("logfile: 日志文件改名 %s 失败: %w", w.path, err)
		}
	}

	file, err := openLog(w.path)
	if err != nil {
		return err
	}
	w.file = file
	return nil
}

// recover 尽力恢复写入通道：用 APPEND 重开当前文件，并按文件实际大小修正 size。
//
// 轮转失败后调用，保证写入器不会永久停在「文件未打开」的状态。
func (w *Writer) recover() {
	if w.file != nil {
		return
	}

	file, err := openLog(w.path)
	if err != nil {
		return
	}
	w.file = file
	// Stat 失败时保留原 size（宁可多算一点导致提前轮转，也不要把已有内容
	// 算丢）。同样**有意不记日志**：本包不能 import log，原因见 New。
	if st, statErr := file.Stat(); statErr == nil {
		w.size = st.Size()
	}
}

// removeStaleBackups 删除索引 >= keep 的历史备份（path.2、path.3……）。
//
// 目录里可能有此前以更大的 keep 留下的备份，只按固定下标清理会漏掉它们，
// 因此这里扫描目录，把所有「基名 + . + 数字」形式且索引 >= keep 的文件删掉。
func removeStaleBackups(path string, keep int) error {
	dir := filepath.Dir(path)
	base := filepath.Base(path)

	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("logfile: 读取日志目录 %s 失败: %w", dir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, base+".") {
			continue
		}
		idx, convErr := strconv.Atoi(name[len(base)+1:])
		if convErr != nil || idx < keep {
			continue
		}
		stale := filepath.Join(dir, name)
		if err := os.Remove(stale); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("logfile: 删除越界备份 %s 失败: %w", stale, err)
		}
	}

	return nil
}

// backupPath 返回第 i 份备份的路径（path.1、path.2……）。
func backupPath(path string, i int) string {
	return fmt.Sprintf("%s.%d", path, i)
}

// Close 关闭日志文件。重复调用返回 nil（幂等）。
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return nil
	}
	w.closed = true

	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	if err != nil {
		return fmt.Errorf("logfile: 关闭日志文件 %s 失败: %w", w.path, err)
	}
	return nil
}

// SetLimits 热重载轮转参数，只更新上限与保留份数，不立即删备份、不立即轮转；
// 新参数在下一次轮转时生效。keep < 1 归一为 1。
func (w *Writer) SetLimits(maxBytes int64, keep int) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if keep < 1 {
		keep = 1
	}
	w.maxBytes = maxBytes
	w.keep = keep
}

// Path 返回日志文件的完整路径。
func (w *Writer) Path() string {
	return w.path
}
