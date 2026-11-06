package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/logfile"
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

func TestLogSinkFileFailureFallsBackToWindowOnly(t *testing.T) {
	sink, win, _ := newTestSink(t)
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
	if sink.file != nil {
		t.Error("文件写失败后应放弃文件日志")
	}
	if !strings.Contains(strings.Join(win.texts, ""), "log file write failed") {
		t.Errorf("应向窗口报告文件写失败，实际 %q", win.texts)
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
