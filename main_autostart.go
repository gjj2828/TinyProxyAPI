//go:build windows

// main_autostart.go
// 开机自启的接线：参与规则、注册表后端、开关切换与启动时的自愈校正。
//
// 本文件不碰 UI：托盘菜单项在 tray 包里，注册表读写在 autostart 包里，
// 这里只负责把两者按 spec §5.7 的规则接起来。
package main

import (
	"errors"
	"log"
	"strings"

	"github.com/gjj2828/TinyProxyAPI/autostart"
)

// 环境变量名：
//   - envHomeDir：非空表示本实例是隔离实例（worktree 验收、并行跑第二份）。
//   - envAutostartName：非空表示本实例参与开机自启，并作为 Run 键下的值名。
const (
	envHomeDir       = "TINYPROXYAPI_HOME"
	envAutostartName = "TINYPROXYAPI_AUTOSTART_NAME"
)

// autostartPlan 描述本实例在开机自启上的参与方式。
type autostartPlan struct {
	// participate 为 false 时，托盘菜单项置灰不可点，且完全不碰注册表。
	participate bool
	// valueName 是 Run 键下的值名；participate 为 true 时有效。
	valueName string
	// reason 说明为什么不参与，写进日志窗口（菜单项没有悬停提示，灰字无法自解释）。
	reason string
}

// resolveAutostartPlan 按 spec §5.7 的表算出本实例的参与方式。
//
//	HOME 未设 + NAME 未设 → 参与，值名 TinyProxyAPI
//	HOME 未设 + NAME 已设 → 参与，值名 = NAME
//	HOME 已设 + NAME 未设 → 不参与（置灰），完全不碰注册表
//	HOME 已设 + NAME 已设 → 参与，值名 = NAME
func resolveAutostartPlan(home, name string) autostartPlan {
	name = strings.TrimSpace(name)
	if name != "" {
		return autostartPlan{participate: true, valueName: name}
	}
	if strings.TrimSpace(home) != "" {
		return autostartPlan{
			participate: false,
			valueName:   "",
			reason:      "本实例设置了 " + envHomeDir + "，不参与开机自启",
		}
	}
	return autostartPlan{participate: true, valueName: autostart.DefaultValueName}
}

// autostartStore 是开机自启注册表操作的后端接口。
//
// 抽成接口是为了可测：真实后端会写用户真实的 Run 键，单测不能碰它。
type autostartStore interface {
	// Current 返回当前值；未启用时返回空串。
	Current() (string, error)
	// Set 写入命令行；cmd 为空串表示删除该值。
	Set(cmd string) error
	// Repair 做一次自愈校正，返回三态结果。
	Repair(cmd string) (autostart.RepairStatus, error)
}

// registryAutostart 是真实后端，委托给 autostart 包。
type registryAutostart struct{}

func (registryAutostart) Current() (string, error) { return autostart.Current() }
func (registryAutostart) Set(cmd string) error     { return autostart.Set(cmd) }
func (registryAutostart) Repair(cmd string) (autostart.RepairStatus, error) {
	return autostart.Repair(cmd)
}

// setAutostart 写入/删除注册表值，返回写入后的实际状态。
//
// 写失败时返回 prev（写失败就是没改成）并带上错误：调用方据此把菜单
// 勾选框回滚到实际状态，不留「勾着但没生效」的错觉。
func setAutostart(store autostartStore, want bool, cmd string, prev bool) (bool, error) {
	if want && cmd == "" {
		// 空命令行在 Set 里意味着「删除」：开启时必须挡住，
		// 否则会把用户已有的自启项删掉。
		return prev, errors.New("开机自启命令行为空，无法开启")
	}
	payload := cmd
	if !want {
		payload = ""
	}
	if err := store.Set(payload); err != nil {
		return prev, err
	}
	return want, nil
}

// initAutostart 启动时读取注册表状态并做一次自愈校正，返回菜单勾选框的初值。
//
// 自愈只在本实例自己的值名上做（autostart 包的值名已被 SetValueName 设好）。
// 读失败时返回 false 与错误：调用方按未勾选显示并记一行 warn，程序照常运行。
func initAutostart(store autostartStore, cmd string) (bool, error) {
	cur, err := store.Current()
	if err != nil {
		return false, err
	}
	enabled := cur != ""

	// 自愈：只有旧目标 exe 不存在时才改写（见 autostart.Repair）。
	status, repErr := store.Repair(cmd)
	switch {
	case repErr != nil:
		// 自愈失败不阻断启动：只记一行 warn，下次启动再试。
		return enabled, repErr
	case status == autostart.RepairRepaired:
		log.Printf("开机自启路径已失效，已自动更新为当前路径")
	case status == autostart.RepairKept:
		log.Printf("注册表里的开机自启指向另一个仍然存在的可执行文件，未改动")
	}
	return enabled, nil
}
