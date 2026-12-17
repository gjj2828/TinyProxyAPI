//go:build windows

// tray/editwin.go
//
// EDIT 控件的 Win32 原语。日志窗口要实现"垂直滚动条 + 跟随底部"，
// 必须直接向控件发消息控制视口，而不能指望控件自己保持位置：
// 控件的自动滚动行为随窗口可见性变化，窗口一隐藏再显示，视口就漂了。
//
// 本文件只放"薄原语"，不含任何窗口/布局逻辑。
package tray

import (
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/lxn/win"
)

// editor 是本包操作 EDIT 控件所需的最小能力集合。
//
// 生产的 *walk.TextEdit 天然满足：walk.WindowBase 同时提供 Handle() 与 SendMessage()，
// 因此 Task 5 可以把 *walk.TextEdit 直接赋给 LogWindow.edit。
type editor interface {
	Handle() win.HWND
	SendMessage(msg uint32, wParam, lParam uintptr) uintptr
}

// rawEdit 是裸 Win32 EDIT 控件的薄包装，只用于本包内单测：
// 走真实控件才能验证 Win32 的真实行为（比如没有 WS_VSCROLL 时
// GetScrollInfo 会失败），而 walk 的窗口只能在消息循环启动后构造。
type rawEdit win.HWND

// Handle 返回控件句柄。
func (e rawEdit) Handle() win.HWND { return win.HWND(e) }

// SendMessage 把消息转发给真实控件。
func (e rawEdit) SendMessage(msg uint32, wParam, lParam uintptr) uintptr {
	return win.SendMessage(win.HWND(e), msg, wParam, lParam)
}

// editTextLength 返回控件内文本的 UTF-16 码元数。
//
// 用 WM_GETTEXTLENGTH：Win32 里压根没有 EM_GETTEXTLENGTH 这个消息
// （lxn/win 自然也没有），而取"最大行长度"是 EM_LINELENGTH 的语义，
// 不能拿来当文本总长用。
func editTextLength(e editor) int {
	return int(e.SendMessage(win.WM_GETTEXTLENGTH, 0, 0))
}

// editGetText 取控件内的全部文本。
//
// 先用 WM_GETTEXTLENGTH 问长度再分配缓冲，不多不少。
func editGetText(e editor) string {
	return syscall.UTF16ToString(editGetTextUnits(e))
}

// editGetTextUnits 取控件内的全部文本，返回 UTF-16 码元切片。
//
// 单独拆出来是因为字符下标（EM_LINEINDEX 给的）是以 UTF-16 码元计的，
// 按码元切片才不会在有非 BMP 字符时错位。
func editGetTextUnits(e editor) []uint16 {
	n := editTextLength(e)
	buf := make([]uint16, n+1)
	copied := int(e.SendMessage(win.WM_GETTEXT, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0]))))
	if copied < 0 || copied > len(buf) {
		return nil
	}
	// WM_GETTEXT 在 buf[copied] 处写了终止 0，这里按实际拷到的长度截断，
	// 不把终止 0 带出去（调用方要的是纯码元切片）。
	return buf[:copied]
}

// editReplaceSel 用 s 替换当前选区（没有选区时等价于在光标处插入）。
//
// wParam 传 1（"替换选区"）：这样插入后光标会落在新文本末尾，
// 连续调用即是"往末尾追加"。
//
// **空串是"删除选区"的关键路径**：截断时正是靠 editReplaceSel(e, "") 把被
// 丢弃的前缀从控件里删掉，因此这里绝不能因为 s 为空就跳过发送消息。
//
// editUTF16 永远返回至少 4 个码元（正文 + NUL 终止符 + 预留的 0），
// 所以 &buf[0] 一定有效，不需要额外的空切片判断。
func editReplaceSel(e editor, s string) {
	buf := editUTF16(s)
	e.SendMessage(win.EM_REPLACESEL, 1, uintptr(unsafe.Pointer(&buf[0])))
}

// editUTF16 把 s 转成**NUL 结尾**的 UTF-16 缓冲，供 EM_REPLACESEL 使用。
//
// 两点讲究：
//   - 遇到第一个 NUL 就截断。控件按 C 字符串读文本，含 NUL 的串没法原样送进去，
//     截断后的内容才不会和终止符混在一起。
//   - 末尾必须有终止 0。少了它，控件会越过缓冲末尾继续读堆内存，
//     把读到的垃圾字节插进控件文本（曾观察到文本被污染成 "abZZZZZZര)"）。
//     这里额外多留几格并保持全 0，万一控件越界读，读到的也是 0 而不是堆垃圾。
func editUTF16(s string) []uint16 {
	units := utf16.Encode([]rune(s))
	n := 0
	for n < len(units) && units[n] != 0 {
		n++
	}
	buf := make([]uint16, n+4) // make 保证尾部几格为 0
	copy(buf, units[:n])
	return buf
}

// editSetSelection 把选区设为 [start, end)。
func editSetSelection(e editor, start, end int) {
	e.SendMessage(win.EM_SETSEL, uintptr(int32(start)), uintptr(int32(end)))
}

// editGetSelection 返回当前选区的起止位置。
//
// **纯读**：只发一条 EM_GETSEL，一个 EM_SETSEL 都不发。
//
// 绝不能在这里用 EM_SETSEL 去"准备"选区：
//   - EM_SETSEL(-1,-1) 并不是"选中全部"，实测它把选区**折叠到当前光标**
//     （文本 "hello world"、先 EM_SETSEL(0,5) 再 EM_SETSEL(-1,-1)，
//     EM_GETSEL 返回 (5,5) 而不是 (0,11)）；
//   - EM_SETSEL(0,-1) 确实能选中全部，但会**清掉用户正在选中的文本**，
//     而"用户选中的内容与位置不能被新日志抢走"正是要保住的行为。
//
// 没有选中文本时 EM_GETSEL 返回 start == end，即光标位置（空选区）。
func editGetSelection(e editor) (int, int) {
	var start, end uint32
	e.SendMessage(win.EM_GETSEL, uintptr(unsafe.Pointer(&start)), uintptr(unsafe.Pointer(&end)))
	return int(start), int(end)
}

// editFirstVisibleLine 返回当前视口顶部的显示行号。
func editFirstVisibleLine(e editor) int {
	return int(e.SendMessage(win.EM_GETFIRSTVISIBLELINE, 0, 0))
}

// editLineCount 返回控件的显示行数。
//
// EM_GETLINECOUNT 数的是**显示行**：软换行会把一行拆成多行计入。
func editLineCount(e editor) int {
	return int(e.SendMessage(win.EM_GETLINECOUNT, 0, 0))
}

// editIsAtBottom 判断视口是否已经贴在底部。
//
// 判定式 NPos >= NMax-NPage+1。实测（200 行、每页 43 行）：
// 贴底时 NMax=200、NPage=43、NPos=158，正好等于 NMax-NPage+1；
// 往上滚 3 行后 NPos=155，判定为 false。
//
// GetScrollInfo 并不是纯本地读取：它会向控件发送 SBM_GETSCROLLINFO 消息，
// 跨线程调用时是阻塞式远程消息（与 EM_* 系列消息同性质）。
//
// GetScrollInfo 失败时（控件没有 WS_VSCROLL）返回 true：
// 此时控件根本没有滚动条，无从谈起"离底部多远"，把"无法判定"当作"在底部"，
// 行为退化成"总是跟随"，正是加滚动条之前的安全默认。
func editIsAtBottom(e editor) bool {
	var si win.SCROLLINFO
	si.CbSize = uint32(unsafe.Sizeof(si))
	si.FMask = win.SIF_ALL
	if !win.GetScrollInfo(e.Handle(), win.SB_VERT, &si) {
		return true
	}
	return si.NPos >= si.NMax-int32(si.NPage)+1
}

// editScrollLines 相对滚动 delta 行（正数向下，负数向上）。
//
// 关键点：EM_LINESCROLL 的**行数放在 lParam**，wParam 是要滚动的字符数。
// 把行数误传到 wParam 会完全不滚动，而且不报任何错。
func editScrollLines(e editor, delta int) {
	e.SendMessage(win.EM_LINESCROLL, 0, uintptr(int32(delta)))
}

// editScrollToBottom 把视口滚到底部。
//
// 用一个足够大的相对行数，控件会自行钳位到底。
func editScrollToBottom(e editor) {
	editScrollLines(e, 1<<20)
}

// editScrollToLine 把视口顶部的显示行滚动到 target。
//
// 用相对滚动实现：先算出目标行与当前可见行之差，再滚这个差值。
func editScrollToLine(e editor, target int) {
	editScrollLines(e, target-editFirstVisibleLine(e))
}

// editGetLineText 返回第 line 个显示行的文本（不含行尾的换行符）。
//
// 实现用 EM_LINEINDEX + WM_GETTEXT，而不是 EM_GETLINE：实测 EM_GETLINE
// 在**多行** EDIT 上一律返回 0（它只对单行控件有效），日志窗口用的正是多行控件。
// EM_LINEINDEX 给出该显示行在全文中的起始字符位置，用相邻两行的位置切出这一行。
//
// 行为边界（按"显示行"计，与 EM_GETLINECOUNT、EM_GETFIRSTVISIBLELINE 一致）：
//   - 硬换行（\r\n）分行的普通日志行：返回该行的完整文本，去掉行尾的 \r\n。
//   - 软换行（控件宽度不够而折行）：返回的是该**显示行**对应的文本片段，
//     即同一硬行被折开后的一段；把同一硬行的若干显示行片段依次拼起来
//     即为该硬行的原文（片段边界落在折行处，不会截断字符）。
//   - line 超出显示行范围：返回空串。
func editGetLineText(e editor, line int) string {
	// EM_LINEINDEX 对无效行号返回 -1（返回值为 32 位有符号数，
	// 直接转 int 会得到 0xFFFFFFFF，必须先按 int32 截断）。
	start := int(int32(e.SendMessage(win.EM_LINEINDEX, uintptr(line), 0)))
	if start < 0 {
		return ""
	}
	end := editTextLength(e)
	if next := int(int32(e.SendMessage(win.EM_LINEINDEX, uintptr(line+1), 0))); next > start {
		end = next
	}
	units := editGetTextUnits(e)
	if start > len(units) {
		return ""
	}
	if end > len(units) {
		end = len(units)
	}
	return strings.TrimRight(syscall.UTF16ToString(units[start:end]), "\r\n")
}
