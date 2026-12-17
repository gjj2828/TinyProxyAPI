package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/gjj2828/TinyProxyAPI/autostart"
	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/requestlog"
	"github.com/gjj2828/TinyProxyAPI/state"
	"github.com/gjj2828/TinyProxyAPI/tray"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

var (
	shell32          = syscall.NewLazyDLL("shell32.dll")
	procShellExecute = shell32.NewProc("ShellExecuteW")
)

var (
	tr        *tray.Tray
	logWin    *tray.LogWindow
	st        *state.State
	statePath string
	// rec 是请求日志记录器，常驻在 HTTP handler 外层。
	// 存成包级变量：托盘菜单的勾选状态同步点分布在多个包级函数里
	// （toggleLogWindow / activateLogWindow 等），它们需要读开关状态。
	rec *requestlog.Recorder
	// autostartCmd 是本实例应写入 Run 键的命令行（exe 路径 + config 路径）。
	autostartCmd string
)

// requestLogEnabled 返回请求日志记录器的开启状态。
//
// rec 为 nil（记录器尚未创建）时一律视为关闭：菜单初始必须是未勾选状态。
func requestLogEnabled() bool {
	if rec == nil {
		return false
	}
	return rec.Enabled()
}

// warnRequestLog 把请求日志错误写入日志窗口。
//
// 绝不能调用 log 包：log 的输出在 out.Write 期间持锁，在其内部调用 log.* 会自锁死锁。
// logWin 尚未创建时静默忽略，避免告警路径自身引发 panic。
func warnRequestLog(err error) {
	if logWin == nil || err == nil {
		return
	}
	logWin.AppendText("warn: 请求日志失败: " + err.Error() + "\n")
}

// toggleRequestLog 切换请求日志开关，返回切换后的实际开启状态。
//
// 语义：
//   - pathErr != nil：默认路径本身就不可用，直接告警并保持关闭；
//   - 否则尝试切换：打开失败时告警，recorder 保持关闭（rec.Enabled() 为 false），
//     调用方据此把菜单勾选框回到未勾选。
//
// warn 一律由调用方提供日志窗口写入（logWin.AppendText）：这里不能调用 log.*，
// 那会在日志出口持锁期间自锁。
func toggleRequestLog(rec *requestlog.Recorder, pathErr error, warn func(error)) bool {
	if rec == nil {
		return false
	}
	if pathErr != nil {
		if warn != nil {
			warn(pathErr)
		}
		return rec.Enabled()
	}
	if err := rec.SetEnabled(!rec.Enabled()); err != nil {
		if warn != nil {
			warn(err)
		}
	}
	return rec.Enabled()
}

func showError(title string, msg string) {
	walk.MsgBox(nil, title, msg, walk.MsgBoxIconError)
}

// openConfigFile 使用 Windows 关联程序打开配置文件；若无关联程序则兜底使用记事本 notepad.exe。
func openConfigFile(path string) {
	fallbackNotepad := func() {
		cmd := exec.Command("notepad.exe", path)
		if err := cmd.Start(); err != nil {
			log.Printf("warn: failed to start notepad for config: %v", err)
		} else {
			_ = cmd.Process.Release()
		}
	}

	verbPtr, _ := syscall.UTF16PtrFromString("open")
	filePtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		log.Printf("warn: invalid config file path for ShellExecute: %v", err)
		fallbackNotepad()
		return
	}

	// ShellExecute 返回 HINSTANCE。在 Windows API 中，值 <= 32 表示失败（如 31=SE_ERR_NOASSOC）。
	// 注：lxn/win 的 ShellExecute 返回 bool (ret != 0)，无法按 <= 32 判断 SE_ERR_NOASSOC 等错误码，
	// 因此直接调用 ShellExecuteW 获取原始 HINSTANCE 进行判断。
	ret, _, _ := procShellExecute.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		0,
		0,
		uintptr(win.SW_SHOWNORMAL),
	)
	if ret <= 32 {
		log.Printf("warn: ShellExecute failed (%d), falling back to notepad: %s", ret, path)
		fallbackNotepad()
	}
}

// toggleLogWindow 切换日志窗口可见性，并同步托盘菜单勾选状态。
// 菜单"显示日志"项与双击托盘共用这一份逻辑。
func toggleLogWindow() {
	if logWin.IsVisible() {
		logWin.Hide()
	} else {
		logWin.Show()
	}
	tr.SyncMenuState(logWin.IsVisible(), st.ShowLogOnStartup, requestLogEnabled())
}

// activateLogWindow 将日志窗口显示并激活到前台。
// 隐藏时调用 Show()（内部处理最小化还原）；已显示时用 SetForegroundWindow+
// BringWindowToTop 强制提到 Z-order 最前（walk.Activate 在托盘回调上下文可能
// 不够可靠）。
// 菜单勾选框由调用方同步。
func activateLogWindow() {
	if !logWin.IsVisible() {
		logWin.Show()
		tr.SyncMenuState(true, st.ShowLogOnStartup, requestLogEnabled())
		return
	}

	// 已显示（未最小化）→ 直接强制前台。
	// walk.Activate 只走 SetActiveWindow，从托盘回调上下文触发时
	// SetForegroundWindow 才能保证把窗口提到 Z-order 最前；
	// BringWindowToTop 进一步防止 Z-order 顺序问题。
	if hwnd := win.HWND(logWin.Handle()); hwnd != 0 {
		win.SetForegroundWindow(hwnd)
		win.BringWindowToTop(hwnd)
	}
}

func main() {
	configPathFlag := flag.String("config", "config.toml", "path to config file")
	flag.Parse()
	configPath := *configPathFlag

	// exe 目录：从 PATH 启动时 os.Args[0] 可能只是文件名，用 os.Executable 取绝对路径。
	// 失败时退回 configPath 所在目录——两者共用同一段逻辑，保证始终落在
	// 一个绝对路径上，而不是隐式解析到 os.Getwd()。
	//
	// 回退分支必须走 filepath.Abs：filepath.Dir(configPath) 对 "config.toml"
	// 返回 "."，得到的是相对路径，与本次修复要消除的 cwd 相对缺陷同类。Abs 显式
	// 锚定到 cwd，让回退至少是确定的绝对路径。
	var baseDir string
	if exe, exeErr := os.Executable(); exeErr == nil {
		baseDir = filepath.Dir(exe)
	} else {
		fallbackDir, absErr := filepath.Abs(filepath.Dir(configPath))
		if absErr != nil {
			// Abs 仅在路径为空或 cwd 取不到时失败；此时退回系统临时目录，
			// 保证仍是绝对路径，绝不落入 cwd 相对缺陷。
			baseDir = os.TempDir()
			log.Printf("warn: os.Executable and filepath.Abs both failed, using temp dir %s: exe=%v abs=%v", baseDir, exeErr, absErr)
		} else {
			log.Printf("warn: os.Executable failed, using cwd-relative location %s instead of exe dir: %v", fallbackDir, exeErr)
			baseDir = fallbackDir
		}
	}

	// 确保配置路径是绝对路径，优先使用 baseDir。
	// IsAbs 守卫不能省：filepath.Join 遇到绝对的第二参数不会丢弃 baseDir，
	// 而是静默拼接（Join("/app", "/etc/f.toml") == "/app/etc/f.toml"），指向错误文件。
	if !filepath.IsAbs(configPath) {
		configPath = filepath.Join(baseDir, configPath)
	}

	createdNewConfig, ensureErr := config.EnsureConfigFile(configPath, defaultConfigTemplate)
	if ensureErr != nil {
		showError("配置文件创建失败", fmt.Sprintf("failed to create default config: %v\n\n路径: %s", ensureErr, configPath))
		return
	}

	conf, err := config.LoadConfig(configPath)
	if err != nil {
		showError("配置加载失败", fmt.Sprintf("failed to load config: %v\n\n路径: %s", err, configPath))
		return
	}
	// 界面状态独立存于用户目录 ~/.tinyproxyapi/state.json，不碰 config.toml
	var stateErr error
	statePath, stateErr = state.DefaultPath()
	if stateErr != nil {
		log.Printf("warn: failed to resolve state path: %v", stateErr)
	}
	st = state.Load(statePath)

	// 创建 walk 应用
	app := walk.App()

	// 创建日志窗口
	logWin, err = tray.ShowLogWindow()
	if err != nil {
		showError("日志窗口创建失败", fmt.Sprintf("failed to create log window: %v", err))
		return
	}

	// 根据界面状态决定是否在启动时显示日志窗口
	if st.ShowLogOnStartup {
		logWin.Show()
	}

	// 请求日志记录器：常驻在代理 handler 外层，由托盘菜单开关控制。
	//
	// 创建位置固定在日志窗口之后、托盘之前：告警闭包要用 logWin.AppendText，
	// 托盘回调要闭包捕获 rec。requestlog.New 不会打开文件——文件在用户第一次
	// 勾选菜单时才打开，打不开就当场告警并保持未勾选。
	//
	// 告警一律走日志窗口，绝不走 log 包：log 包在 out.Write 期间持锁，
	// 在其内部调用 log.* 会自锁死。
	reqLogPath, reqLogPathErr := requestlog.DefaultPath()
	rec = requestlog.New(reqLogPath, warnRequestLog)

	sink := newLogSink(logWin, conf.Log)

	// 监听地址在启动时确定一次：热重载只改 matcher 与限流上限，不改监听地址。
	addr := conf.Server.Addr
	// 端口冲突必须在创建托盘之前暴露：否则第二个实例会留下托盘图标，
	// 看起来在跑其实没监听（spec §5.5）。
	ln, err := listenOrError(addr)
	if err != nil {
		msg := fmt.Sprintf("端口 %s 已被占用，程序可能已经在运行", addr)
		log.Printf("server error: %s", msg)
		showError("启动失败", msg)
		_ = sink.Close()
		if logWin != nil {
			logWin.Hide()
		}
		os.Exit(1)
	}

	// 开机自启：先算本实例的参与方式，再读注册表初值并做一次自愈校正。
	//
	// 顺序有意为之：这一段必须早于创建托盘——菜单项的勾选初值与置灰状态
	// 都要在托盘建好前定下来。
	autostartPlan := resolveAutostartPlan(os.Getenv(envHomeDir), os.Getenv(envAutostartName))
	var autostartEnabled bool
	if !autostartPlan.participate {
		// 隔离实例：完全不碰注册表，菜单项置灰。
		log.Printf("info: %s", autostartPlan.reason)
	} else {
		autostart.SetValueName(autostartPlan.valueName)
		exePath, exeErr := os.Executable()
		if exeErr != nil {
			log.Printf("warn: 获取当前程序路径失败，开机自启不可用: %v", exeErr)
		} else {
			autostartCmd = autostart.Command(exePath, configPath)
			enabled, initErr := initAutostart(registryAutostart{}, autostartCmd)
			if initErr != nil {
				log.Printf("warn: 读取开机自启状态失败: %v", initErr)
			}
			autostartEnabled = enabled
		}
	}

	// 创建托盘；菜单在 NewTray 内部一次性构建，编排逻辑全部在本文件
	tr, err = tray.NewTray(app, tray.Handlers{
		OnOpenConfig: func() {
			openConfigFile(configPath)
		},
		OnToggleLog: toggleLogWindow,
		OnLeftClick: activateLogWindow,
		OnToggleStartup: func() {
			st.ShowLogOnStartup = !st.ShowLogOnStartup
			if saveErr := state.Save(statePath, st); saveErr != nil {
				log.Printf("failed to save state: %v", saveErr)
			}
			tr.SyncMenuState(logWin.IsVisible(), st.ShowLogOnStartup, requestLogEnabled())
		},
		// 「记录请求到文件」：开关失败只降级告警，菜单勾选框回到实际状态。
		OnToggleRequestLog: func() {
			enabled := toggleRequestLog(rec, reqLogPathErr, warnRequestLog)
			tr.SyncMenuState(logWin.IsVisible(), st.ShowLogOnStartup, enabled)
		},
		// 「开机自启动」：勾选即写注册表，取消勾选即删注册表值。
		// 写失败只降级告警（warn 一行），勾选框回滚到实际状态。
		OnToggleAutostart: func(want bool) {
			// 不参与的实例直接忽略（菜单项本就是灰的，这里是第二道保险）。
			// autostartCmd 为空说明取不到 exe 路径：此时若继续写，空串会被
			// 当成「删除」——那会把用户已有的自启项删掉，必须挡住。
			if !autostartPlan.participate || autostartCmd == "" {
				return
			}
			enabled, toggleErr := setAutostart(registryAutostart{}, want, autostartCmd, autostartEnabled)
			if toggleErr != nil {
				log.Printf("warn: 开机自启动切换失败: %v", toggleErr)
			}
			autostartEnabled = enabled
			tr.SyncAutostartState(enabled)
		},
		// 隔离实例（设了 TINYPROXYAPI_HOME 且没指定自启值名）不参与开机自启：
		// 菜单项置灰不可点。
		AutostartDisabled: !autostartPlan.participate,
		OnExit: func() {
			if tr != nil {
				tr.Destroy()
			}
			// 先关日志文件：保证句柄释放、尾部内容落盘，再退出进程。
			_ = sink.Close()
			// 请求日志文件同样在退出前关闭，释放句柄并让尾部内容落盘。
			if rec != nil {
				_ = rec.Close()
			}
			if logWin != nil {
				logWin.Hide()
			}
			os.Exit(0)
		},
	})
	if err != nil {
		showError("托盘创建失败", fmt.Sprintf("failed to create tray: %v", err))
		return
	}
	tr.SetTooltip("TinyProxyAPI")

	// 「开机自启动」的勾选初值 = 注册表里的实际状态。
	tr.SyncAutostartState(autostartEnabled)

	// 建立初始勾选状态（NewTray 拿不到状态值，故在此设定一次）
	tr.SyncMenuState(logWin.IsVisible(), st.ShowLogOnStartup, requestLogEnabled())

	// 关闭按钮会在 tray 包内部隐藏日志窗口（tray 包拦截 Closing 改成 Hide），
	// main_windows.go 只能通过这个回调感知到。回调触发时窗口已经隐藏，所以按当前可见性
	// 同步即可。最小化走 Windows 原生最小化、不隐藏，因此不经过这个回调——
	// 此时勾选框会保持已勾选，直到下一次菜单交互才刷新（walk 没有最小化事件，
	// 要即时更新只能加窗口过程钩子或轮询）。
	logWin.SetOnHidden(func() {
		tr.SyncMenuState(logWin.IsVisible(), st.ShowLogOnStartup, requestLogEnabled())
	})

	srv := newProxy(configPath, conf, sink, rec)
	go func() {
		log.Printf("server listening on %s", addr)
		if err := http.Serve(ln, srv); err != nil {
			log.Printf("server error: %v", err)
		}
	}()

	if createdNewConfig {
		walk.MsgBox(
			tr.MainWindow(),
			"提示",
			fmt.Sprintf("未检测到配置文件，已为您自动生成默认配置文件 config.toml。\n\n代理服务已在系统托盘运行。点击“确定”后将自动为您打开配置文件，请填写您的 API Key 与模型配置后保存，保存后将自动热重载生效。\n\n配置文件路径:\n%s", configPath),
			walk.MsgBoxIconInformation,
		)
		openConfigFile(configPath)
	}

	// 运行消息循环
	tr.MainWindow().Run()
}
