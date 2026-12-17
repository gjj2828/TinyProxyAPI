//go:build windows

// Package autostart 管理「开机自启动」。
//
// 机制是 Windows 惯用的当前用户 Run 键：
//
//	HKCU\Software\Microsoft\Windows\CurrentVersion\Run
//	└─ TinyProxyAPI = "\"D:\path\to\TinyProxyAPI.exe\""
//
// 用 HKCU 而非 HKLM：不需要管理员权限，改动只影响当前用户。
//
// 本包只管注册表读写与命令行拼装：不读环境变量、不写日志、不碰配置文件。
// 「本实例是否参与开机自启、用哪个值名」由调用方算好后通过
// SetValueName 传进来。
package autostart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// DefaultValueName 是 Run 键下的默认值名。改这个名字等于换了一个开关，
// 旧的值会残留在注册表里，所以固定不变。
const DefaultValueName = "TinyProxyAPI"

// runKeyPath 是 HKCU 下的 Run 键路径；valueName 是其下的值名。
// 两者做成包内变量：单测注入自建子键，绝不碰用户真实的 Run 键。
var (
	runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	valueName  = DefaultValueName
)

// SetValueName 设置 Run 键下的值名。空字符串被忽略（保持原值）。
func SetValueName(name string) {
	if name != "" {
		valueName = name
	}
}

// ValueName 返回当前使用的值名。
func ValueName() string { return valueName }

// Command 按 spec §5.1 拼出应当写入 Run 键的命令行。纯函数，不碰注册表。
//
// configPath 等于 exe 目录下的 config.toml（默认情形）时只写 exe 路径；
// 否则追加 --config "<绝对路径>"。比较时先 filepath.Clean，且不区分大小写
// （Windows 上 D:\A 与 d:\a 是同一个文件）。
func Command(exePath, configPath string) string {
	exe := filepath.Clean(exePath)
	quoted := `"` + exe + `"`
	if configPath == "" {
		return quoted
	}
	if samePath(filepath.Join(filepath.Dir(exe), "config.toml"), configPath) {
		return quoted
	}
	return quoted + ` --config "` + filepath.Clean(configPath) + `"`
}

// samePath 判断两个路径是否指向同一个文件（Clean 后不区分大小写比较）。
func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// Current 读出 Run 键下的当前值。值不存在时返回空串与 nil。
func Current() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("打开注册表 Run 键失败: %w", err)
	}
	defer k.Close()

	v, _, err := k.GetStringValue(valueName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("读取注册表 Run 键的值 %s 失败: %w", valueName, err)
	}
	return v, nil
}

// Enabled 返回开机自启是否处于启用状态。键或值不存在一律视为未启用。
func Enabled() (bool, error) {
	v, err := Current()
	if err != nil {
		return false, err
	}
	return v != "", nil
}

// Set 写入命令行；cmd 为空串表示删除该值。
// 删除是幂等的：键或值不存在都算成功。
func Set(cmd string) error {
	if cmd == "" {
		return deleteValue()
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return fmt.Errorf("创建注册表 Run 键失败: %w", err)
	}
	defer k.Close()

	if err := k.SetStringValue(valueName, cmd); err != nil {
		return fmt.Errorf("写入注册表 Run 键的值 %s 失败: %w", valueName, err)
	}
	return nil
}

// deleteValue 删除 Run 键里的值。键或值不存在都算成功（幂等）。
func deleteValue() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("打开注册表 Run 键失败: %w", err)
	}
	defer k.Close()

	if err := k.DeleteValue(valueName); err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("删除注册表 Run 键的值 %s 失败: %w", valueName, err)
	}
	return nil
}

type RepairStatus int

const (
	RepairNotNeeded RepairStatus = iota // 没有该值，或已指向当前 exe
	RepairRepaired                      // 旧目标 exe 不存在，已改写
	RepairKept                          // 旧目标 exe 仍存在但不是当前 exe，故意不改写
)

// Repair 按 spec §5.6 做一次自愈校正，返回三态结果。
//
// 只在「旧目标 exe 已不存在」时改写：旧目标仍存在（哪怕不是当前 exe）时
// 故意不改写，避免劫持用户自己的开机自启项与开发产物。
// 注册表里没有该值时不凭空创建（用户没启用过自启）。
func Repair(cmd string) (RepairStatus, error) {
	cur, err := Current()
	if err != nil {
		return RepairNotNeeded, err
	}
	if cur == "" {
		return RepairNotNeeded, nil
	}

	oldExe := exeFromCommand(cur)
	if oldExe == "" {
		// 值解析不出 exe 路径：无从判断有效性，视为失效并改写。
		if err := Set(cmd); err != nil {
			return RepairNotNeeded, err
		}
		return RepairRepaired, nil
	}

	if _, statErr := os.Stat(oldExe); statErr == nil {
		// 旧目标仍存在：不改写。若它就是当前 exe，则无事可做。
		if samePath(oldExe, exeFromCommand(cmd)) {
			return RepairNotNeeded, nil
		}
		return RepairKept, nil
	}

	// 旧目标 exe 已不存在：真·失效，按当前 exe 与 config 重写整条命令。
	if err := Set(cmd); err != nil {
		return RepairNotNeeded, err
	}
	return RepairRepaired, nil
}

// exeFromCommand 从命令行里取出 exe 路径。
//
// 写入的命令行总是以带双引号的 exe 路径开头，因此取第一对双引号之间的内容；
// 没有引号时取第一个空格之前的内容。解析不出时返回空串。
func exeFromCommand(cmd string) string {
	s := strings.TrimSpace(cmd)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		if i := strings.Index(s[1:], `"`); i >= 0 {
			return s[1 : 1+i]
		}
		return ""
	}
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i]
	}
	return s
}
