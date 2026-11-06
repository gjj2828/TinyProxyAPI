// tray/editwin_test.go
//
// 本文件测试 EDIT 控件的 Win32 原语。测试一律使用**裸 Win32 EDIT 控件**
// 作替身，不走 walk 的消息循环：walk 的窗口只能在 FormBase.Run() 之后构造，
// 单测进程里拿不到可用的日志窗口。
//
// 之所以要在真实控件上验证，是因为本任务面对的三个根因全都是"静默失败"：
// 样式少一个 WS_VSCROLL 就拿不到滚动信息、文本超上限就被悄悄丢弃、
// 视口位置被控件自己偷偷挪走——都不会报错，只有断言能发现。
package tray

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"github.com/lxn/win"
)

var editProbeClassOnce sync.Once
var editProbeClassName *uint16

func ensureEditProbeClass(t *testing.T) {
	t.Helper()
	editProbeClassOnce.Do(func() {
		editProbeClassName = utf16Ptr(t, "TinyProxyAPIEditProbe")
		var wc win.WNDCLASSEX
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		wc.LpfnWndProc = syscall.NewCallback(probeWndProc)
		wc.HInstance = win.GetModuleHandle(nil)
		wc.LpszClassName = editProbeClassName
		if win.RegisterClassEx(&wc) == 0 {
			t.Fatal("RegisterClassEx failed")
		}
	})
}

func newTestEdit(t *testing.T, withVScroll bool) editor {
	t.Helper()
	// 必须把测试固定在一个 OS 线程上。
	//
	// Go 的 goroutine 会在调用之间迁移到别的 OS 线程，而 Win32 窗口属于创建它
	// 那个线程：跨线程 SendMessage 会把消息投到目标线程的消息队列里等它处理，
	// 可 Go 的 M 阻塞在调度器里、从不泵 Win32 消息，于是 SendMessage 永远等下去
	// ——表现为测试随机挂在 SendMessage 上（实测约 1/3 概率，与文本量无关）。
	// LockOSThread 让创建窗口与后续发消息始终落在同一个线程上。
	//
	// 清理按注册的逆序执行：Unlock 注册在最前，因此最后才执行。
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)

	ensureEditProbeClass(t)

	parent := win.CreateWindowEx(
		0, editProbeClassName, utf16Ptr(t, "parent"),
		win.WS_OVERLAPPEDWINDOW,
		-3000, -3000, 1000, 800, 0, 0, win.GetModuleHandle(nil), nil)
	if parent == 0 {
		t.Fatal("CreateWindowEx parent failed")
	}
	t.Cleanup(func() { win.DestroyWindow(parent) })

	style := uint32(win.WS_CHILD | win.WS_VISIBLE | win.WS_TABSTOP |
		win.ES_MULTILINE | win.ES_WANTRETURN | win.ES_READONLY)
	if withVScroll {
		style |= win.WS_VSCROLL
	}
	h := win.CreateWindowEx(win.WS_EX_CLIENTEDGE, utf16Ptr(t, "EDIT"), nil,
		style, 0, 0, 900, 700, parent, 0, win.GetModuleHandle(nil), nil)
	if h == 0 {
		t.Fatal("CreateWindowEx EDIT failed")
	}
	t.Cleanup(func() { win.DestroyWindow(h) })

	// 解除默认的 30000 字符上限，否则写超过 30000 码元时新内容被静默丢弃
	win.SendMessage(h, win.EM_SETLIMITTEXT, 0xFFFFFFFF, 0)
	return rawEdit(h)
}

func TestEditScrollInfoRequiresVScroll(t *testing.T) {
	withBar := newTestEdit(t, true)
	noBar := newTestEdit(t, false)

	var si win.SCROLLINFO
	si.CbSize = uint32(unsafe.Sizeof(si))
	si.FMask = win.SIF_ALL
	if !win.GetScrollInfo(withBar.Handle(), win.SB_VERT, &si) {
		t.Fatal("带 WS_VSCROLL 的控件 GetScrollInfo 应成功")
	}
	if win.GetScrollInfo(noBar.Handle(), win.SB_VERT, &si) {
		t.Error("没有 WS_VSCROLL 的控件 GetScrollInfo 应失败——这正是本次要修的根因")
	}
}

func TestEditScrollLinesMovesViewport(t *testing.T) {
	e := newTestEdit(t, true)
	for i := 0; i < 200; i++ {
		editReplaceSel(e, "line\r\n")
	}
	editScrollToBottom(e)
	before := editFirstVisibleLine(e)

	editScrollLines(e, -3)
	if after := editFirstVisibleLine(e); after >= before {
		t.Errorf("向上滚动 3 行后 first 应变小：before=%d after=%d", before, after)
	}
	// 离开底部后，"贴底"判定必须跟着变 false，否则"跟随底部"会永远生效。
	if editIsAtBottom(e) {
		t.Error("向上滚动离开底部后不应再判定为贴底")
	}
}

func TestEditScrollToBottom(t *testing.T) {
	e := newTestEdit(t, true)
	for i := 0; i < 200; i++ {
		editReplaceSel(e, "line\r\n")
	}
	editScrollLines(e, -50)
	editScrollToBottom(e)
	if !editIsAtBottom(e) {
		t.Error("滚到底后应处于贴底状态")
	}
}

func TestEditSetLimitTextAllowsMoreThanDefaultLimit(t *testing.T) {
	e := newTestEdit(t, true)
	for i := 0; i < 1000; i++ {
		editReplaceSel(e, fmt.Sprintf("line %04d a log line that is long enough to matter\r\n", i))
	}
	if got := editTextLength(e); got <= 30000 {
		t.Errorf("文本长度 %d 应超过默认的 30000 上限", got)
	}
	// 关键断言：默认 30000 上限下，写超限的新内容会被静默丢弃，控件里留下的是旧内容。
	if !strings.Contains(editGetText(e), "line 0999") {
		t.Error("最新的第 1000 条应仍在控件里（默认 30000 字符上限会把它静默丢弃）")
	}
}

// TestEditIsAtBottomWithoutVScroll 锁定"无法判定即视为在底部"的安全默认。
//
// 没有 WS_VSCROLL 时 GetScrollInfo 失败，此时控件根本没有滚动条，
// 谈不上"离底部多远"；把无法判定当作在底部，行为退化成"总是跟随"，
// 正好是加滚动条之前的既有行为。
func TestEditIsAtBottomWithoutVScroll(t *testing.T) {
	e := newTestEdit(t, false)
	if !editIsAtBottom(e) {
		t.Error("没有 WS_VSCROLL 时无法判定滚动位置，应返回 true（总是跟随）")
	}
}

// TestEditScrollToLine 覆盖相对滚动到指定显示行。
func TestEditScrollToLine(t *testing.T) {
	e := newTestEdit(t, true)
	for i := 0; i < 200; i++ {
		editReplaceSel(e, fmt.Sprintf("line %04d\r\n", i))
	}
	editScrollToBottom(e)

	editScrollToLine(e, 10)
	if got := editFirstVisibleLine(e); got != 10 {
		t.Errorf("滚动到第 10 行后 first visible 应为 10，实际 %d", got)
	}
	// 相对滚动的相对量：目标行小于当前可见行时应向上滚。
	editScrollToLine(e, 3)
	if got := editFirstVisibleLine(e); got != 3 {
		t.Errorf("向上相对滚动到第 3 行后 first visible 应为 3，实际 %d", got)
	}
}

// TestEditLineCountAndGetLineText 覆盖显示行计数与取行文本。
//
// EM_GETLINECOUNT 返回的是**显示行**数（软换行之后的行数），
// 与硬行数不是一回事。
func TestEditLineCountAndGetLineText(t *testing.T) {
	e := newTestEdit(t, true)
	for i := 0; i < 5; i++ {
		editReplaceSel(e, fmt.Sprintf("row %d\r\n", i))
	}
	if got := editLineCount(e); got < 5 {
		t.Errorf("显示行数应至少为 5，实际 %d", got)
	}
	if got := editGetLineText(e, 0); !strings.HasPrefix(got, "row 0") {
		t.Errorf("第 0 行文本应以 \"row 0\" 开头，实际 %q", got)
	}
}

// TestEditSelection 覆盖选区的读写。
//
// editGetSelection 会先把选区移到"全部"再取 EM_GETSEL，
// 因此返回的是"全文被选中"这一状态下的选区。
func TestEditSelection(t *testing.T) {
	e := newTestEdit(t, true)
	editReplaceSel(e, "hello world")

	editSetSelection(e, 0, 5)
	start, end := editGetSelection(e)
	if start != 0 || end != int(editTextLength(e)) {
		t.Errorf("选中全部后，selection 应为 (0,%d)，实际 (%d,%d)",
			editTextLength(e), start, end)
	}
}
