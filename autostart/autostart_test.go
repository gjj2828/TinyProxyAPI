//go:build windows

package autostart

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// TestCommand_DefaultConfigPathOnlyQuotesExe 默认情形（config.toml 在 exe 旁边）：
// 命令行只有带引号的 exe 路径，不带 --config。
func TestCommand_DefaultConfigPathOnlyQuotesExe(t *testing.T) {
	got := Command(`D:\App\TinyProxyAPI.exe`, `D:\App\config.toml`)
	want := `"D:\App\TinyProxyAPI.exe"`
	if got != want {
		t.Errorf("默认情形命令行 = %q, want %q", got, want)
	}
}

// TestCommand_AppendsConfigFlagWhenConfigOutsideExeDir 配置在别处时必须带
// --config，否则开机后静默加载了另一份配置（Review Focus 1）。
func TestCommand_AppendsConfigFlagWhenConfigOutsideExeDir(t *testing.T) {
	got := Command(`D:\App\TinyProxyAPI.exe`, `D:\other\config.toml`)
	want := `"D:\App\TinyProxyAPI.exe" --config "D:\other\config.toml"`
	if got != want {
		t.Errorf("命令行 = %q, want %q", got, want)
	}
}

// TestCommand_DefaultCaseInsensitive 路径大小写不同但指向同一文件时，
// 仍判定为默认情形（Windows 上 D:\A 与 d:\a 是同一个文件）。
func TestCommand_DefaultCaseInsensitive(t *testing.T) {
	got := Command(`D:\App\TinyProxyAPI.exe`, `d:\app\config.toml`)
	if strings.Contains(got, "--config") {
		t.Errorf("同一文件的大小写差异不应触发 --config，实际 %q", got)
	}
}

// TestCommand_QuotesExePathWithSpaces 路径含空格时必须整体加双引号，
// 否则 Windows 按空格截断命令行，开机静默不启动（Review Focus 2）。
func TestCommand_QuotesExePathWithSpaces(t *testing.T) {
	got := Command(`D:\My App\TinyProxyAPI.exe`, `D:\My App\config.toml`)
	if !strings.HasPrefix(got, `"D:\My App\TinyProxyAPI.exe"`) {
		t.Errorf("exe 路径应整体加引号，实际 %q", got)
	}
	if strings.Contains(got, "--config") {
		t.Errorf("同目录下的 config.toml 不应触发 --config，实际 %q", got)
	}
}

// TestCommand_EmptyConfigPath 只有 exe 路径。
func TestCommand_EmptyConfigPath(t *testing.T) {
	got := Command(`D:\App\TinyProxyAPI.exe`, "")
	if got != `"D:\App\TinyProxyAPI.exe"` {
		t.Errorf("空 configPath 时命令行 = %q", got)
	}
}

// useTestRegistry 把包内的键路径与值名换成自建测试键，并在测试结束后清理。
// 绝不碰用户真实的 Run 键。
func useTestRegistry(t *testing.T) {
	t.Helper()
	origPath, origName := runKeyPath, valueName
	runKeyPath = `Software\TinyProxyAPI-Test\` + strconv.FormatInt(time.Now().UnixNano(), 36)
	valueName = "TinyProxyAPI-Test-Value"
	t.Cleanup(func() {
		registry.DeleteKey(registry.CURRENT_USER, runKeyPath)
		// 父目录也一并删掉，免得留下空壳。
		registry.DeleteKey(registry.CURRENT_USER, `Software\TinyProxyAPI-Test`)
		runKeyPath, valueName = origPath, origName
	})
}

// TestEnabled_KeyMissingReturnsFalseNil 键不存在时返回 false, nil 而不是错误。
func TestEnabled_KeyMissingReturnsFalseNil(t *testing.T) {
	useTestRegistry(t)
	enabled, err := Enabled()
	if err != nil {
		t.Fatalf("键不存在不应返回错误，实际 %v", err)
	}
	if enabled {
		t.Error("键不存在时 Enabled 应为 false")
	}
}

// TestSetAndCurrent 写入后 Current 读回同一个值。
func TestSetAndCurrent(t *testing.T) {
	useTestRegistry(t)
	cmd := Command(`D:\App\TinyProxyAPI.exe`, `D:\App\config.toml`)
	if err := Set(cmd); err != nil {
		t.Fatalf("Set 失败: %v", err)
	}
	got, err := Current()
	if err != nil {
		t.Fatalf("Current 失败: %v", err)
	}
	if got != cmd {
		t.Errorf("Current = %q, want %q", got, cmd)
	}
	enabled, err := Enabled()
	if err != nil || !enabled {
		t.Errorf("写入后 Enabled 应为 true，实际 %v, %v", enabled, err)
	}
}

// TestSetEmptyDeletesValue 空串表示删除；重复删除幂等，不报错。
func TestSetEmptyDeletesValue(t *testing.T) {
	useTestRegistry(t)
	if err := Set(Command(`D:\App\TinyProxyAPI.exe`, ``)); err != nil {
		t.Fatalf("首次 Set 失败: %v", err)
	}
	if err := Set(""); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	got, err := Current()
	if err != nil {
		t.Fatalf("Current 失败: %v", err)
	}
	if got != "" {
		t.Errorf("删除后 Current 应为空，实际 %q", got)
	}
	if err := Set(""); err != nil {
		t.Errorf("重复删除应幂等，实际报错 %v", err)
	}
}

// TestRepair_NoValueDoesNotCreate 注册表里没有该值时不动它，也不凭空创建。
func TestRepair_NoValueDoesNotCreate(t *testing.T) {
	useTestRegistry(t)
	status, err := Repair(Command(`D:\App\TinyProxyAPI.exe`, ``))
	if err != nil {
		t.Fatalf("Repair 失败: %v", err)
	}
	if status != RepairNotNeeded {
		t.Errorf("未启用时应为 RepairNotNeeded，实际 %v", status)
	}
	got, _ := Current()
	if got != "" {
		t.Errorf("未启用时不应凭空创建值，实际 %q", got)
	}
}

// TestRepair_RewritesWhenOldExeMissing 旧目标 exe 不存在 → 改写（Review Focus 5）。
func TestRepair_RewritesWhenOldExeMissing(t *testing.T) {
	useTestRegistry(t)
	missing := filepath.Join(t.TempDir(), "gone", "TinyProxyAPI.exe")
	if err := Set(Command(missing, "")); err != nil {
		t.Fatalf("Set 失败: %v", err)
	}
	cmd := Command(`D:\App\TinyProxyAPI.exe`, ``)
	status, err := Repair(cmd)
	if err != nil {
		t.Fatalf("Repair 失败: %v", err)
	}
	if status != RepairRepaired {
		t.Errorf("旧目标不存在时应为 RepairRepaired，实际 %v", status)
	}
	got, _ := Current()
	if got != cmd {
		t.Errorf("改写后值 = %q, want %q", got, cmd)
	}
}

// TestRepair_KeepsWhenOldExeStillExists 旧目标 exe 仍存在（开发产物）→ 绝不改写。
func TestRepair_KeepsWhenOldExeStillExists(t *testing.T) {
	useTestRegistry(t)
	existing := filepath.Join(t.TempDir(), "TinyProxyAPI.exe")
	if err := os.WriteFile(existing, []byte("x"), 0o644); err != nil {
		t.Fatalf("准备旧 exe 失败: %v", err)
	}
	old := Command(existing, "")
	if err := Set(old); err != nil {
		t.Fatalf("Set 失败: %v", err)
	}
	status, err := Repair(Command(`D:\App\TinyProxyAPI.exe`, ``))
	if err != nil {
		t.Fatalf("Repair 失败: %v", err)
	}
	if status != RepairKept {
		t.Errorf("旧目标仍存在时应为 RepairKept，实际 %v", status)
	}
	got, _ := Current()
	if got != old {
		t.Errorf("旧目标仍存在时不得改写，实际 %q", got)
	}
}
