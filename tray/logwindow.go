//go:build windows

// tray/logwindow.go
package tray

import (
	"unsafe"

	"github.com/gjj2828/TinyProxyAPI/logfile"
	"github.com/lxn/walk"
	"github.com/lxn/win"
)

// toCRLF 把文本里的换行统一成 CRLF。
//
// 委托 logfile.ToCRLF：换行规范化必须只有一份实现，否则日志文件与日志窗口
// 的行数统计会不一致（窗口按行数限长，文件按体积轮转，两边对"一行"的看法
// 必须一样）。
func toCRLF(s string) string {
	return logfile.ToCRLF(s)
}

type LogWindow struct {
	*walk.MainWindow
	// edit 是承载日志的 EDIT 控件。生产环境是 *walk.TextEdit，
	// 单测里是裸 Win32 EDIT 控件（见 editwin.go 的 rawEdit）。
	//
	// 之所以把"写入控件"这层抽象成 editor：日志窗口要真正解决"滚动条 +
	// 跟随底部 + 截断"三个问题，它们都要直接向控件发消息（EM_SETSEL、
	// EM_LINESCROLL、EM_GETLINECOUNT……），无法在 walk 的 API 层面表达。
	edit editor
	// maxLines 是窗口保留的最大行数，0（缺省）表示不限制。
	// 由 main 通过 SetMaxLines 设置。
	maxLines int
	// led 是内容的账本：逐条记录计量结果，截断时据此决定丢多少、丢多长。
	led ledger
	// visibleFn 覆盖"窗口是否可见"的判定，仅用于单测；nil 时走真实判定。
	visibleFn func() bool
	// onHidden 在窗口"自我隐藏"时回调。关闭按钮的隐藏发生在本包内部的
	// Closing 处理里，main_windows.go 无从察觉；不回调的话托盘菜单的"显示日志"
	// 勾选框会停留在已勾选状态。
	onHidden func()
	// exec 是「把一段逻辑放到 UI 线程执行」的执行缝，仅用于单测。
	//
	// 非 nil 时 AppendText / SetMaxLines 的全部逻辑都交给它执行（单测用它
	// 把回调投递到一个专用 goroutine，模拟 UI 线程）；nil 时按 onUIThread 的
	// 规则走：MainWindow 存在则用 walk 的 Synchronize，否则就地同步执行。
	exec func(func())
}

// onUIThread 把 f 交给 UI 线程执行。
//
// 三条路径：
//   - exec 非 nil：走单测执行缝；
//   - MainWindow 非 nil：走 walk 的 Synchronize——它把 f 入队后 PostMessage
//     唤醒消息循环，**调用方不阻塞**；回调由该窗口所属 WindowGroup 的消息
//     循环（RunSynchronized）在 group 所在线程上按 FIFO 执行。
//     日志窗口与托盘窗口在同一个 OS 线程创建（walk 初始化时
//     runtime.LockOSThread），因此属于同一个 group，由托盘窗口的 Run() 驱动。
//   - 两者都没有（单测替身）：就地同步执行，调用方阻塞到 f 返回。
func (lw *LogWindow) onUIThread(f func()) {
	if lw.exec != nil {
		lw.exec(f)
		return
	}
	if lw.MainWindow != nil {
		lw.MainWindow.Synchronize(f)
		return
	}
	f()
}

func ShowLogWindow() (*LogWindow, error) {
	ml, err := walk.NewMainWindow()
	if err != nil {
		return nil, err
	}

	ml.SetTitle("TinyProxyAPI - 日志")
	ml.SetWidth(600)
	ml.SetHeight(400)
	// 窗口图标必须显式设置：walk 的 MainWindow 创建流程不发 WM_SETICON，
	// WM_GETICON 保持 NULL 时标题栏左上角会退回 Windows 的通用窗口图标。
	// 与托盘共用 loadAppIcon，保证两处显示同一个图标。
	if appIcon := loadAppIcon(); appIcon != nil {
		if err := ml.SetIcon(appIcon); err != nil {
			ml.Dispose()
			return nil, err
		}
	}
	ml.SetLayout(walk.NewVBoxLayout())

	// Center window on screen using win32 API
	hwnd := ml.Handle()
	if hwnd != 0 {
		var rect win.RECT
		win.GetWindowRect(hwnd, &rect)
		screenWidth := win.GetSystemMetrics(win.SM_CXSCREEN)
		screenHeight := win.GetSystemMetrics(win.SM_CYSCREEN)
		winWidth := rect.Right - rect.Left
		winHeight := rect.Bottom - rect.Top
		win.SetWindowPos(hwnd, 0,
			(screenWidth-winWidth)/2,
			(screenHeight-winHeight)/2,
			0, 0,
			win.SWP_NOZORDER|win.SWP_NOSIZE)
	}

	// 显式加上垂直滚动条：多行 EDIT 默认没有滚动条，日志超出窗口后
	// 用户既看不到新内容，也没法回看旧内容。NewTextEditWithStyle 是
	// **追加**样式（WS_TABSTOP|WS_VISIBLE|ES_MULTILINE|ES_WANTRETURN|style），
	// 不会把 ES_MULTILINE 顶掉。
	te, err := walk.NewTextEditWithStyle(ml, win.WS_VSCROLL)
	if err != nil {
		return nil, err
	}
	te.SetReadOnly(true)
	// 解除默认的 30000 字符上限（内部即 EM_SETLIMITTEXT）。不解除的话，
	// 控件在约 577 条日志之后会**静默丢弃**新写入的内容——用户看到的日志
	// 会停在几百条之前，且没有任何报错。
	te.SetMaxLength(4294967295)

	lw := &LogWindow{
		MainWindow: ml,
		edit:       te,
	}

	ml.Closing().Attach(func(cancel *bool, reason walk.CloseReason) {
		*cancel = true
		lw.hideSelf()
	})

	// 最小化不做处理：走 Windows 原生最小化，任务栏保留图标。
	//
	// 之前这里有个 500ms 轮询，最小化后把窗口 SW_HIDE 掉（只留托盘）。改成不处理
	// 有两层原因：
	//  1. 语义上最小化与关闭的"隐藏"重复了，用户点最小化预期是看到任务栏图标；
	//  2. SW_HIDE 会污染 walk 内部的 proposedSize，还原时窗口被缩成 276x77
	//     （见 Show 的注释）。不 SW_HIDE 就没有这个污染，也不再有轮询 goroutine
	//     从后台线程调 walk 的 SetVisible。

	return lw, nil
}

// AppendText 把文本追加到日志窗口末尾。
//
// 写入前统一把换行规范化为 CRLF：标准多行 EDIT 控件（walk.TextEdit 用的就是它）
// 只把 CRLF 当作换行符，lone LF 不换行。Go 的 log 包每条记录结尾只带一个 LF，
// 直接灌进去的话缓冲区内容是对的（复制出来能看到换行），但控件会把整段日志
// 当成**一行**渲染，只在窗口宽度不够时才被迫折行——屏幕上就变成
// "时间戳粘在上一行末尾"。规范化后每条日志各占一行。
//
// 线程模型（本包的核心约定，务必先读）：
//
//   - **所有窗口状态变更都发生在 UI 线程**。账本（led）、上限（maxLines）、
//     控件内容与视口位置只被 UI 线程读写，因此不需要任何锁，也不存在
//     "账本算出的 cut 与控件实际内容不匹配"这类竞态。
//   - AppendText 与 SetMaxLines **不阻塞调用方**：它们把整段逻辑交给
//     onUIThread（生产环境即 walk 的 Synchronize，异步入队），由 UI 线程
//     串行执行。调用方（通常是日志 goroutine）立即返回。
//   - 之所以**不能**改成"加一把贯穿 SendMessage 的互斥锁"：UI 线程在托盘
//     回调里会调 log.Printf（见 main_windows.go），加了锁就形成"UI 线程等锁 /
//     日志 goroutine 等 UI 线程"的新互锁。
//   - 副作用是好的：日志 goroutine 不再为写一条日志而阻塞等待 UI 线程，
//     规格书风险表里那条既有的「outMu ↔ UI 线程」互锁窗口因此**被缩小**。
//     （规格书风险表写的是"本次不改变该模型"，那是针对加锁方案的表述；
//     这里改的是"谁在哪个线程改状态"，比原模型更安全。）
//
// 追加要走固定的七步（顺序不能调换）：
//
//  1. 换行规范化；
//  2. 记录变更前的状态：是否贴底、视口首行、用户选区；
//  3. 写入控件末尾，并恢复用户原有选区；
//  4. 账本记一条；
//  5. 超限时按前缀截断（同时修正选区，算出视口该落在哪）；
//  6. 视口归位：窗口不可见或原本贴底 → 滚到底部；否则停在用户正在看的位置；
//  7. 结束。
//
// 第 2、6 步是"跟随底部"的关键：控件自己的自动滚动行为随窗口可见性变化，
// 不可依赖（窗口一隐藏再显示，视口就漂了），所以视口位置由本方法显式接管。
//
// 第 2 步里的 editIsAtBottom 走 GetScrollInfo，会向控件发
// SBM_GETSCROLLINFO——它不是"只读内存、不发消息"的轻量查询，
// 只是这条消息现在只在 UI 线程内部发出，不再是跨线程的远程消息。
func (lw *LogWindow) AppendText(text string) {
	if lw.edit == nil {
		return
	}
	lw.onUIThread(func() { lw.appendTextOnUI(text) })
}

// appendTextOnUI 是 AppendText 的实际实现，**只在 UI 线程执行**。
func (lw *LogWindow) appendTextOnUI(text string) {
	// 1. 换行规范化。写入控件的文本与入账的文本必须是同一个字符串。
	text = toCRLF(text)

	// 2. 记录变更前状态。
	wasAtBottom := editIsAtBottom(lw.edit)
	oldFirst := editFirstVisibleLine(lw.edit)
	selS, selE := editGetSelection(lw.edit)

	// 3. 写入控件末尾，再把选区恢复到用户原来的位置。
	length := editTextLength(lw.edit)
	editSetSelection(lw.edit, length, length)
	editReplaceSel(lw.edit, text)
	editSetSelection(lw.edit, selS, selE)

	// 4. 账本记一条（入账文本与写入控件的文本相同，且以换行结尾）。
	lw.led.append(text)

	// 5. 超限时截断。截断会再次调整选区，并给出视口的落点。
	removed := lw.truncateIfNeeded(oldFirst, selS, selE)

	// 6. 视口归位。
	target := oldFirst - removed
	if target < 0 {
		target = 0
	}
	lw.restoreViewport(wasAtBottom, target)
}

// truncateIfNeeded 按当前上限裁剪内容前缀，并修正选区与视口。
//
// 裁剪方式：把要丢掉的**前缀**一次性删掉（EM_SETSEL(0, cut) + EM_REPLACESEL("")），
// 只需两条消息，与被删的行数无关。
//
// 返回值 removedDisplayLines 是被删掉的**显示行**数：用控件自己的显示行计数差
// （裁剪前后的 EM_GETLINECOUNT 之差）得出，不自己推算软换行。
//
// 修正后的选区直接写回控件，不外传——调用方并不关心它。
//
// oldFirst 是变更前的视口首行（显示行号）：前缀被裁掉后，视口要跟着上移
// 同样的行数，用户正在看的那段内容才不会被顶走。
//
// 只在 UI 线程调用（见 AppendText 的线程模型说明）。
func (lw *LogWindow) truncateIfNeeded(oldFirst, selS, selE int) (removedDisplayLines int) {
	if lw.maxLines <= 0 {
		// 0 表示不限制。
		return 0
	}

	cut, _, ok := lw.led.trim(lw.maxLines)
	if !ok {
		return 0
	}

	before := editLineCount(lw.edit)
	editSetSelection(lw.edit, 0, cut)
	editReplaceSel(lw.edit, "")
	after := editLineCount(lw.edit)
	removedDisplayLines = before - after
	if removedDisplayLines < 0 {
		removedDisplayLines = 0
	}

	// 选区：整体落在被删区间之内就失效，否则整体前移 cut。
	newSelS, newSelE := 0, 0
	if selE > cut {
		newSelS = selS - cut
		newSelE = selE - cut
		if newSelS < 0 {
			newSelS = 0
		}
	}
	editSetSelection(lw.edit, newSelS, newSelE)

	// 视口跟着被删掉的内容一起上移。
	target := oldFirst - removedDisplayLines
	if target < 0 {
		target = 0
	}
	editScrollToLine(lw.edit, target)

	return removedDisplayLines
}

// restoreViewport 把视口归位。
//
// 规则：
//   - 窗口不可见（隐藏或最小化）：滚到底部。视口位置此时没有保留价值——
//     用户看不到内容，下次打开直接看到最新日志即可；
//   - 变更前贴底：滚到底部（跟随）；用户没主动上滚过，就该一直跟着最新日志；
//   - 否则：停在 target（用户正在看的位置；未截断时 target 就是原来的视口首行）。
func (lw *LogWindow) restoreViewport(wasAtBottom bool, target int) {
	if !lw.windowVisible() || wasAtBottom {
		editScrollToBottom(lw.edit)
		return
	}
	editScrollToLine(lw.edit, target)
}

// SetMaxLines 设置日志窗口保留的最大行数，并**立即**按新上限裁剪。
//
// n <= 0 表示不限制。缺省值 0 与"显式设置上限"语义不同：0 是"不限制"，
// 而不是"保留 0 行"——窗口刚建好时内容为空，上限没有意义。
//
// 立即裁剪与追加流程共用同一套截断逻辑：上限调小后，窗口里已经多出来的
// 内容不会继续占着内存与屏幕。
//
// 与 AppendText 一样，整段逻辑（含 maxLines 的赋值）都在 UI 线程执行，
// 调用方不阻塞——见 AppendText 的线程模型说明。
func (lw *LogWindow) SetMaxLines(n int) {
	lw.onUIThread(func() { lw.setMaxLinesOnUI(n) })
}

// setMaxLinesOnUI 是 SetMaxLines 的实际实现，**只在 UI 线程执行**。
func (lw *LogWindow) setMaxLinesOnUI(n int) {
	lw.maxLines = n
	if lw.edit == nil || n <= 0 {
		return
	}

	// 与 AppendText 一样，这里的每个状态读取都是发消息（editIsAtBottom 走
	// GetScrollInfo，会发 SBM_GETSCROLLINFO），只是现在都发生在 UI 线程内部，
	// 不再是跨线程的阻塞式远程消息。
	wasAtBottom := editIsAtBottom(lw.edit)
	oldFirst := editFirstVisibleLine(lw.edit)
	selS, selE := editGetSelection(lw.edit)

	removed := lw.truncateIfNeeded(oldFirst, selS, selE)

	target := oldFirst - removed
	if target < 0 {
		target = 0
	}
	lw.restoreViewport(wasAtBottom, target)
}

// windowVisible 判断日志窗口当前是否"可见"。
//
// visibleFn 非 nil 时用它（单测缝）；否则：没有真实窗口（MainWindow 为 nil，
// 单测里就是这种情况）按可见处理；有真实窗口则用 IsVisible——它已经把
// "最小化"也算作不可见。
func (lw *LogWindow) windowVisible() bool {
	if lw.visibleFn != nil {
		return lw.visibleFn()
	}
	if lw.MainWindow == nil {
		return true
	}
	return lw.IsVisible()
}

// IsVisible 报告窗口是否处于"正常可见"状态。
//
// 最小化（iconic）的窗口 IsWindowVisible 仍返回 true，但对我们而言它等同于
// 未显示：用户看不到内容，托盘菜单勾选框也应取消。不在此排除 iconic 的话，
// 最小化后点"显示日志"会被判成"已可见"从而执行隐藏，而非把窗口还原出来。
func (lw *LogWindow) IsVisible() bool {
	if !lw.Visible() {
		return false
	}
	if hwnd := lw.Handle(); hwnd != 0 {
		return !win.IsIconic(hwnd)
	}
	return true
}

// Show 显示并激活窗口。
//
// 窗口处于最小化（iconic）状态时必须先还原，不能直接调 walk 的 Show：
// walk 的 Show 内部走 SW_SHOWNA（见 walk/window.go 的 setWindowVisible），
// 而 SW_SHOWNA 不还原最小化窗口，窗口只会以任务栏图标形态"显示"——用户视角就是
// 点了"显示日志"但窗口不出来。
//
// 还原的顺序有讲究，三步都不能少：
//  1. 先从 RcNormalPosition 记下正常矩形；
//  2. SW_RESTORE 还原；
//  3. 用 SetBoundsPixels 把矩形设回去。
//
// 第 3 步是必需的：SW_RESTORE 期间 walk 的 startLayout 会按当时的 proposedSize
// 重新布局（form.go:681 里 cs < min 时调 SetSizePixels），而 proposedSize 在最小化
// 时被 WM_WINDOWPOSCHANGED 写成了任务栏图标的 276x45，窗口就会被缩成 276x77。
// SetBoundsPixels 除了设矩形，还会把 proposedSize 一并修正（form.go:217），
// 之后紧跟的 walk Show 里的重算才拿到正确尺寸。
func (lw *LogWindow) Show() {
	hwnd := lw.Handle()
	if hwnd != 0 && win.IsIconic(hwnd) {
		var wp win.WINDOWPLACEMENT
		wp.Length = uint32(unsafe.Sizeof(wp))
		var normal win.RECT
		if win.GetWindowPlacement(hwnd, &wp) {
			normal = wp.RcNormalPosition
		}

		win.ShowWindow(hwnd, win.SW_RESTORE)

		lw.SetBoundsPixels(walk.Rectangle{
			X:      int(normal.Left),
			Y:      int(normal.Top),
			Width:  int(normal.Right - normal.Left),
			Height: int(normal.Bottom - normal.Top),
		})
	}
	lw.MainWindow.Show()
	lw.Activate()
}

// Hide 隐藏窗口。菜单勾选框由调用方同步，因此这里不触发 onHidden。
func (lw *LogWindow) Hide() {
	lw.MainWindow.Hide()
}

// hideSelf 供窗口内部的自我隐藏路径（关闭按钮）使用：
// 隐藏并回调通知，让 main_windows.go 能同步托盘菜单勾选框。
func (lw *LogWindow) hideSelf() {
	lw.MainWindow.Hide()
	if lw.onHidden != nil {
		lw.onHidden()
	}
}

// SetOnHidden 注册窗口被自身机制隐藏（关闭按钮）时的回调。
func (lw *LogWindow) SetOnHidden(fn func()) {
	lw.onHidden = fn
}
