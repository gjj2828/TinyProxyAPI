package main

import (
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/gjj2828/TinyProxyAPI/autostart"
	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/handler"
	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/logfile"
	"github.com/gjj2828/TinyProxyAPI/matcher"
	"github.com/gjj2828/TinyProxyAPI/requestlog"
	"github.com/gjj2828/TinyProxyAPI/routing"
	"github.com/gjj2828/TinyProxyAPI/signal"
	"github.com/gjj2828/TinyProxyAPI/state"
	"github.com/gjj2828/TinyProxyAPI/tray"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

//go:embed config.toml.example
var defaultConfigTemplate []byte

var (
	shell32          = syscall.NewLazyDLL("shell32.dll")
	procShellExecute = shell32.NewProc("ShellExecuteW")
)

var (
	conf       *config.Config
	tr         *tray.Tray
	logWin     *tray.LogWindow
	configPath string
	st         *state.State
	statePath  string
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

// applyLimits 把配置里的 rpm 同步到限流器注册表。
//
// 上限只在这里更新（重载方单向推送），请求路径不回写上限，
// 这样「重载前读到旧 matcher 的请求」不会把上限改回旧值。
// 不在配置里的平台保持原上限不变，其窗口历史也保留。
func applyLimits(cfg *config.Config, reg *limiter.Registry) {
	limits := make(map[string]int, len(cfg.Platforms))
	for id, p := range cfg.Platforms {
		limits[id] = p.RPM
	}
	reg.SetLimits(limits)
}

// applyReload 执行一次配置热重载：同步各平台的 rpm 上限并替换 matcher，
// 并把新的日志配置推给日志出口。
//
// 注册表由调用方持有并跨重载复用（这里绝不重建），因此同一 platform id
// 的限流器始终是同一个，窗口内已用的配额不会因为改配置而清零——
// 否则用户改一次配置就能让一批请求同时涌向上游，等于绕过限流。
//
// 顺序固定为先同步上限、再替换 matcher：这样在 matcher 换掉之前，
// 上限已经是最新的。
//
// sink 为 nil 时，对它调用 Apply 走的是 nil 接收者的空操作，等价于跳过
// 日志配置推送——这样不涉及日志的调用方（测试）无需准备 sink。
func applyReload(newCfg *config.Config, reg *limiter.Registry, h *handler.ProxyHandler, sink *logSink) {
	applyLimits(newCfg, reg)
	h.Update(matcher.NewMatcher(newCfg))
	sink.Apply(newCfg.Log)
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
	configPath = *configPathFlag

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

	var err error
	conf, err = config.LoadConfig(configPath)
	if err != nil {
		showError("配置加载失败", fmt.Sprintf("failed to load config: %v\n\n路径: %s", err, configPath))
		return
	}
	// 初始加载是修订号 1：修订号随 matcher 的配置快照流转进轮询注册表，
	// 用于识别旧 revision 的迟到在途请求（见 config.Config.Revision 注释）。
	conf.Revision = 1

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

	// 日志双出口：窗口 + 按体积轮转的日志文件。
	//
	// 装配顺序：先建 sink 并设好窗口上限，再按配置打开日志文件，
	// 最后把 log 包的输出口指向 sink。打开文件失败时降级为「只写窗口」，
	// 原因写进窗口（此时日志出口还没接上，不能指望 log 包）。
	sink := &logSink{win: logWin}
	sink.win.SetMaxLines(conf.Log.MaxLines)
	if conf.Log.LogToFile {
		path, pathErr := logfile.DefaultPath()
		if pathErr != nil {
			logWin.AppendText("warn: log file disabled: " + pathErr.Error() + "\n")
		} else {
			w, fileErr := logfile.New(path, int64(conf.Log.MaxFileMB)*1024*1024, conf.Log.KeepFiles)
			if fileErr != nil {
				logWin.AppendText("warn: log file disabled: " + fileErr.Error() + "\n")
			} else {
				if _, markerErr := w.Write([]byte(logfile.StartupMarker(time.Now()))); markerErr != nil {
					if isRotateError(markerErr) {
						// 轮转失败：内容其实已经落盘，文件仍然可用——只告警。
						logWin.AppendText("warn: log file rotate failed (content still written): " +
							markerErr.Error() + "\n")
					} else {
						logWin.AppendText("warn: log file write failed: " + markerErr.Error() + "\n")
						// 启动标记都写不进去，说明这个句柄不可用：关掉它并放弃文件日志，
						// 否则每条日志都会先失败一次。
						_ = w.Close()
					}
				} else {
					sink.file = w
					sink.path = path
				}
			}
		}
	}

	// 将日志输出重定向到窗口与日志文件
	log.SetOutput(sink)
	log.SetFlags(log.LstdFlags)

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
	// main.go 只能通过这个回调感知到。回调触发时窗口已经隐藏，所以按当前可见性
	// 同步即可。最小化走 Windows 原生最小化、不隐藏，因此不经过这个回调——
	// 此时勾选框会保持已勾选，直到下一次菜单交互才刷新（walk 没有最小化事件，
	// 要即时更新只能加窗口过程钩子或轮询）。
	logWin.SetOnHidden(func() {
		tr.SyncMenuState(logWin.IsVisible(), st.ShowLogOnStartup, requestLogEnabled())
	})

	// 启动 HTTP 服务器
	m := matcher.NewMatcher(conf)
	// 限流器注册表跨热重载存活：同一个 platform id 始终复用同一个限流器，
	// 因此改配置不会清空已用配额，避免瞬间向上游倾泻一批请求。
	registry := limiter.NewRegistry(limiter.DefaultWindow)
	applyLimits(conf, registry)
	// 轮询注册表与限流注册表同处创建、同样跨热重载存活（applyReload 只替换
	// matcher，不碰 rotator）：轮询位置不因改配置而丢失；
	// 旧 revision 的迟到在途请求由注册表按 revision 拒绝改写状态。
	rotator := routing.NewRegistry()
	h := handler.NewProxyHandler(m, registry, rotator)

	// 请求日志中间件常驻在代理 handler 外层：它不是在开启时才挂上去，
	// 而是始终包在外面，由 recorder 的开关决定每个请求是否记录。
	// applyReload 仍然接收 h（不是 srv）：热重载要更新的是 handler 内部的
	// matcher，中间隔一层包装不影响它。
	srv := rec.Middleware(h)

	go func() {
		log.Printf("server listening on %s", addr)
		if err := http.Serve(ln, srv); err != nil {
			log.Printf("server error: %v", err)
		}
	}()

	// 热重载：合并两种重载触发 SIGHUP（Linux/Mac）+ 配置文件变化（跨平台）。
	// 任一来源触发都会通过同一个 channel 通知重载逻辑。
	reload := make(chan struct{}, 1)

	hup := signal.Watch()
	go func() {
		for range hup {
			select {
			case reload <- struct{}{}:
			default:
			}
		}
	}()

	if fileCh, err := signal.WatchConfig(configPath); err != nil {
		log.Printf("warn: file watcher disabled: %v", err)
	} else {
		go func() {
			for range fileCh {
				select {
				case reload <- struct{}{}:
				default:
				}
			}
		}()
	}

	// 处理热重载信号。
	// revision 在 goroutine 启动前初始化为当前配置的修订号：此后它只属于
	// 这个 goroutine（每次重载成功才递增，失败不递增），随新 matcher 的
	// 配置快照流转给轮询注册表，用于识别旧 revision 的迟到在途请求。
	revision := conf.Revision
	go func() {
		for range reload {
			log.Println("reloading config...")
			newCfg, err := config.LoadConfig(configPath)
			if err != nil {
				// 加载失败：不递增 revision，轮询注册表继续认旧 revision。
				log.Printf("failed to reload config: %v", err)
				continue
			}
			// 加载成功才递增，并把新修订号写进新配置：它随 matcher 快照
			// 进入轮询注册表，revision 只随配置流转，不回写全局 conf。
			revision++
			newCfg.Revision = revision
			// 复用现有 handler 与注册表：仅同步 rpm 上限并原子替换 matcher 指针。
			// 这样 HTTP server 持有的 handler 永远不变，但 ServeHTTP
			// 内部每次都会 Load 最新 matcher，新请求立即走新配置；
			// 注册表不重建，因此窗口历史（已用配额）与轮询位置得以保留。
			applyReload(newCfg, registry, h, sink)
			// 注意：这里**不要**把 newCfg 写回全局 conf。
			// 启动之后全局 conf 再无人读取（matcher 与限流上限都持有各自的快照），
			// 这次写入既是无用功，又会和读取 conf 的 goroutine 形成数据竞争。
			log.Println("config reloaded successfully")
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

// logWindow 是日志窗口的最小接口：*tray.LogWindow 天然满足它，
// 测试里用假窗口实现，便于断言「窗口收到了什么」。
type logWindow interface {
	AppendText(text string)
	SetMaxLines(n int)
}

// logFileWriter 是日志文件写入器需要的最小能力集合。
//
// 抽成接口是为了可测：轮转失败与写入失败的处理不同，而轮转失败只有在
// *logfile.Writer 真的去轮转时才发生，用接口就能注入一个"专门返回轮转错误"
// 的假实现，直接验证 sink 的分支。
//
// *logfile.Writer 天然满足本接口。
type logFileWriter interface {
	Write(p []byte) (int, error)
	Close() error
	SetLimits(maxBytes int64, keep int)
}

// logFileFailureThreshold 是「连续写失败多少次才放弃文件日志」的阈值。
//
// 规格 C：写入中途失败 → 记一次告警，之后继续尝试；若持续失败才放弃。
// 单次失败就放弃会让一次偶发错误（磁盘瞬时繁忙、文件被短暂占用）永久
// 关掉文件日志，因此这里要求连续失败 3 次；中间任何一次成功写入都会把
// 计数清零。
const logFileFailureThreshold = 3

// logSink 实现 io.Writer，把每条日志同时送到日志窗口与日志文件。
//
// 两个出口**各写各的**，不用 io.MultiWriter 串起来：两边的失败处理不同
// ——窗口侧写失败可以忽略（控件只是显示），文件侧写失败要降级并告警；
// 串起来的话其中一边的错误会连累另一边。
//
// 死锁红线：Write 内部**禁止调用任何 log.* 函数**。log 包在 out.Write 期间
// 持有 outMu，同一个 goroutine 二次调用会自锁。失败上报只能直接写窗口控件。
type logSink struct {
	mu  sync.Mutex
	win logWindow
	// file 是当前打开的日志文件；nil 表示文件日志已关闭（未启用或已放弃）。
	file logFileWriter
	path string
	// failCount 是连续写失败的次数；成功写入一次即清零。
	failCount int
}

// Write 把一条日志写到窗口与文件。
//
// 返回值恒为 len(p), nil：日志写失败不应让 log 包报错（那会把日志失败
// 放大成调用方的错误）。文件写失败时把原因写进窗口；**连续**失败达到
// logFileFailureThreshold 次才放弃文件日志（关掉句柄并把 s.file 置 nil），
// 单次失败只告警并继续尝试（规格 C）。代理继续正常运行。
//
// 轮转失败与写入失败分开处理：
//   - 轮转失败（*logfile.RotateError）：本次内容**已经落盘**，文件仍然可用，
//     因此只告警、绝不关闭文件；
//   - 写入失败：数据真的丢了，按「连续 N 次才放弃」处理。
//
// 锁的边界：窗口调用（AppendText / SetMaxLines）现在是把整段逻辑投递到
// UI 线程执行（walk 的 Synchronize，**不阻塞**），因此可以在锁外调用；
// 即使将来换回阻塞式实现，也不应在持有 s.mu 时调用——否则「UI 线程写日志
// → 等 s.mu」与「热重载持 s.mu → 等 UI 线程」会互锁。
func (s *logSink) Write(p []byte) (int, error) {
	if s == nil {
		return len(p), nil
	}

	if s.win != nil {
		// 窗口侧由 *tray.LogWindow 自己做 CRLF 规范化与行数截断。
		s.win.AppendText(string(p))
	}

	s.mu.Lock()
	var fileErr error
	var rotateErr error
	if s.file != nil {
		// 文件侧独立做一次 CRLF 规范化。
		_, err := s.file.Write([]byte(logfile.ToCRLF(string(p))))
		switch {
		case err == nil:
			// 成功写入：连续失败计数清零。
			s.failCount = 0
		case isRotateError(err):
			// 轮转失败：数据已落盘，文件仍可用——只告警，不关闭文件。
			// 写入本身是成功的，连续失败计数照常清零。
			rotateErr = err
			s.failCount = 0
		default:
			// 真正的写失败：连续失败达到阈值才放弃文件日志。
			fileErr = err
			s.failCount++
			if s.failCount >= logFileFailureThreshold {
				// 失效的句柄必须先关掉再置 nil：Windows 上不关的话句柄会一直占用到
				// 进程退出，用户届时连日志文件都删不掉。
				_ = s.file.Close()
				s.file = nil
			}
		}
	}
	s.mu.Unlock()

	if fileErr != nil && s.win != nil {
		// 失败上报只能走窗口：此处调用 log.* 会死锁（见类型注释）。
		s.win.AppendText("warn: log file write failed: " + fileErr.Error() + "\n")
	}
	if rotateErr != nil && s.win != nil {
		// 轮转失败单独告警，文案与"写入失败"区分开：内容已经落盘，
		// 文件日志仍在继续工作。
		s.win.AppendText("warn: log file rotate failed (content still written): " +
			rotateErr.Error() + "\n")
	}

	return len(p), nil
}

// isRotateError 判断 err 是否是「轮转失败」。
func isRotateError(err error) bool {
	var re *logfile.RotateError
	return errors.As(err, &re)
}

// Apply 按新配置调整日志出口，用于配置热重载。
//
// 窗口行数上限立即生效（窗口侧会把裁剪动作投递给 UI 线程执行）。文件侧：
//   - log_to_file = false：关闭文件并置 nil，此后不再写文件；
//   - log_to_file = true：文件没开就按 path 打开，已开则只改轮转参数
//     （SetLimits 在下次轮转时生效，不重建文件）。
//
// 打开失败只降级（保持文件关闭），失败原因写进窗口——不调用 log.*。
// 关闭失败同样写进窗口：句柄没释放的话，用户可能连日志文件都删不掉。
func (s *logSink) Apply(cfg config.LogConfig) {
	if s == nil {
		return
	}

	// 窗口调用在锁外（见 Write 的锁边界说明）。
	if s.win != nil {
		s.win.SetMaxLines(cfg.MaxLines)
	}

	maxBytes := int64(cfg.MaxFileMB) * 1024 * 1024
	keep := cfg.KeepFiles

	var failErr error
	var closeErr error
	s.mu.Lock()
	switch {
	case !cfg.LogToFile:
		if s.file != nil {
			// 关闭失败要被看到：句柄没释放的话用户可能删不掉日志文件。
			closeErr = s.file.Close()
			s.file = nil
			s.failCount = 0
		}
	case s.file != nil:
		// 单文件上限与保留份数在下次轮转时生效，故只更新参数、不重建文件。
		s.file.SetLimits(maxBytes, keep)
	default:
		path := s.path
		if path == "" {
			resolved, err := logfile.DefaultPath()
			if err != nil {
				failErr = err
				break
			}
			path = resolved
			s.path = resolved
		}
		w, err := logfile.New(path, maxBytes, keep)
		if err != nil {
			failErr = err
			break
		}
		s.file = w
		s.failCount = 0
	}
	s.mu.Unlock()

	if failErr != nil && s.win != nil {
		s.win.AppendText("warn: log file disabled: " + failErr.Error() + "\n")
	}
	if closeErr != nil && s.win != nil {
		s.win.AppendText("warn: log file close failed: " + closeErr.Error() + "\n")
	}
}

// Close 关闭日志文件（若已打开）。退出前调用，保证文件句柄释放、尾部内容落盘。
func (s *logSink) Close() error {
	if s == nil {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	return err
}
