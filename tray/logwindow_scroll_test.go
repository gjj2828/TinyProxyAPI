// tray/logwindow_scroll_test.go
//
// 本文件测试日志窗口的"滚动条 + 跟随底部 + 截断"集成行为。
//
// 一律使用裸 Win32 EDIT 控件作替身（newTestEdit），不走 walk 的消息循环：
// walk 的窗口只能在 FormBase.Run() 之后构造，单测进程里拿不到可用的日志窗口。
package tray

import (
	"fmt"
	"strings"
	"syscall"
	"testing"
)

// newTestLogWindow 造一个不带真实窗口、只有 EDIT 控件的 LogWindow。
func newTestLogWindow(t *testing.T, maxLines int) *LogWindow {
	t.Helper()
	return &LogWindow{edit: newTestEdit(t, true), maxLines: maxLines}
}

func TestAppendFollowsBottom(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 200; i++ {
		lw.AppendText("2026/11/05 12:00:00 a log line\r\n")
	}
	if !editIsAtBottom(lw.edit) {
		t.Error("追加后视口应自动跟随到底部")
	}
}

func TestAppendKeepsViewportWhenUserScrolledUp(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 200; i++ {
		lw.AppendText("2026/11/05 12:00:00 a log line\r\n")
	}
	editScrollToBottom(lw.edit)
	editScrollLines(lw.edit, -10)
	before := editFirstVisibleLine(lw.edit)
	topBefore := editGetLineText(lw.edit, before)

	lw.AppendText("2026/11/05 12:01:00 a newer log line\r\n")
	after := editFirstVisibleLine(lw.edit)
	if after != before {
		t.Errorf("用户上滚后追加不应移动视口：before=%d after=%d", before, after)
	}
	if got := editGetLineText(lw.edit, after); got != topBefore {
		t.Errorf("视口内容应保持不变：before=%q after=%q", topBefore, got)
	}
}

func TestAppendResumesFollowAfterScrollBackToBottom(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 200; i++ {
		lw.AppendText("2026/11/05 12:00:00 a log line\r\n")
	}
	editScrollLines(lw.edit, -10)
	editScrollToBottom(lw.edit)

	lw.AppendText("2026/11/05 12:01:00 a newer log line\r\n")
	if !editIsAtBottom(lw.edit) {
		t.Error("用户滚回底部后应恢复跟随")
	}
}

func TestAppendScrollsToBottomWhenWindowHidden(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 200; i++ {
		lw.AppendText("2026/11/05 12:00:00 a log line\r\n")
	}
	editScrollLines(lw.edit, -30)
	// 窗口隐藏（或最小化）：用户看不到内容，视口位置没有保留价值，
	// 下次打开应直接看到最新日志。
	lw.visibleFn = func() bool { return false }
	lw.AppendText("2026/11/05 12:01:00 a newer log line\r\n")
	if !editIsAtBottom(lw.edit) {
		t.Error("窗口隐藏时追加应把视口滚到底部")
	}
}

func TestAppendPreservesUserSelection(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	lw.AppendText("2026/11/05 12:00:00 first line\r\n")
	lw.AppendText("2026/11/05 12:00:01 second line\r\n")
	editSetSelection(lw.edit, 5, 12)
	s, e := editGetSelection(lw.edit)

	lw.AppendText("2026/11/05 12:00:02 third line\r\n")
	s2, e2 := editGetSelection(lw.edit)
	if s2 != s || e2 != e {
		t.Errorf("追加不应改变用户选区：(%d,%d) -> (%d,%d)", s, e, s2, e2)
	}
}

// TestTruncationDropsOldestAndKeepsNewest 锁定截断的核心语义：
// 超出上限后丢掉**最旧**的日志，最新的日志必须还在。
//
// 每条日志带序号，否则"最旧的"与"较新的"文本完全相同，根本无法区分谁被丢掉
// （最初的版本每行都是同一串文字，断言"最旧的应已丢弃"必然失败——
// 它测的其实是"还有没有一模一样的行"）。
func TestTruncationDropsOldestAndKeepsNewest(t *testing.T) {
	lw := newTestLogWindow(t, 20)
	for i := 0; i < 40; i++ {
		lw.AppendText(fmt.Sprintf("2026/11/05 12:00:00 line %03d\r\n", i))
	}
	lw.AppendText("2026/11/05 12:09:00 NEWEST\r\n")

	text := editGetText(lw.edit)
	if !strings.Contains(text, "NEWEST") {
		t.Error("最新的日志必须仍在控件里")
	}
	if strings.Contains(text, "line 000\r\n") {
		t.Error("最旧的日志应已被丢弃")
	}
	if !strings.Contains(text, "line 039\r\n") {
		t.Error("较新的日志不应被丢弃")
	}
	if got := editTextLength(lw.edit); got != lw.led.totalUTF16() {
		t.Errorf("控件文本长度 %d 应等于账本累计长度 %d", got, lw.led.totalUTF16())
	}
	if lw.led.lines > 20 {
		t.Errorf("截断后行数 %d 应不超过上限 20", lw.led.lines)
	}
}

func TestTruncationKeepsSameContentAtTop(t *testing.T) {
	lw := newTestLogWindow(t, 20)
	for i := 0; i < 40; i++ {
		lw.AppendText("2026/11/05 12:00:00 line\r\n")
	}
	editScrollToBottom(lw.edit)
	editScrollLines(lw.edit, -5)
	before := editFirstVisibleLine(lw.edit)
	topBefore := editGetLineText(lw.edit, before)

	lw.AppendText("2026/11/05 12:09:00 NEWEST\r\n")
	after := editFirstVisibleLine(lw.edit)
	if got := editGetLineText(lw.edit, after); got != topBefore {
		t.Errorf("截断后视口应停在同一段内容：before=%q after=%q", topBefore, got)
	}
}

func TestSetMaxLinesTruncatesImmediately(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 100; i++ {
		lw.AppendText("2026/11/05 12:00:00 line\r\n")
	}
	lw.SetMaxLines(10)
	if lw.led.lines > 10 {
		t.Errorf("SetMaxLines 后行数 %d 应不超过 10", lw.led.lines)
	}
	if got := editTextLength(lw.edit); got != lw.led.totalUTF16() {
		t.Errorf("控件长度 %d 应等于账本长度 %d", got, lw.led.totalUTF16())
	}
}

func TestAppendWithEmojiKeepsUtf16Accounting(t *testing.T) {
	lw := newTestLogWindow(t, 4)
	lw.AppendText("2026/11/05 12:00:00 😀😀 one\r\n")
	lw.AppendText("2026/11/05 12:00:01 😀 two\r\n")
	lw.AppendText("2026/11/05 12:00:02 three\r\n")
	lw.AppendText("2026/11/05 12:00:03 four\r\n")
	lw.AppendText("2026/11/05 12:00:04 five\r\n")

	if got := editTextLength(lw.edit); got != lw.led.totalUTF16() {
		t.Errorf("含 emoji 时控件长度 %d 应等于账本长度 %d", got, lw.led.totalUTF16())
	}
}

// TestTruncationShiftsViewportByRemovedDisplayLines 锁定截断后的视口补偿：
// 被裁掉的前缀有多少**显示行**，视口就要跟着上移多少，否则用户正在看的那段
// 内容会突然跳走（"日志窗口自己滚动了"）。
//
// 这里必须让被裁掉的内容足够多、且用户正看的段落足够靠后，否则裁剪后的内容
// 装不满一屏，视口会被控件钳位，测不出补偿量。
//
// 具体数字（每行 10 个 UTF-16 码元）：
//   - 上限 400 行；先写 400 行（不触发截断），内容 = 400 行；
//   - 滚到视口首行 = 250（即第 251 行）；
//   - 再追加一行 → 共 401 行，超限 → 账本按"丢到剩 200 行"裁掉最旧的 201 行；
//   - 视口应从 250 上移到 250-201 = 49，且那一行仍是原来的第 251 行。
func TestTruncationShiftsViewportByRemovedDisplayLines(t *testing.T) {
	lw := newTestLogWindow(t, 400)
	for i := 0; i < 400; i++ {
		lw.AppendText(fmt.Sprintf("line %03d\r\n", i))
	}
	editScrollToLine(lw.edit, 250)
	before := editFirstVisibleLine(lw.edit)
	if before != 250 {
		t.Fatalf("视口首行应为 250，实际 %d", before)
	}
	topBefore := editGetLineText(lw.edit, before)
	if topBefore != "line 250" {
		t.Fatalf("视口首行应为 \"line 250\"，实际 %q", topBefore)
	}

	lw.AppendText("line 400\r\n")

	after := editFirstVisibleLine(lw.edit)
	if after != 49 {
		t.Errorf("截断后视口首行应为 49（250 上移 201 行），实际 %d", after)
	}
	if got := editGetLineText(lw.edit, after); got != topBefore {
		t.Errorf("截断后视口应停在同一段内容：before=%q after=%q", topBefore, got)
	}
}

// TestTruncationShiftsSelection 锁定截断后选区的位置补偿：
// 落在被删区间之外的选区整体前移"被删长度"，落在被删区间之内的选区失效。
func TestTruncationShiftsSelection(t *testing.T) {
	lw := newTestLogWindow(t, 400)
	for i := 0; i < 400; i++ {
		lw.AppendText(fmt.Sprintf("line %03d\r\n", i))
	}
	// 选中最后一行行首的 4 个字符（"line"）。每行 10 个 UTF-16 码元，
	// 最后一行（"line 399\r\n"）的起点是 399*10。
	editSetSelection(lw.edit, 399*10, 399*10+4)
	selBefore := selectedText(lw.edit)
	if selBefore != "line" {
		t.Fatalf("选区内容应为 \"line\"，实际 %q", selBefore)
	}

	lw.AppendText("line 400\r\n")

	selAfter := selectedText(lw.edit)
	if selAfter != selBefore {
		t.Errorf("截断后选区内容应保持不变：before=%q after=%q", selBefore, selAfter)
	}
	s, e := editGetSelection(lw.edit)
	if wantS, wantE := 399*10-201*10, 399*10+4-201*10; s != wantS || e != wantE {
		t.Errorf("截断后选区应整体前移 201 行：期望 (%d,%d)，实际 (%d,%d)", wantS, wantE, s, e)
	}
}

// selectedText 返回当前选中的文本。
func selectedText(e editor) string {
	units := editGetTextUnits(e)
	s, en := editGetSelection(e)
	if s < 0 || en > len(units) || s > en {
		return ""
	}
	return syscall.UTF16ToString(units[s:en])
}
