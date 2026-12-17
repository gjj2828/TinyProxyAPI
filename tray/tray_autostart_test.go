//go:build windows

package tray

import (
	"testing"

	"github.com/lxn/walk"
)

// TestSyncAutostartStateSetsCheck 断言勾选状态同步。
func TestSyncAutostartStateSetsCheck(t *testing.T) {
	tr := &Tray{actAutostart: walk.NewAction()}
	tr.SyncAutostartState(true)
	if !tr.actAutostart.Checked() {
		t.Error("「开机自启动」勾选状态未同步")
	}
	tr.SyncAutostartState(false)
	if tr.actAutostart.Checked() {
		t.Error("「开机自启动」勾选状态未同步")
	}
}

// TestBuildAutostartAction 断言菜单项文案与可勾选属性。
func TestBuildAutostartAction(t *testing.T) {
	act := buildAutostartAction(&Tray{}, Handlers{})
	if act.Text() != "开机自启动" {
		t.Errorf("菜单文案应为「开机自启动」，实际 %q", act.Text())
	}
	if !act.Checkable() {
		t.Error("菜单项应为可勾选")
	}
	if act.Checked() {
		t.Error("菜单项初始应为未勾选")
	}
}

// TestApplyAutostartDisabled 隔离实例时菜单项置灰不可点。
func TestApplyAutostartDisabled(t *testing.T) {
	act := buildAutostartAction(&Tray{}, Handlers{})
	applyAutostartDisabled(act, true)
	if act.Enabled() {
		t.Error("置灰后菜单项应不可点")
	}
}

// TestApplyAutostartDisabled_KeepsEnabledWhenParticipating 参与开机自启的
// 实例不受影响。
func TestApplyAutostartDisabled_KeepsEnabledWhenParticipating(t *testing.T) {
	act := buildAutostartAction(&Tray{}, Handlers{})
	applyAutostartDisabled(act, false)
	if !act.Enabled() {
		t.Error("未置灰时菜单项应可点")
	}
}
