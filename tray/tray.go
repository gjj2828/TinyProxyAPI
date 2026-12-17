//go:build windows

// tray/tray.go
package tray

import (
	"log"

	"github.com/lxn/walk"
)

// iconResourceID 是嵌入在可执行文件里的 GROUP_ICON 资源 ID。
//
// 该值是实测得来，不是推测。测量方式：go build 出 exe 后，用
// tools/resid 解析其 PE 资源目录（.rsrc 节），在 RT_GROUP_ICON(=14) 下
// 读到的 ID 即 2。同一份产物里 RT_MANIFEST=1，RT_ICON=3/4/5/6，
// GROUP_ICON 的组目录（62 字节）恰好引用了这 4 个图像条目。
// 重新生成 icon.ico / rsrc_windows_amd64.syso 后可用 `go run ./tools/resid <exe>` 复核。
//
// 为什么用 GROUP_ICON 的 ID 而不是某个 RT_ICON 的 ID：walk.NewIconFromResourceId
// 走 newIconFromResource -> checkNewIcon -> handleForDPIWithError，最终调用
// Win32 LoadIconWithScaleDown(hInst, ...)，其中 hInst 是 exe 自身的实例句柄
// （见 walk/icon.go 的 NewIconFromResourceId 与 handleForDPIWithError）。
// LoadIcon 系按资源名
// 解析，图标组资源（GROUP_ICON）正是多尺寸 rc 图标的通用约定，所以传组 ID 即可，
// 系统会自行挑最合适的那一档尺寸。
const iconResourceID = 2

// loadAppIcon 取 exe 内嵌的应用图标，失败时逐级降级，永不返回错误。
//
//  1. 内嵌资源 iconResourceID（rsrc 打进 exe 的 GROUP_ICON）
//  2. shell32 第 15 号系统图标兜底——只为不留空白，不追求语义匹配
//  3. 再失败返回 nil，由调用方决定"无图标"如何呈现
//
// 返回 nil 不代表失败。图标取不到只是降级，不能把它当错误抛出去：否则 NewTray
// 里的 defer 会释放已创建的 MainWindow / NotifyIcon，把降级路径和失败路径的清理
// 搅在一起。托盘和日志窗口共用这一条链路，保证两处显示同一个图标。
func loadAppIcon() *walk.Icon {
	icon, err := walk.NewIconFromResourceId(iconResourceID)
	if err != nil {
		log.Printf("warn: embedded icon resource %d unavailable, falling back to system icon: %v",
			iconResourceID, err)
		fb, fbErr := walk.NewIconFromSysDLL("shell32", 15)
		if fbErr == nil {
			return fb
		}
		log.Printf("warn: system icon also unavailable, UI may show a generic icon: %v", fbErr)
		return nil
	}
	return icon
}

// Handlers 是托盘菜单各项的回调。tray 包只负责"显示菜单"和"报告菜单被点击"，
// 一次点击意味着什么（读写状态、显示窗口、退出）由调用方在 main_windows.go 里决定。
type Handlers struct {
	OnOpenConfig    func()
	OnToggleLog     func()
	OnLeftClick     func()
	OnToggleStartup func()
	// OnToggleRequestLog 是「记录请求到文件」菜单项的回调。
	// 托盘包不认识文件：打开/关闭文件由 main 包决定，菜单只负责报告点击。
	OnToggleRequestLog func()
	// OnToggleAutostart 是「开机自启动」菜单项的回调。
	// want 为用户期望的开启状态（true=想开启，false=想关闭）。
	// 托盘包不碰注册表：写什么、写到哪，由调用方决定。
	OnToggleAutostart func(want bool)
	// AutostartDisabled 为 true 时「开机自启动」置灰不可点
	// （隔离实例且未指定自启值名时用）。
	AutostartDisabled bool
	OnExit            func()
}

type Tray struct {
	trayIcon      *walk.NotifyIcon
	app           *walk.Application
	mainWindow    *walk.MainWindow
	actShowLog    *walk.Action
	actStartup    *walk.Action
	actRequestLog *walk.Action
	actAutostart  *walk.Action
	// autostartEnabled 是「开机自启动」的镜像状态。
	// 用它而不是 act.Checked() 判断用户的意图：walk 会自己翻转勾选框，
	// 且勾选框可能因外部改动（任务管理器里被禁用）而与真实状态不符。
	autostartEnabled bool
}

// newRequestLogAction 创建「记录请求到文件」菜单项。
//
// 文案必须一字不差：用户按这句话找开关。菜单项可勾选，初始为未勾选
// （开关状态不持久化，每次启动都是关闭状态）。
func newRequestLogAction(h Handlers) *walk.Action {
	act := walk.NewAction()
	act.SetText("记录请求到文件")
	act.SetCheckable(true)
	if h.OnToggleRequestLog != nil {
		act.Triggered().Attach(h.OnToggleRequestLog)
	}
	return act
}

// buildAutostartAction 创建「开机自启动」菜单项并挂上回调。
//
// 文案必须一字不差：用户按这句话找开关。菜单项可勾选，初始为未勾选
// （初始勾选状态由调用方按注册表的实际状态设定）。
//
// 单独抽出来是为了单测能在不建窗口的情况下断言文案与可勾选属性。
// 回调里读的是托盘内部的镜像状态 t.autostartEnabled，而不是 act.Checked()：
// walk 会自己翻转勾选框，用它会把「关闭」误判成「开启」。
func buildAutostartAction(t *Tray, h Handlers) *walk.Action {
	act := walk.NewAction()
	act.SetText("开机自启动")
	act.SetCheckable(true)
	if h.OnToggleAutostart != nil {
		act.Triggered().Attach(func() {
			h.OnToggleAutostart(!t.autostartEnabled)
		})
	}
	return act
}

// applyAutostartDisabled 按设置置灰「开机自启动」菜单项。
//
// 置灰而不是隐藏：文案保持「开机自启动」，用户一眼认得出这个开关存在；
// 至于为什么灰掉，写在日志窗口里（walk 菜单项没有悬停提示）。
func applyAutostartDisabled(act *walk.Action, disabled bool) {
	if act == nil || !disabled {
		return
	}
	_ = act.SetEnabled(false)
}

func NewTray(app *walk.Application, h Handlers) (*Tray, error) {
	t := &Tray{app: app}

	// 任一失败路径都走同一份清理：已创建的窗口/图标必须释放，否则残留隐藏的
	// MainWindow 与 NotifyIcon（菜单一旦 Add 过就泄漏得更完整）。成功返回时 err==nil，
	// defer 不会释放——所有权移交给调用方。
	var err error
	defer func() {
		if err != nil {
			if t.trayIcon != nil {
				t.trayIcon.Dispose()
			}
			if t.mainWindow != nil {
				t.mainWindow.Dispose()
			}
		}
	}()

	// Create a hidden main window as the host for NotifyIcon
	mw, err := walk.NewMainWindow()
	if err != nil {
		return nil, err
	}
	mw.SetVisible(false)
	t.mainWindow = mw

	ni, err := walk.NewNotifyIcon(mw)
	if err != nil {
		return nil, err
	}
	t.trayIcon = ni

	// 图标取不到只是降级，loadAppIcon 已经把三级降级和警告日志收在内部；
	// 这里不需要给 err 赋值，否则会触发上面 defer 的清理，误伤已创建的
	// MainWindow / NotifyIcon。
	if appIcon := loadAppIcon(); appIcon != nil {
		if err := t.trayIcon.SetIcon(appIcon); err != nil {
			return nil, err
		}
	}

	// 必须显式调用 SetVisible(true) 才能显示托盘图标
	if err := t.trayIcon.SetVisible(true); err != nil {
		return nil, err
	}

	// 菜单只构建一次，此后仅通过 SyncMenuState 翻动勾选状态
	menu := t.trayIcon.ContextMenu()

	actOpenConfig := walk.NewAction()
	actOpenConfig.SetText("打开配置文件")
	if h.OnOpenConfig != nil {
		actOpenConfig.Triggered().Attach(h.OnOpenConfig)
	}

	actShowLog := walk.NewAction()
	actShowLog.SetText("显示日志")
	actShowLog.SetCheckable(true)
	if h.OnToggleLog != nil {
		actShowLog.Triggered().Attach(h.OnToggleLog)
	}
	t.actShowLog = actShowLog

	actStartup := walk.NewAction()
	actStartup.SetText("日志启动时显示")
	actStartup.SetCheckable(true)
	if h.OnToggleStartup != nil {
		actStartup.Triggered().Attach(h.OnToggleStartup)
	}
	t.actStartup = actStartup

	// 「记录请求到文件」与其它日志项同组：紧跟「日志启动时显示」，
	// 位于其后那个分隔线之前。
	actRequestLog := newRequestLogAction(h)
	t.actRequestLog = actRequestLog

	// 「开机自启动」单独成组：放在日志那组之后、「退出」之前。
	actAutostart := buildAutostartAction(t, h)
	t.actAutostart = actAutostart
	// 隔离实例且未指定自启值名时置灰不可点（spec §5.7）。
	applyAutostartDisabled(actAutostart, h.AutostartDisabled)

	// "退出"不设 Checkable：它是一次性动作，不该带勾选框
	actExit := walk.NewAction()
	actExit.SetText("退出")
	if h.OnExit != nil {
		actExit.Triggered().Attach(h.OnExit)
	}

	if err := menu.Actions().Add(actOpenConfig); err != nil {
		return nil, err
	}
	if err := menu.Actions().Add(walk.NewSeparatorAction()); err != nil {
		return nil, err
	}
	if err := menu.Actions().Add(actShowLog); err != nil {
		return nil, err
	}
	if err := menu.Actions().Add(actStartup); err != nil {
		return nil, err
	}
	if err := menu.Actions().Add(actRequestLog); err != nil {
		return nil, err
	}
	if err := menu.Actions().Add(walk.NewSeparatorAction()); err != nil {
		return nil, err
	}
	if err := menu.Actions().Add(actAutostart); err != nil {
		return nil, err
	}
	if err := menu.Actions().Add(walk.NewSeparatorAction()); err != nil {
		return nil, err
	}
	if err := menu.Actions().Add(actExit); err != nil {
		return nil, err
	}

	// 注册左键单击/双击处理（两者等价）。
	// 必须在菜单构建完之后注册，否则 NewTray 返回后 NotifyIcon 状态尚未稳定，
	// MouseDown 事件可能丢失（重现：左键单击托盘图标无反应）。
	if h.OnLeftClick != nil {
		t.trayIcon.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
			if button == walk.LeftButton {
				h.OnLeftClick()
			}
		})
	}

	return t, nil
}

func (t *Tray) SetTooltip(text string) {
	t.trayIcon.SetToolTip(text)
}

// SyncMenuState 把当前界面状态同步到菜单勾选框。仅设置勾选值，不改菜单结构。
//
// 第三个参数是「记录请求到文件」的开关状态：打开文件失败时它保持 false，
// 菜单因此回到未勾选，不会出现「勾着但没记录」的错觉。
func (t *Tray) SyncMenuState(showLog, startup, requestLog bool) {
	t.actShowLog.SetChecked(showLog)
	t.actStartup.SetChecked(startup)
	// 防御性判断：托盘回调一旦触发就可能让整个进程退出，菜单项缺失时
	// 宁可不同步，也不能因此 panic。
	if t.actRequestLog != nil {
		t.actRequestLog.SetChecked(requestLog)
	}
}

// SyncAutostartState 同步「开机自启动」的勾选状态，并更新镜像状态。
//
// 勾选框反映的是「本次启动读到的注册表状态 + 本程序自己切换的结果」：
// walk 没有「菜单即将展开」事件，无法在每次点开菜单时重读注册表。
func (t *Tray) SyncAutostartState(checked bool) {
	if t.actAutostart == nil {
		return
	}
	t.autostartEnabled = checked
	_ = t.actAutostart.SetChecked(checked)
}

func (t *Tray) Destroy() {
	t.trayIcon.Dispose()
	if t.mainWindow != nil {
		t.mainWindow.Dispose()
	}
}

// MainWindow returns the hidden main window used as tray host
func (t *Tray) MainWindow() *walk.MainWindow {
	return t.mainWindow
}
