//go:build windows

// tray/logwindow_concurrency_test.go
//
// 本文件验证「日志窗口的状态变更全部收敛到 UI 线程」这条约定。
//
// 为什么需要专门的测试：AppendText 与 SetMaxLines 都会改账本（led）、
// 上限（maxLines）与控件内容。它们曾被日志 goroutine 与热重载 goroutine
// 并发调用，且刻意绕开了锁（避免与 UI 线程互锁），于是账本的切片头会被
// 并发改写、账本算出的 cut 与控件实际内容会不匹配——后者会**删错内容**。
//
// 现在的模型是：所有状态变更都通过 LogWindow.exec 这个"执行缝"投递到
// UI 线程串行执行。这里的测试用 exec 把回调投递到一个专用 goroutine，
// 模拟真实的 UI 线程，然后并发调用 AppendText / SetMaxLines，
// 断言（1）不 panic、（2）账本与控件内容守恒。
//
// 守恒这条断言是能区分对错的：若状态变更没有收敛到单线程，账本算出的
// 截断长度就会与控件里的实际内容对不上，控件长度与账本累计长度必然不等。
package tray

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lxn/win"
)

// uiThread 模拟 UI 线程。
//
// 它持有 EDIT 控件并串行执行投递过来的回调。控件必须**由这个线程创建**：
// Win32 窗口属于创建它的线程，跨线程 SendMessage 会把消息投到目标线程的
// 消息队列里等它处理，而这里的"UI 线程"只从 channel 取回调、不泵 Win32
// 消息，跨线程发消息必然死锁。
type uiThread struct {
	ch       chan func()
	stop     chan struct{}
	done     chan struct{}
	editHwnd win.HWND
}

// startUIThread 启动一个模拟 UI 线程，并返回一个把回调投递过去的 LogWindow。
func startUIThread(t *testing.T) (*uiThread, *LogWindow) {
	t.Helper()

	ensureEditProbeClass(t)
	className := editProbeClassName
	title := utf16Ptr(t, "parent")

	u := &uiThread{
		ch:   make(chan func()),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}

	ready := make(chan error, 1)
	go func() {
		// 固定在一个 OS 线程上：控件属于创建它的线程，后续所有对控件的
		// 消息都必须从这个线程发出（见 uiThread 的注释）。
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		parent := win.CreateWindowEx(
			0, className, title,
			win.WS_OVERLAPPEDWINDOW,
			-3000, -3000, 1000, 800, 0, 0, win.GetModuleHandle(nil), nil)
		if parent == 0 {
			ready <- fmt.Errorf("CreateWindowEx parent failed")
			close(u.done)
			return
		}

		style := uint32(win.WS_CHILD | win.WS_VISIBLE | win.WS_TABSTOP |
			win.ES_MULTILINE | win.ES_WANTRETURN | win.ES_READONLY | win.WS_VSCROLL)
		h := win.CreateWindowEx(win.WS_EX_CLIENTEDGE, utf16Ptr(t, "EDIT"), nil,
			style, 0, 0, 900, 700, parent, 0, win.GetModuleHandle(nil), nil)
		if h == 0 {
			win.DestroyWindow(parent)
			ready <- fmt.Errorf("CreateWindowEx EDIT failed")
			close(u.done)
			return
		}
		// 解除默认的 30000 字符上限。
		win.SendMessage(h, win.EM_SETLIMITTEXT, 0xFFFFFFFF, 0)

		// editHwnd 的写入发生在 ready <- nil 之前，测试 goroutine 读到它时
		// 有 happens-before 保证（channel 收发）。
		u.editHwnd = h

		ready <- nil
		for {
			select {
			case f := <-u.ch:
				f()
			case <-u.stop:
				win.DestroyWindow(h)
				win.DestroyWindow(parent)
				close(u.done)
				return
			}
		}
	}()

	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(u.stop)
		select {
		case <-u.done:
		case <-time.After(5 * time.Second):
			t.Error("模拟 UI 线程没有退出")
		}
	})

	lw := &LogWindow{
		edit: rawEdit(u.hwnd()),
		// 执行缝：把回调投递给模拟 UI 线程。channel 天然把并发投递串行化，
		// 这正是"状态变更收敛到单线程"的等价物。
		exec: func(f func()) { u.ch <- f },
	}
	return u, lw
}

// hwnd 返回模拟 UI 线程上的 EDIT 控件句柄。
func (u *uiThread) hwnd() win.HWND {
	return u.editHwnd
}

// TestAppendAndSetMaxLinesConcurrentAreSerialized 是本次修复的关键证据：
// 并发调用 AppendText 与 SetMaxLines 时，窗口状态必须仍然守恒。
//
// 断言有三层：
//  1. 不 panic（切片头并发写会 panic）；
//  2. 控件文本长度 == 账本累计的 UTF-16 长度（守恒）；
//  3. 最新的日志仍在控件里（不能被并发截断误删）。
//
// 这条测试在 go test -race 下也必须干净：状态访问全部落在模拟 UI 线程上，
// race 检测器不会报告任何数据竞争。
func TestAppendAndSetMaxLinesConcurrentAreSerialized(t *testing.T) {
	u, lw := startUIThread(t)

	const workers = 8
	const perWorker = 25

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				lw.AppendText(fmt.Sprintf("2026/11/06 12:00:00 worker %d line %03d\r\n", id, i))
				if i%5 == 0 {
					// 与追加并发地改上限：这正是原来会撕裂账本的那条路径。
					lw.SetMaxLines(50)
				}
			}
		}(w)
	}
	wg.Wait()

	// 断言必须在模拟 UI 线程上做：控件与账本都只允许在 UI 线程访问。
	type result struct {
		msg string
	}
	resCh := make(chan result, 1)
	done := make(chan struct{})
	u.ch <- func() {
		defer close(done)
		got := editTextLength(lw.edit)
		want := lw.led.totalUTF16()
		if got != want {
			resCh <- result{fmt.Sprintf("控件文本长度 %d 应等于账本累计长度 %d", got, want)}
			return
		}
		if lw.led.lines > lw.maxLines {
			resCh <- result{fmt.Sprintf("截断后行数 %d 不应超过上限 %d", lw.led.lines, lw.maxLines)}
			return
		}
		if !strings.Contains(editGetText(lw.edit), "line 024") {
			resCh <- result{"最新的日志应仍在控件里（并发截断误删了内容）"}
			return
		}
		resCh <- result{}
	}
	<-done

	if res := <-resCh; res.msg != "" {
		t.Error(res.msg)
	}
}

// TestAppendTextRunsAllStateChangesInsideTheSeam 锁定"整段逻辑都在执行缝里"。
//
// 如果只把"写控件"放进缝里、账本记账仍在调用方线程做，那么并发时账本与
// 控件仍会失配；这条测试直接检查记账动作确实发生在缝的内部。
func TestAppendTextRunsAllStateChangesInsideTheSeam(t *testing.T) {
	lw := &LogWindow{edit: newTestEdit(t, true)}

	var before, after int
	lw.exec = func(f func()) {
		before = lw.led.count()
		f()
		after = lw.led.count()
	}

	lw.AppendText("2026/11/06 12:00:00 hello\r\n")

	if before != 0 {
		t.Errorf("进入执行缝前账本应为空，实际 %d 条", before)
	}
	if after != 1 {
		t.Errorf("记账应发生在执行缝内部，缝内结束时账本应有 1 条，实际 %d 条", after)
	}
}

// TestSetMaxLinesRunsInsideTheSeam 同上，锁定上限的赋值也在缝内。
func TestSetMaxLinesRunsInsideTheSeam(t *testing.T) {
	lw := &LogWindow{edit: newTestEdit(t, true)}

	var seen int
	lw.exec = func(f func()) {
		seen = lw.maxLines
		f()
	}

	lw.SetMaxLines(42)
	if seen != 0 {
		t.Errorf("进入执行缝前上限应还是旧值，实际 %d", seen)
	}
	if lw.maxLines != 42 {
		t.Errorf("上限应被设为 42，实际 %d", lw.maxLines)
	}
}
