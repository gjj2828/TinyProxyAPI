//go:build windows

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
	"unicode/utf16"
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

// TestEditReplaceSelWithNUL 覆盖"字符串含 NUL"这条分支。
//
// EM_REPLACESEL 要求 lParam 指向 **NUL 结尾**的 UTF-16 字符串。若缓冲没有终止 0，
// 控件会越过缓冲末尾继续读堆内存，把垃圾字符插进控件文本
// （评审探针曾观察到文本被污染成 "abZZZZZZര)"）。
//
// 断言：写 "a\x00b" 之后控件里的文本**恰好是 "a"**，没有多余字符，
// 也没有越界读进来的内容；再写一次正常文本仍然正常。
func TestEditReplaceSelWithNUL(t *testing.T) {
	e := newTestEdit(t, true)

	editReplaceSel(e, "a\x00b")
	if got := editGetText(e); got != "a" {
		t.Errorf("含 NUL 的字符串应被截断到第一个 NUL 之前，控件文本应为 \"a\"，实际 %q", got)
	}
	if got := editTextLength(e); got != 1 {
		t.Errorf("控件文本长度应为 1，实际 %d", got)
	}

	// 同一分支之后再写正常文本仍然正常。
	editReplaceSel(e, "ok")
	if got := editGetText(e); got != "aok" {
		t.Errorf("再次写入正常文本后控件内容应为 \"aok\"，实际 %q", got)
	}
}

// TestEditUTF16IsNULTerminated 直接锁定缓冲的构造规则。
//
// 这条比集成测试更硬：集成测试能否失败取决于缓冲后面的堆内存是不是 0
// （实测常常是 0，于是漏掉终止 0 也测不出来）；而这里断言的是构造规则本身。
func TestEditUTF16IsNULTerminated(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []uint16
	}{
		{"普通文本", "ok", []uint16{'o', 'k', 0}},
		{"含 NUL 截断", "a\x00b", []uint16{'a', 0}},
		{"以 NUL 开头", "\x00ab", []uint16{0}},
		{"空串", "", []uint16{0}},
		{"非 BMP 占两个码元", "😀", []uint16{0xD83D, 0xDE00, 0}},
	}
	for _, c := range cases {
		got := editUTF16(c.in)
		// 前 want 长度个码元必须逐个相等（含终止 0）。
		if len(got) < len(c.want) {
			t.Errorf("%s：缓冲太短：got=%v want 前 %d 个为 %v", c.name, got, len(c.want), c.want)
			continue
		}
		for i, w := range c.want {
			if got[i] != w {
				t.Errorf("%s：第 %d 个码元应为 %#x，实际 %#x（缓冲 %v）", c.name, i, w, got[i], got)
				break
			}
		}
		// 终止 0 之后必须全是 0：控件万一越界读，读到的也只会是 0。
		for i := len(c.want); i < len(got); i++ {
			if got[i] != 0 {
				t.Errorf("%s：终止 0 之后必须是 0，第 %d 个码元为 %#x（缓冲 %v）", c.name, i, got[i], got)
				break
			}
		}
	}
}

// TestEditTextLengthCountsUTF16Units 锁定长度以 **UTF-16 码元**计。
//
// emoji 等非 BMP 字符在 UTF-16 里占 2 个码元。这是 Task 5 里
// "控件长度 == 账本 UTF-16 长度"守恒的基础：账本按 UTF-16 码元截断，
// 控件长度也必须按码元算，两者才相等。
func TestEditTextLengthCountsUTF16Units(t *testing.T) {
	e := newTestEdit(t, true)

	editReplaceSel(e, "a😀b")
	// "a" + emoji(2 码元) + "b" = 4 个码元，3 个码点。
	if got := editTextLength(e); got != 4 {
		t.Errorf("文本长度应按 UTF-16 码元计为 4，实际 %d", got)
	}
	if got := len(utf16.Encode([]rune("a😀b"))); got != 4 {
		t.Errorf("对照：UTF-16 码元数应为 4，实际 %d", got)
	}
	if got := editGetText(e); got != "a😀b" {
		t.Errorf("控件文本应原样为 \"a😀b\"，实际 %q", got)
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

// TestEditGetLineTextWithSoftWrap 覆盖软换行（控件宽度不够而折行）时的取行行为。
//
// editGetLineText 的单位是**显示行**：软换行会把一条硬行拆成若干显示行，
// 每段各自返回，依次拼接即为该硬行原文（折行处可能吞掉一个空格，
// 因此断言时去掉空白再比较）。
func TestEditGetLineTextWithSoftWrap(t *testing.T) {
	e := newTestEdit(t, true)
	words := make([]string, 0, 60)
	for i := 0; i < 60; i++ {
		words = append(words, fmt.Sprintf("w%02d", i))
	}
	line := strings.Join(words, " ")
	editReplaceSel(e, line+"\r\n")

	lines := editLineCount(e)
	if lines < 2 {
		t.Fatalf("这一行应该被软换行拆成多段，实际显示行数 %d", lines)
	}
	var joined strings.Builder
	for i := 0; i < lines; i++ {
		joined.WriteString(editGetLineText(e, i))
	}
	if got, want := strings.ReplaceAll(joined.String(), " ", ""), strings.ReplaceAll(line, " ", ""); got != want {
		t.Errorf("各显示行片段拼接后应还原原文：\n got=%q\nwant=%q", got, want)
	}
}

// TestEditSelection 覆盖选区的读写，并锁定 editGetSelection 是**纯读**。
//
// 这条性质是 Task 5「用户正在选中文本时新日志到来，选区内容与位置都不能被抢走」
// 的前提：如果 editGetSelection 内部发过 EM_SETSEL（无论 (-1,-1) 还是 (0,-1)），
// 用户的选区会被清掉，两边读到的都是 (0, 文本长度)，断言恒成立——测试假通过。
func TestEditSelection(t *testing.T) {
	e := newTestEdit(t, true)
	// 文本要足够长，避免选区端点被控件钳位到文本末尾。
	editReplaceSel(e, "hello world, this is a log line")

	// 1. 设好选区后，读出来必须就是那个选区。
	editSetSelection(e, 5, 12)
	start, end := editGetSelection(e)
	if start != 5 || end != 12 {
		t.Errorf("选区 (5,12) 应被原样读回，实际 (%d,%d)", start, end)
	}

	// 2. 读选区不得改变选区。
	var rawStart, rawEnd uint32
	e.SendMessage(win.EM_GETSEL, uintptr(unsafe.Pointer(&rawStart)), uintptr(unsafe.Pointer(&rawEnd)))
	if rawStart != 5 || rawEnd != 12 {
		t.Errorf("editGetSelection 之后选区应仍是 (5,12)，实际 (%d,%d)——它必须是纯读",
			rawStart, rawEnd)
	}

	// 3. 没有选中文本时返回光标位置（start == end），而不是"选中全部"。
	editSetSelection(e, 3, 3)
	start, end = editGetSelection(e)
	if start != end {
		t.Errorf("无选中文本时 start 应等于 end（光标位置），实际 (%d,%d)", start, end)
	}
	if start == 0 && end == int(editTextLength(e)) {
		t.Errorf("无选中文本时不应返回 (0,%d) 这种选中全部，实际 (%d,%d)",
			editTextLength(e), start, end)
	}
}
