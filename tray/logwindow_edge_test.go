//go:build windows

// tray/logwindow_edge_test.go
//
// 本文件覆盖日志窗口的边界用例（评审要求补齐的 Review Focus 3）：
//
//  1. 单条日志本身超过 max_lines；
//  2. 日志消息里带嵌入换行。
//
// 两条都必须落在**窗口级**（真实 EDIT 控件 + 真实账本）上：只在账本层测，
// 覆盖不到"账本算出的截断长度与控件实际内容是否对得上"。
package tray

import (
	"fmt"
	"strings"
	"testing"
)

// TestSingleLogLongerThanMaxLinesKeepsWindowIntact 锁定「单条日志超过上限」的行为。
//
// 规格：单条记录的硬行数超过 max_lines 时**保留该条**（窗口短暂超限），
// 不能因为"要裁剪"就把窗口清空、也不能错位删除别的内容。
//
// 断言：
//   - 窗口没有被清空（内容仍在）；
//   - 最后一条记录仍在账本里；
//   - 控件长度 == 账本累计长度（守恒）；
//   - 视口没有越界。
func TestSingleLogLongerThanMaxLinesKeepsWindowIntact(t *testing.T) {
	lw := newTestLogWindow(t, 5)

	// 一条占 8 个硬行数的日志（远超上限 5 行）。
	var sb strings.Builder
	for i := 0; i < 7; i++ {
		sb.WriteString(fmt.Sprintf("part %d of a very long single log entry\r\n", i))
	}
	sb.WriteString("TAIL\r\n")
	long := sb.String()

	lw.AppendText(long)

	text := editGetText(lw.edit)
	if text == "" {
		t.Fatal("超长单条日志之后窗口不应被清空")
	}
	if !strings.Contains(text, "TAIL") {
		t.Error("超长单条日志的内容不应被删除")
	}
	if lw.led.count() != 1 {
		t.Errorf("账本应仍有这 1 条记录，实际 %d 条", lw.led.count())
	}
	if lw.led.lines != 8 {
		t.Errorf("这条记录应占 8 个硬行数，实际 %d", lw.led.lines)
	}
	if got, want := editTextLength(lw.edit), lw.led.totalUTF16(); got != want {
		t.Errorf("控件长度 %d 应等于账本累计长度 %d", got, want)
	}
	if first, lines := editFirstVisibleLine(lw.edit), editLineCount(lw.edit); first < 0 || first >= lines {
		t.Errorf("视口首行 %d 越界（控件共 %d 行）", first, lines)
	}
}

// TestSingleLogLongerThanMaxLinesIsDroppedOnNextEntry 锁定「超长的那条在下一条
// 日志到来时被整条丢弃」，且丢弃后仍然守恒。
//
// 规格：单条记录超过上限时保留它；下一条记录到来时它就成了"最旧的一条"，
// 按整条丢弃（不拆分记录，以免破坏内容）。
func TestSingleLogLongerThanMaxLinesIsDroppedOnNextEntry(t *testing.T) {
	lw := newTestLogWindow(t, 5)

	var sb strings.Builder
	for i := 0; i < 7; i++ {
		sb.WriteString(fmt.Sprintf("part %d of a very long single log entry\r\n", i))
	}
	lw.AppendText(sb.String())
	lw.AppendText("next entry\r\n")

	text := editGetText(lw.edit)
	if strings.Contains(text, "part 0 of a very long") {
		t.Error("下一条日志到来后，超长的那条应被整条丢弃")
	}
	if !strings.Contains(text, "next entry") {
		t.Error("最新的日志应仍在窗口里")
	}
	if got, want := editTextLength(lw.edit), lw.led.totalUTF16(); got != want {
		t.Errorf("控件长度 %d 应等于账本累计长度 %d", got, want)
	}
	if lw.led.lines > lw.maxLines {
		t.Errorf("截断后行数 %d 不应超过上限 %d", lw.led.lines, lw.maxLines)
	}
}

// TestEmbeddedNewlinesCountAsHardLines 锁定「日志消息里带嵌入换行」的计量与截断。
//
// 规格：记录内含嵌入换行 → 按**硬行数**计量、按**整条**丢弃。
//
// 断言：
//   - 一条含 3 个换行的消息占 3 个硬行数；
//   - 控件里确实渲染成 3 行（不是 1 行）；
//   - 累计超过上限后按整条丢弃（嵌入换行的那条被丢弃，而不是被拆开）；
//   - 丢弃后控件长度 == 账本累计长度（守恒）；
//   - 视口没有越界。
func TestEmbeddedNewlinesCountAsHardLines(t *testing.T) {
	lw := newTestLogWindow(t, 10)

	lw.AppendText("multi\nline\nentry\n")
	if lw.led.lines != 3 {
		t.Errorf("含 2 个嵌入换行的消息应占 3 个硬行数，实际 %d", lw.led.lines)
	}
	if got := editLineCount(lw.edit); got != 4 {
		// 3 行正文 + 行尾 CRLF 之后的空行（EDIT 控件把结尾的换行也算一行）。
		t.Errorf("控件里应渲染成 4 个显示行（3 行正文 + 结尾空行），实际 %d", got)
	}

	// 再补 8 条单行日志，累计 3 + 8 = 11 个硬行数 > 上限 10 → 触发截断。
	for i := 0; i < 8; i++ {
		lw.AppendText(fmt.Sprintf("plain %02d\r\n", i))
	}

	if lw.led.lines > lw.maxLines {
		t.Errorf("截断后行数 %d 不应超过上限 %d", lw.led.lines, lw.maxLines)
	}
	text := editGetText(lw.edit)
	if strings.Contains(text, "multi") {
		t.Error("含嵌入换行的那条应被整条丢弃，而不是被拆开保留")
	}
	if !strings.Contains(text, "plain 07") {
		t.Error("最新的日志应仍在窗口里")
	}
	if got, want := editTextLength(lw.edit), lw.led.totalUTF16(); got != want {
		t.Errorf("控件长度 %d 应等于账本累计长度 %d", got, want)
	}
	if first, lines := editFirstVisibleLine(lw.edit), editLineCount(lw.edit); first < 0 || first >= lines {
		t.Errorf("视口首行 %d 越界（控件共 %d 行）", first, lines)
	}
}
