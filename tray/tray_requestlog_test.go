//go:build windows

package tray

import (
	"testing"

	"github.com/lxn/walk"
)

// TestNewRequestLogActionMenuItem 断言菜单项文案与可勾选属性（Review Focus 5）。
func TestNewRequestLogActionMenuItem(t *testing.T) {
	act := newRequestLogAction(Handlers{OnToggleRequestLog: func() {}})
	if act.Text() != "记录请求到文件" {
		t.Errorf("菜单文案应为「记录请求到文件」，实际 %q", act.Text())
	}
	if !act.Checkable() {
		t.Error("菜单项应为可勾选")
	}
	if act.Checked() {
		t.Error("菜单项初始应为未勾选")
	}
}

// TestSyncMenuStateSetsRequestLogCheck 断言第三个勾选框同步（Review Focus 5）。
func TestSyncMenuStateSetsRequestLogCheck(t *testing.T) {
	tr := &Tray{
		actShowLog:    walk.NewAction(),
		actStartup:    walk.NewAction(),
		actRequestLog: walk.NewAction(),
	}
	tr.SyncMenuState(true, false, true)
	if !tr.actShowLog.Checked() {
		t.Error("「显示日志」勾选状态未同步")
	}
	if tr.actStartup.Checked() {
		t.Error("「日志启动时显示」勾选状态未同步")
	}
	if !tr.actRequestLog.Checked() {
		t.Error("「记录请求到文件」勾选状态未同步")
	}
	tr.SyncMenuState(false, true, false)
	if tr.actShowLog.Checked() || !tr.actStartup.Checked() || tr.actRequestLog.Checked() {
		t.Error("再次同步后勾选状态不正确")
	}
}
