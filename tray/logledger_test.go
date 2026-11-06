package tray

import (
	"strings"
	"testing"
)

func TestUtf16LenCountsCodeUnits(t *testing.T) {
	if got := utf16Len("abc"); got != 3 {
		t.Errorf("utf16Len(abc)=%d, want 3", got)
	}
	if got := utf16Len("😀"); got != 2 {
		t.Errorf("utf16Len(😀)=%d, want 2（增补平面字符占 2 个码元）", got)
	}
	if got := utf16Len("a\r\n"); got != 3 {
		t.Errorf("utf16Len(a\\r\\n)=%d, want 3", got)
	}
}

func TestHardLines(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"a\r\n", 1}, {"a\r\nb\r\n", 2}, {"abc", 1}, {"a\r\nb\r\nc\r\n", 3},
	}
	for _, c := range cases {
		if got := hardLines(c.in); got != c.want {
			t.Errorf("hardLines(%q)=%d, want %d", c.in, got, c.want)
		}
	}
}

func TestLedgerAppendAccounting(t *testing.T) {
	var l ledger
	l.append("line one\r\n")
	l.append("line two\r\n")
	if l.count() != 2 {
		t.Errorf("count=%d, want 2", l.count())
	}
	if l.lines != 2 {
		t.Errorf("lines=%d, want 2", l.lines)
	}
	if l.totalUTF16() != utf16Len("line one\r\nline two\r\n") {
		t.Errorf("totalUTF16=%d 不等于实际写入长度", l.totalUTF16())
	}
}

func TestLedgerTrimDropsOldestHalf(t *testing.T) {
	var l ledger
	for i := 0; i < 30; i++ {
		l.append(strings.Repeat("x", 10) + "\r\n")
	}
	cut, dropped, ok := l.trim(20)
	if !ok {
		t.Fatal("lines(30) > maxLines(20) 时应触发截断")
	}
	if dropped != 20 {
		t.Errorf("dropped=%d, want 20（保留到 maxLines/2=10 行）", dropped)
	}
	if cut != 20*12 {
		t.Errorf("cut=%d, want %d", cut, 20*12)
	}
	if l.lines != 10 {
		t.Errorf("截断后 lines=%d, want 10", l.lines)
	}
	if l.count() != 10 {
		t.Errorf("截断后 count=%d, want 10", l.count())
	}
}

func TestLedgerTrimNoopWhenUnderLimit(t *testing.T) {
	var l ledger
	l.append("a\r\n")
	if _, _, ok := l.trim(10); ok {
		t.Error("未超限时不应截断")
	}
	if _, _, ok := l.trim(0); ok {
		t.Error("maxLines=0（不限制）时不应截断")
	}
}

func TestLedgerTrimNeverDropsLastRecord(t *testing.T) {
	var l ledger
	l.append(strings.Repeat("y", 40) + "\r\n") // 单条记录的硬行数只有 1
	if _, _, ok := l.trim(3); ok {
		t.Error("未超限时不应截断")
	}
	if l.count() != 1 {
		t.Errorf("count=%d, want 1", l.count())
	}
}

func TestLedgerTrimNextRecordDropsOversizedOne(t *testing.T) {
	var l ledger
	// 这条记录的硬行数（5 行）本身就超过 maxLines=3，
	// 规格书规定：此时保留该条（窗口行数短暂超限），下一条日志到来时再裁。
	l.append("l1\r\nl2\r\nl3\r\nl4\r\nl5\r\n")
	l.append("small\r\n")
	_, dropped, ok := l.trim(3)
	if !ok {
		t.Fatal("下一条日志到来时应触发截断")
	}
	if dropped != 1 {
		t.Errorf("dropped=%d, want 1", dropped)
	}
	if l.count() != 1 {
		t.Errorf("count=%d, want 1", l.count())
	}
	if l.lines != 1 {
		t.Errorf("lines=%d, want 1", l.lines)
	}
}

// 以下用例覆盖 brief 未直接给出、但实现必须自洽的部分。

func TestLedgerTrimUnderLimitKeepsEveryRecord(t *testing.T) {
	var l ledger
	for i := 0; i < 5; i++ {
		l.append("a\r\n")
	}
	if _, _, ok := l.trim(10); ok {
		t.Error("未超限时不应截断")
	}
	if l.count() != 5 {
		t.Errorf("count=%d, want 5", l.count())
	}
	if l.lines != 5 {
		t.Errorf("lines=%d, want 5", l.lines)
	}
}

func TestLedgerEmbeddedNewlinesCountAsHardLines(t *testing.T) {
	var l ledger
	l.append("a\r\nb\r\nc\r\n")
	if l.lines != 3 {
		t.Errorf("lines=%d, want 3（嵌入换行按硬行数计量）", l.lines)
	}
}

func TestLedgerTrimEmbeddedNewlinesDropsWholeRecord(t *testing.T) {
	var l ledger
	l.append("a\r\nb\r\nc\r\n")
	l.append("x\r\n")
	cut, dropped, ok := l.trim(2)
	if !ok {
		t.Fatal("硬行数超限时应触发截断")
	}
	if dropped != 1 {
		t.Errorf("dropped=%d, want 1", dropped)
	}
	if cut != utf16Len("a\r\nb\r\nc\r\n") {
		t.Errorf("cut=%d, want %d", cut, utf16Len("a\r\nb\r\nc\r\n"))
	}
	if l.lines != 1 {
		t.Errorf("截断后 lines=%d, want 1", l.lines)
	}
	if l.count() != 1 {
		t.Errorf("截断后 count=%d, want 1", l.count())
	}
}

func TestLedgerTrimCutCountsUTF16Units(t *testing.T) {
	var l ledger
	l.append("😀\r\n") // emoji 占 2 个码元，CRLF 占 2 个
	l.append("b\r\n")
	cut, dropped, ok := l.trim(1)
	if !ok {
		t.Fatal("行数超限时应触发截断")
	}
	if dropped != 1 {
		t.Errorf("dropped=%d, want 1", dropped)
	}
	if cut != 4 {
		t.Errorf("cut=%d, want 4（😀 占 2 个码元 + CRLF 占 2 个）", cut)
	}
}

func TestLedgerTrimCutIsUTF16OfDroppedPrefix(t *testing.T) {
	var l ledger
	l.append("l1\r\nl2\r\nl3\r\nl4\r\nl5\r\n")
	l.append("small\r\n")
	cut, dropped, ok := l.trim(3)
	if !ok {
		t.Fatal("单条超限且已有新记录时应触发截断")
	}
	if dropped != 1 {
		t.Errorf("dropped=%d, want 1", dropped)
	}
	if cut != 20 {
		t.Errorf("cut=%d, want 20", cut)
	} // 每行 "lN\r\n" 4 个码元，5 行共 20
}

func TestLedgerTrimSingleOversizedRecordIsKept(t *testing.T) {
	var l ledger
	l.append("l1\r\nl2\r\nl3\r\nl4\r\nl5\r\n") // 硬行数 5 > maxLines 3
	cut, dropped, ok := l.trim(3)
	if ok {
		t.Error("只有一条记录时不应截断（永不丢弃最后一条记录）")
	}
	if cut != 0 {
		t.Errorf("cut=%d, want 0", cut)
	}
	if dropped != 0 {
		t.Errorf("dropped=%d, want 0", dropped)
	}
	if l.count() != 1 {
		t.Errorf("count=%d, want 1", l.count())
	}
	if l.lines != 5 {
		t.Errorf("lines=%d, want 5（窗口行数短暂超限）", l.lines)
	}
}

func TestLedgerTrimFallsBackToKeepingLastRecord(t *testing.T) {
	var l ledger
	l.append("old\r\n")
	l.append("l1\r\nl2\r\nl3\r\nl4\r\nl5\r\n") // 最后一条自己就超过 maxLines/2
	cut, dropped, ok := l.trim(3)
	if !ok {
		t.Fatal("硬行数超限时应触发截断")
	}
	if dropped != 1 {
		t.Errorf("dropped=%d, want 1（只剩最后一条）", dropped)
	}
	if cut != utf16Len("old\r\n") {
		t.Errorf("cut=%d, want %d", cut, utf16Len("old\r\n"))
	}
	if l.count() != 1 {
		t.Errorf("count=%d, want 1", l.count())
	}
	if l.lines != 5 {
		t.Errorf("lines=%d, want 5", l.lines)
	}
}
