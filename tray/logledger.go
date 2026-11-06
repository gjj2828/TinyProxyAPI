// tray/logledger.go
//
// 日志窗口的「账本」：只做计量与截断决策，不碰 Win32。
//
// 之所以要单独抽出来：日志窗口最终要把内容裁掉，而裁剪涉及选区、滚动位置
// 等一堆 GUI 状态，纯计算部分单独成文件才能被单测覆盖。本文件只依赖标准库
// （strings、unicode/utf16），任何平台都能编译。
package tray

import (
	"strings"
	"unicode/utf16"
)

// utf16Len 返回字符串的 UTF-16 码元长度。
//
// 计量单位必须是 UTF-16 码元，不能用字节数或 rune 数：后面裁剪时要用这个长度
// 直接当 EDIT 控件的字符偏移（EM_SETSEL 的起点），控件的偏移正好按 UTF-16
// 码元计。增补平面字符（emoji 等）占 2 个码元，CRLF 也占 2 个码元。
func utf16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// hardLines 返回文本的硬行数：按 "\n" 切分的段数。
//
// 一条不含换行的记录仍占一行，所以计数为 0 时返回 1。日志正文里若带嵌入换行
// （例如把一段响应体写进日志），硬行数会大于 1——截断时按整条丢弃，计量则
// 按硬行数走，两者保持一致。
func hardLines(s string) int {
	n := strings.Count(s, "\n")
	if n == 0 {
		return 1
	}
	return n
}

// record 是一条已写入日志窗口的记录的计量结果。
type record struct {
	// utf16Len 是该记录的 UTF-16 码元长度（含行尾 CRLF）。
	utf16Len int
	// hardLines 是该记录占用的硬行数。
	hardLines int
}

// ledger 是日志窗口内容的账本：逐条记录计量结果，并维护累计硬行数。
type ledger struct {
	// records 按写入顺序保存每条记录的计量结果，records[0] 最旧。
	records []record
	// lines 是当前所有记录的硬行数之和。
	lines int
}

// append 记一条日志。text 必须是已经规范化为 CRLF 的文本。
func (l *ledger) append(text string) {
	r := record{utf16Len: utf16Len(text), hardLines: hardLines(text)}
	l.records = append(l.records, r)
	l.lines += r.hardLines
}

// count 返回记录条数。
func (l *ledger) count() int {
	return len(l.records)
}

// totalUTF16 返回所有记录的 UTF-16 码元长度之和。
func (l *ledger) totalUTF16() int {
	total := 0
	for _, r := range l.records {
		total += r.utf16Len
	}
	return total
}

// trim 决定要不要截断日志窗口，并给出截断信息。
//
// maxLines 是窗口保留的最大行数，0（或负数）表示不限制。
// 返回 cut 是被丢弃前缀的 UTF-16 码元长度（调用方拿它做 EM_SETSEL(0, cut) +
// EM_REPLACE_SEL("") 一次性裁掉前缀），dropped 是被丢弃的记录条数，ok 表示
// 本次确实发生了截断。
//
// 触发条件（满足其一）：
//  1. 累计硬行数超过 maxLines——窗口里的内容比预算多。
//  2. 存在单条记录的 UTF-16 长度超过 maxLines——一条记录就比整个窗口预算还大，
//     留着它窗口永远降不下来，必须按整条丢弃（最后一条除外，见下）。
//
// 丢弃策略：丢最旧的一半，而不是「刚好不超限」。后者每写一条就要裁一次，
// 频繁改动控件内容；丢一半让裁剪频率降到约 maxLines/2 次追加才一次，窗口
// 大小在 maxLines/2 与 maxLines 之间波动，对用户不可感知。
//
// 永不丢弃最后一条记录：窗口里至少要留一条最新的日志，否则用户看到的是空窗口。
func (l *ledger) trim(maxLines int) (cut int, dropped int, ok bool) {
	if maxLines <= 0 {
		// 0 表示不限制。
		return 0, 0, false
	}

	// 超预算的单条记录：单条就比整个窗口预算还大。
	//
	// 最后一条永远不能被丢，所以「可丢的超预算记录」只看倒数第二条及更早的。
	droppableOversized := -1
	oversizedAny := false
	for i, r := range l.records {
		if r.utf16Len <= maxLines {
			continue
		}
		oversizedAny = true
		if i < len(l.records)-1 {
			droppableOversized = i
		}
	}
	overLines := l.lines > maxLines
	if !overLines && !oversizedAny {
		// 没超预算，不用裁。
		return 0, 0, false
	}

	n := len(l.records)
	if n < 2 {
		// 只有一条记录——它就是最后一条，永不丢弃。
		return 0, 0, false
	}

	k := 0
	if overLines {
		// 丢最旧的一半：取最小的 k，使剩余记录的硬行数之和 <= bound。
		// bound 取「当前总行数的一半」与 maxLines 中较小的一个：稳态下前者
		// 约等于 maxLines/2，窗口大小在 maxLines/2 与 maxLines 之间波动；
		// 若一次写入量远超预算（例如刚灌进来一大批），后者保证剩余行数不
		// 会重新超过 maxLines。
		bound := l.lines / 2
		if maxLines < bound {
			bound = maxLines
		}
		remain := l.lines
		for i := 0; i < n-1; i++ {
			remain -= l.records[i].hardLines
			if remain <= bound {
				k = i + 1
				break
			}
		}
		if k == 0 {
			// 剩余行数怎么都降不到 bound（例如最后一条自己就超过 bound），
			// 那就丢到只剩最后一条为止。
			k = n - 1
		}
	}

	// 超预算的单条记录也要一并丢掉，否则窗口永远降不到预算内。
	if droppableOversized >= 0 {
		if need := droppableOversized + 1; need > k {
			k = need
		}
	}

	if k <= 0 || k >= n {
		return 0, 0, false
	}

	for i := 0; i < k; i++ {
		cut += l.records[i].utf16Len
		l.lines -= l.records[i].hardLines
	}
	l.records = l.records[k:]
	return cut, k, true
}
