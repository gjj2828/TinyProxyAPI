//go:build windows

package main

import (
	"errors"
	"testing"

	"github.com/gjj2828/TinyProxyAPI/autostart"
)

// TestResolveAutostartPlan_Table 覆盖 spec §5.7 的四种组合（Review Focus 4）。
func TestResolveAutostartPlan_Table(t *testing.T) {
	cases := []struct {
		name       string
		home       string
		autoName   string
		wantPart   bool
		wantValue  string
		wantReason bool
	}{
		{"主实例：两个变量都没设", "", "", true, "TinyProxyAPI", false},
		{"主实例：只设了自启名字", "", "TinyProxyAPI-dev", true, "TinyProxyAPI-dev", false},
		{"隔离实例：只设了 HOME", "C:\\tmp\\tp", "", false, "", true},
		{"隔离实例：两个都设", "C:\\tmp\\tp", "TinyProxyAPI-dev", true, "TinyProxyAPI-dev", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveAutostartPlan(tc.home, tc.autoName)
			if got.participate != tc.wantPart {
				t.Errorf("participate = %v, want %v", got.participate, tc.wantPart)
			}
			if got.valueName != tc.wantValue {
				t.Errorf("valueName = %q, want %q", got.valueName, tc.wantValue)
			}
			if (got.reason != "") != tc.wantReason {
				t.Errorf("reason = %q, wantReason %v", got.reason, tc.wantReason)
			}
		})
	}
}

// fakeAutostart 是可替换的注册表后端。
type fakeAutostart struct {
	cur      string
	setCalls []string
	setErr   error
	repaired autostart.RepairStatus
	repErr   error
}

func (f *fakeAutostart) Current() (string, error) { return f.cur, nil }
func (f *fakeAutostart) Set(cmd string) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.setCalls = append(f.setCalls, cmd)
	if cmd == "" {
		f.cur = ""
	} else {
		f.cur = cmd
	}
	return nil
}
func (f *fakeAutostart) Repair(cmd string) (autostart.RepairStatus, error) {
	return f.repaired, f.repErr
}

// TestSetAutostart_WritesCommandWhenEnabling 开启时写入完整命令行。
func TestSetAutostart_WritesCommandWhenEnabling(t *testing.T) {
	f := &fakeAutostart{}
	got, err := setAutostart(f, true, `"D:\App\TinyProxyAPI.exe"`, false)
	if err != nil {
		t.Fatalf("setAutostart 失败: %v", err)
	}
	if !got {
		t.Error("开启后状态应为 true")
	}
	if len(f.setCalls) != 1 || f.setCalls[0] != `"D:\App\TinyProxyAPI.exe"` {
		t.Errorf("应写入一次命令行，实际 %v", f.setCalls)
	}
}

// TestSetAutostart_DisablesByEmptyCommand 关闭时写入空串（表示删除）。
func TestSetAutostart_DisablesByEmptyCommand(t *testing.T) {
	f := &fakeAutostart{cur: `"D:\App\TinyProxyAPI.exe"`}
	got, err := setAutostart(f, false, `"D:\App\TinyProxyAPI.exe"`, true)
	if err != nil {
		t.Fatalf("setAutostart 失败: %v", err)
	}
	if got {
		t.Error("关闭后状态应为 false")
	}
	if len(f.setCalls) != 1 || f.setCalls[0] != "" {
		t.Errorf("关闭应写入空串，实际 %v", f.setCalls)
	}
}

// TestSetAutostart_RollsBackOnFailure 写失败时返回旧状态，调用方据此回滚勾选框。
func TestSetAutostart_RollsBackOnFailure(t *testing.T) {
	f := &fakeAutostart{cur: `"D:\old\TinyProxyAPI.exe"`, setErr: errors.New("boom")}
	got, err := setAutostart(f, false, `"D:\App\TinyProxyAPI.exe"`, true)
	if err == nil {
		t.Fatal("写失败应返回错误")
	}
	if !got {
		t.Error("写失败时应返回旧状态 true，供调用方回滚勾选框")
	}
}

// TestSetAutostart_RefusesEmptyCommandWhenEnabling 开启时命令行为空必须拒绝：
// 空串在 Set 里意味着「删除」，误用会把用户已有的自启项删掉。
func TestSetAutostart_RefusesEmptyCommandWhenEnabling(t *testing.T) {
	f := &fakeAutostart{cur: `"D:\old\TinyProxyAPI.exe"`}
	got, err := setAutostart(f, true, "", true)
	if err == nil {
		t.Fatal("空命令行时开启应被拒绝")
	}
	if !got {
		t.Error("被拒绝时应返回旧状态 true")
	}
	if len(f.setCalls) != 0 {
		t.Errorf("被拒绝时不得写注册表，实际 %v", f.setCalls)
	}
}

// TestInitAutostart_EnabledWhenValueExists 注册表里有值时勾选框为已勾选。
func TestInitAutostart_EnabledWhenValueExists(t *testing.T) {
	f := &fakeAutostart{cur: `"D:\App\TinyProxyAPI.exe"`}
	enabled, err := initAutostart(f, `"D:\App\TinyProxyAPI.exe"`)
	if err != nil {
		t.Fatalf("initAutostart 失败: %v", err)
	}
	if !enabled {
		t.Error("注册表里有值时初值应为已勾选")
	}
}

// TestInitAutostart_DisabledWhenValueMissing 注册表里没值时为未勾选。
func TestInitAutostart_DisabledWhenValueMissing(t *testing.T) {
	f := &fakeAutostart{}
	enabled, err := initAutostart(f, `"D:\App\TinyProxyAPI.exe"`)
	if err != nil {
		t.Fatalf("initAutostart 失败: %v", err)
	}
	if enabled {
		t.Error("注册表里没值时初值应为未勾选")
	}
}
