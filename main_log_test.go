package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/handler"
	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/logfile"
	"github.com/gjj2828/TinyProxyAPI/matcher"
)

type fakeLogWindow struct {
	texts    []string
	maxLines []int
}

func (f *fakeLogWindow) AppendText(t string) { f.texts = append(f.texts, t) }
func (f *fakeLogWindow) SetMaxLines(n int)   { f.maxLines = append(f.maxLines, n) }

func newTestSink(t *testing.T) (*logSink, *fakeLogWindow, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := logfile.New(path, 1<<20, 3)
	if err != nil {
		t.Fatal(err)
	}
	fw := &fakeLogWindow{}
	return &logSink{win: fw, file: w, path: path}, fw, path
}

func TestLogSinkWritesToWindowAndFile(t *testing.T) {
	sink, win, path := newTestSink(t)
	defer sink.Close()

	if _, err := sink.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	if len(win.texts) != 1 || win.texts[0] != "hello\n" {
		t.Errorf("窗口应收到原始文本，实际 %q", win.texts)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello\r\n" {
		t.Errorf("文件应收到 CRLF 文本，实际 %q", data)
	}
}

// TestLogSinkKeepsFileAfterSingleWriteFailure 锁定「单次写失败不放弃文件日志」。
//
// 规格 C：写入中途失败 → 记一次告警，之后继续尝试；**若持续失败才放弃**
// 文件日志。因此单次失败只能告警，文件必须留着继续用；
// 连续失败达到 logFileFailureThreshold 次才关闭并降级为「只写窗口」。
//
// 这条测试替换了原先"一次失败就放弃"的旧断言：旧行为与规格 C 冲突，
// 也会让一次偶发错误（磁盘瞬时繁忙）永久关掉文件日志。
func TestLogSinkKeepsFileAfterSingleWriteFailure(t *testing.T) {
	sink, win, _ := newTestSink(t)
	defer sink.Close()
	sink.file.Close() // 让后续写入失败

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := sink.Write([]byte("still alive\n")); err != nil {
			t.Errorf("文件写失败不应让 Write 返回错误: %v", err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Write 挂住了——失败上报很可能走了 log 包（死锁）")
	}

	if sink.file == nil {
		t.Error("单次写失败不应放弃文件日志（规格 C：持续失败才放弃）")
	}
	if !strings.Contains(strings.Join(win.texts, ""), "log file write failed") {
		t.Errorf("应向窗口报告文件写失败，实际 %q", win.texts)
	}

	// 连续失败达到阈值后才放弃文件日志：此刻已失败 1 次，
	// 再失败 1 次仍未到阈值。
	if _, err := sink.Write([]byte("still failing\n")); err != nil {
		t.Fatal(err)
	}
	if sink.file == nil {
		t.Errorf("连续失败 2 次不应放弃文件日志（阈值 %d）", logFileFailureThreshold)
	}
	if _, err := sink.Write([]byte("still failing\n")); err != nil {
		t.Fatal(err)
	}
	if sink.file != nil {
		t.Errorf("连续失败 %d 次后应放弃文件日志", logFileFailureThreshold)
	}
}

// fakeFileWriter 是 logFileWriter 的测试替身：可按需返回错误，并记录写入内容。
type fakeFileWriter struct {
	mu       sync.Mutex
	writes   []string
	failWith error
	failing  bool
	closed   bool
}

func (f *fakeFileWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, string(p))
	if f.failing {
		if f.failWith != nil {
			return 0, f.failWith
		}
		return 0, errors.New("fake write failure")
	}
	return len(p), nil
}

func (f *fakeFileWriter) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeFileWriter) SetLimits(maxBytes int64, keep int) {}

func (f *fakeFileWriter) snapshot() ([]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.writes))
	copy(out, f.writes)
	return out, f.closed
}

// TestLogSinkRotateFailureKeepsFileLogAlive 锁定「轮转失败不关闭文件日志」。
//
// 轮转失败时数据其实已经落盘，文件仍然可用——因此只告警、绝不关闭。
// 告警文案必须与真正的写失败区分开（否则用户分不清发生了什么）。
func TestLogSinkRotateFailureKeepsFileLogAlive(t *testing.T) {
	fake := &fakeFileWriter{
		failWith: &logfile.RotateError{Err: errors.New("备份文件被占用")},
		failing:  true,
	}
	win := &fakeLogWindow{}
	sink := &logSink{win: win, file: fake}

	if _, err := sink.Write([]byte("first\n")); err != nil {
		t.Fatal(err)
	}

	if sink.file == nil {
		t.Fatal("轮转失败不应让文件日志被关闭")
	}
	if fake.closed {
		t.Error("轮转失败不应关闭文件句柄")
	}

	joined := strings.Join(win.texts, "")
	if !strings.Contains(joined, "rotate failed") {
		t.Errorf("应向窗口报告轮转失败，实际 %q", win.texts)
	}
	if strings.Contains(joined, "log file write failed") {
		t.Errorf("轮转失败的告警文案不应与写入失败混同，实际 %q", win.texts)
	}

	// 后续日志仍然写入文件。
	fake.failing = false
	if _, err := sink.Write([]byte("second\n")); err != nil {
		t.Fatal(err)
	}
	writes, closed := fake.snapshot()
	if closed {
		t.Error("轮转失败后文件句柄不应被关闭")
	}
	if len(writes) != 2 {
		t.Errorf("轮转失败后后续日志仍应写入文件，实际写入 %d 次", len(writes))
	}
}

// TestLogSinkRealRotateFailureKeepsFileOpen 用**真实的** logfile.Writer 验证
// 轮转失败不会让文件日志被关闭，且数据确实落盘。
//
// 制造轮转失败的方式：占住备份文件 path.1（Windows 上被打开的文件不允许改名）。
func TestLogSinkRealRotateFailureKeepsFileOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := logfile.New(path, 50, 3)
	if err != nil {
		t.Fatal(err)
	}
	win := &fakeLogWindow{}
	sink := &logSink{win: win, file: w, path: path}
	defer sink.Close()

	lock, err := os.OpenFile(path+".1", os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	// 超过 50 字节 → 触发轮转 → 改名失败 → 轮转失败。
	payload := strings.Repeat("z", 60)
	if _, err := sink.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}

	if sink.file == nil {
		t.Fatal("轮转失败不应让文件日志被关闭")
	}
	joined := strings.Join(win.texts, "")
	if !strings.Contains(joined, "rotate failed") {
		t.Errorf("应向窗口报告轮转失败，实际 %q", win.texts)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "zzz") {
		t.Errorf("轮转失败时数据仍应落盘，实际内容 %q", data)
	}
}

// TestLogSinkSuccessResetsFailureCount 锁定「中间的成功写入把连续失败计数清零」。
//
// 没有清零的话，两次失败 + 一次成功 + 两次失败就会被误判成"连续失败 5 次"，
// 过早放弃文件日志。
func TestLogSinkSuccessResetsFailureCount(t *testing.T) {
	fake := &fakeFileWriter{failing: true}
	win := &fakeLogWindow{}
	sink := &logSink{win: win, file: fake}

	// 两次失败。
	for i := 0; i < 2; i++ {
		sink.Write([]byte("failing\n"))
	}
	if sink.file == nil {
		t.Fatal("两次失败不应放弃文件日志")
	}

	// 一次成功：计数清零。
	fake.failing = false
	sink.Write([]byte("ok\n"))

	// 再两次失败：计数从 0 开始，仍未到阈值。
	fake.failing = true
	for i := 0; i < 2; i++ {
		sink.Write([]byte("failing\n"))
	}
	if sink.file == nil {
		t.Error("计数清零后，连续失败未达阈值，不应放弃文件日志")
	}

	// 第 3 次连续失败才放弃。
	sink.Write([]byte("failing\n"))
	if sink.file != nil {
		t.Errorf("连续失败 %d 次后应放弃文件日志", logFileFailureThreshold)
	}
}

func TestLogSinkApplyDisablesFile(t *testing.T) {
	sink, win, path := newTestSink(t)
	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: false, MaxFileMB: 1, KeepFiles: 3})
	if sink.file != nil {
		t.Error("log_to_file=false 后文件应被关闭")
	}
	if len(win.maxLines) != 1 || win.maxLines[0] != 50 {
		t.Errorf("Apply 应把新上限推给窗口，实际 %v", win.maxLines)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("原日志文件不应被删除: %v", err)
	}
}

func TestLogSinkApplyReopensFile(t *testing.T) {
	sink, _, _ := newTestSink(t)
	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: false, MaxFileMB: 1, KeepFiles: 3})
	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: true, MaxFileMB: 1, KeepFiles: 3})
	if sink.file == nil {
		t.Error("log_to_file=true 时应重新打开文件")
	}
	sink.Close()
}

// 关闭文件日志后，后续日志不得再落到文件里（只写窗口）。
func TestLogSinkAfterDisableFileNoLongerWritesFile(t *testing.T) {
	sink, win, path := newTestSink(t)
	defer sink.Close()

	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: false, MaxFileMB: 1, KeepFiles: 3})

	if _, err := sink.Write([]byte("after disable\n")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 0 {
		t.Errorf("关闭文件日志后不应再写文件，实际内容 %q", data)
	}
	if !strings.Contains(strings.Join(win.texts, ""), "after disable") {
		t.Errorf("关闭文件日志后窗口仍应收到日志，实际 %q", win.texts)
	}
}

// 死锁红线的真测试：让 log 包的输出口指向 sink，再从另一个 goroutine 调
// log.Printf。
//
// 关键在于「经由 log 包」：log 在调用 out.Write 期间持有 outMu，若
// sink.Write 内部再调 log.*，同一个 goroutine 会二次加锁 → 死锁。
// 直接调 sink.Write 时 outMu 并未被持有，这样的实现反而测不出来。
func TestLogSinkWriteUnderLogPackageDoesNotDeadlock(t *testing.T) {
	sink, win, _ := newTestSink(t)
	defer sink.Close()

	prev := log.Writer()
	log.SetOutput(sink)
	t.Cleanup(func() { log.SetOutput(prev) })

	done := make(chan struct{})
	go func() {
		defer close(done)
		log.Printf("deadlock probe")
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("log.Printf 挂住了——logSink.Write 内部调用 log.* 会死锁")
	}

	if !strings.Contains(strings.Join(win.texts, ""), "deadlock probe") {
		t.Errorf("窗口应收到日志内容，实际 %q", win.texts)
	}
}

// 已打开文件时改 max_file_mb：应只更新轮转参数（不重建文件），
// 且新上限在下次写入时生效。
//
// 判据是「行为差异」而不只是参数：新上限为 0（不按体积轮转）时，
// 写入超过原上限（1MB）的内容不该触发轮转，也不会留下备份文件。
func TestLogSinkApplyUpdatesMaxBytesWithoutReopeningFile(t *testing.T) {
	sink, _, path := newTestSink(t)
	defer sink.Close()

	before := sink.file
	// max_file_mb=0 表示不按体积轮转。
	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: true, MaxFileMB: 0, KeepFiles: 3})
	if sink.file != before {
		t.Fatal("已打开的文件应只更新轮转参数，不应重建")
	}

	payload := strings.Repeat("y", 2<<20) // 2MB，超过原上限 1MB
	if _, err := sink.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Errorf("上限改成 0 后不应发生体积轮转，实际 err=%v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != len(payload) {
		t.Errorf("文件应完整收到本次内容，实际 %d 字节（期望 %d）", len(data), len(payload))
	}
}

// 已打开文件时改 keep_files：应只更新轮转参数（不重建文件），
// 且新份数在下次轮转时生效。
//
// 判据同样是行为差异：keep=1 时轮转会删除当前文件、不留备份；
// 若份数没被更新（仍是 3），会留下 path.1 备份。
func TestLogSinkApplyUpdatesKeepFilesWithoutReopeningFile(t *testing.T) {
	sink, _, path := newTestSink(t)
	defer sink.Close()

	before := sink.file
	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: true, MaxFileMB: 1, KeepFiles: 1})
	if sink.file != before {
		t.Fatal("已打开的文件应只更新轮转参数，不应重建")
	}

	payload := strings.Repeat("x", 2<<20) // 2MB，超过 1MB 上限，触发轮转
	if _, err := sink.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Errorf("keep=1 时轮转不应留下备份文件，实际 err=%v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != len(payload) {
		t.Errorf("轮转后当前文件应只含本次内容，实际 %d 字节（期望 %d）", len(data), len(payload))
	}
}

// applyReload 传非 nil sink 时，必须把新的日志配置推给它
// （窗口上限立即生效，log_to_file=false 时关闭文件）。
func TestApplyReload_PushesLogConfigToSink(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-x"},
		},
		Log: config.LogConfig{MaxLines: 77, LogToFile: false, MaxFileMB: 1, KeepFiles: 3},
	}
	reg := limiter.NewRegistry(time.Second)
	h := handler.NewProxyHandler(matcher.NewMatcher(cfg), reg, nil)
	sink, win, _ := newTestSink(t)
	defer sink.Close()

	applyReload(cfg, reg, h, sink)

	if len(win.maxLines) != 1 || win.maxLines[0] != 77 {
		t.Errorf("applyReload 应把新行数上限推给窗口，实际 %v", win.maxLines)
	}
	if sink.file != nil {
		t.Error("applyReload 应按 log_to_file=false 关闭文件日志")
	}
}
