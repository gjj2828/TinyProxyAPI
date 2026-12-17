//go:build windows

package tray

import (
	"syscall"
	"testing"
	"unsafe"

	"github.com/lxn/win"
)

func TestToCRLF(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"lone LF", "a\nb\n", "a\r\nb\r\n"},
		{"CRLF kept", "a\r\nb\r\n", "a\r\nb\r\n"},
		{"mixed", "a\nb\r\nc\r", "a\r\nb\r\nc\r\n"},
		{"no newline", "abc", "abc"},
		{"empty", "", ""},
		{"double LF", "a\n\nb", "a\r\n\r\nb"},
	}
	for _, c := range cases {
		if got := toCRLF(c.in); got != c.want {
			t.Errorf("%s: toCRLF(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// TestAppendTextNormalizesNewlines 锁定 AppendText 的生产路径：
// 写进控件的必须是 CRLF，不能是 lone LF。
//
// 这条测试直接断言控件里的实际内容——若把 toCRLF 从 AppendText 里去掉，
// 它会失败。（早期版本的测试只测 toCRLF 本身，回退修复后依然通过，
// 等于没覆盖到生产路径。）
//
// 控件用裸 Win32 EDIT 替身（newTestEdit），而不是 walk.TextEdit：
// walk 的窗口只能在消息循环启动后构造，单测进程里拿不到可用的日志窗口。
// 标准 EDIT 与 walk.TextEdit 是同一个窗口类（"EDIT"）与同一组样式，行为一致。
func TestAppendTextNormalizesNewlines(t *testing.T) {
	lw := &LogWindow{edit: newTestEdit(t, true)}

	// Go log 包每条记录的行尾是 lone LF
	lw.AppendText("2026/11/04 16:45:57 server listening on :3178\n")
	if want := "2026/11/04 16:45:57 server listening on :3178\r\n"; editGetText(lw.edit) != want {
		t.Errorf("AppendText wrote %q, want %q", editGetText(lw.edit), want)
	}

	// 已经带 CRLF 的文本不应被二次处理成 "\r\r\n"：
	// 控件里应是两条日志首尾相接，各占一行。
	lw.AppendText("2026/11/04 16:47:20 reloading config...\r\n")
	want := "2026/11/04 16:45:57 server listening on :3178\r\n" +
		"2026/11/04 16:47:20 reloading config...\r\n"
	if got := editGetText(lw.edit); got != want {
		t.Errorf("AppendText wrote %q, want %q", got, want)
	}
}

// TestNormalizedTextRendersAsSeparateLines 锁定修复的核心效果：
// 经 toCRLF 规范化后写入 EDIT 控件，文本必须真的渲染成多行。
//
// 这里不用 walk 的 TextEdit，而是直接用标准 EDIT 控件：
// walk 的窗口只能在消息循环启动后构造，单测进程里拿不到可用的日志窗口
// （同 logwindow_test.go 里的说明）。标准 EDIT 与 walk.TextEdit 是同一个
// 窗口类（"EDIT"）与同一组样式，行为一致。
func TestNormalizedTextRendersAsSeparateLines(t *testing.T) {
	className := utf16Ptr(t, "TinyProxyAPINewlineProbe")

	var wc win.WNDCLASSEX
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	wc.LpfnWndProc = syscall.NewCallback(probeWndProc)
	wc.HInstance = win.GetModuleHandle(nil)
	wc.LpszClassName = className
	if win.RegisterClassEx(&wc) == 0 {
		t.Fatal("RegisterClassEx failed")
	}

	parent := win.CreateWindowEx(
		0, className, utf16Ptr(t, "parent"),
		win.WS_OVERLAPPEDWINDOW,
		-3000, -3000, 1000, 800, 0, 0, wc.HInstance, nil)
	if parent == 0 {
		t.Fatal("CreateWindowEx parent failed")
	}
	defer win.DestroyWindow(parent)

	newEdit := func() win.HWND {
		h := win.CreateWindowEx(
			win.WS_EX_CLIENTEDGE, utf16Ptr(t, "EDIT"), nil,
			win.WS_CHILD|win.WS_VISIBLE|win.WS_TABSTOP|win.ES_MULTILINE|win.ES_WANTRETURN,
			0, 0, 900, 700, parent, 0, wc.HInstance, nil)
		if h == 0 {
			t.Fatal("CreateWindowEx EDIT failed")
		}
		return h
	}

	// displayLines 数的是**显示行**（含软换行），用 EM_LINEFROMCHAR 逐字符定位，
	// 与屏幕上的实际渲染一致。EM_GETLINECOUNT 在 lone LF 下计数不准，不能用。
	displayLines := func(h win.HWND) int {
		n := int(win.SendMessage(h, win.WM_GETTEXTLENGTH, 0, 0))
		buf := make([]uint16, n+1)
		got := int(win.SendMessage(h, win.WM_GETTEXT, uintptr(len(buf)),
			uintptr(unsafe.Pointer(&buf[0]))))
		text := syscall.UTF16ToString(buf[:got])
		line := -1
		lines := 0
		for i := range text {
			l := int(win.SendMessage(h, win.EM_LINEFROMCHAR, uintptr(i), 0))
			if l != line {
				lines++
				line = l
			}
		}
		return lines
	}

	insert := func(text string) win.HWND {
		h := newEdit()
		win.SendMessage(h, win.EM_REPLACESEL, 0,
			uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(text))))
		return h
	}

	// 真实日志形态：Go log 包每条记录一行，行尾是 lone LF。
	logText := "2026/11/04 16:45:57 server listening on :3178\n" +
		"2026/11/04 16:47:20 reloading config...\n" +
		"2026/11/04 16:47:20 config reloaded successfully\n"
	const wantLines = 3

	h := insert(toCRLF(logText))
	defer win.DestroyWindow(h)
	if got := displayLines(h); got != wantLines {
		t.Errorf("normalized log rendered as %d lines, want %d", got, wantLines)
	}

	// 反向对照：不规范化时，lone LF 不会产生换行（这正是本 bug 的根因）。
	// 若某个 Windows 版本改变了这一行为，此断言会失败并提示重新评估修复方式。
	hRaw := insert(logText)
	defer win.DestroyWindow(hRaw)
	if got := displayLines(hRaw); got >= wantLines {
		t.Errorf("raw lone-LF log rendered as %d lines (expected < %d); "+
			"the OS may now handle lone LF as a line break, re-evaluate toCRLF",
			got, wantLines)
	}
}
