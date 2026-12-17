//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gjj2828/TinyProxyAPI/requestlog"
)

// TestToggleRequestLogEnablesAndDisables 断言开关往返（Review Focus 5）。
func TestToggleRequestLogEnablesAndDisables(t *testing.T) {
	dir := t.TempDir()
	rec := requestlog.New(filepath.Join(dir, "requests.log"), nil)

	enabled := toggleRequestLog(rec, nil, func(error) {})
	if !enabled {
		t.Error("首次切换应为开启")
	}
	if !rec.Enabled() {
		t.Error("recorder 应处于开启状态")
	}
	enabled = toggleRequestLog(rec, nil, func(error) {})
	if enabled {
		t.Error("再次切换应为关闭")
	}
	if rec.Enabled() {
		t.Error("recorder 应处于关闭状态")
	}
}

// TestToggleRequestLogOpenFailureKeepsDisabled 断言打开失败时保持关闭并告警（Review Focus 5）。
func TestToggleRequestLogOpenFailureKeepsDisabled(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	rec := requestlog.New(filepath.Join(blocker, "requests.log"), nil)

	warned := 0
	enabled := toggleRequestLog(rec, nil, func(error) { warned++ })
	if enabled {
		t.Error("打开失败后开关必须保持关闭")
	}
	if rec.Enabled() {
		t.Error("打开失败后 recorder 必须保持关闭")
	}
	if warned != 1 {
		t.Errorf("应告警一次，实际 %d 次", warned)
	}
}

// TestToggleRequestLogPathErrorWarns 断言路径不可用时的告警（Review Focus 5）。
func TestToggleRequestLogPathErrorWarns(t *testing.T) {
	rec := requestlog.New("", nil)
	warned := 0
	enabled := toggleRequestLog(rec, os.ErrNotExist, func(error) { warned++ })
	if enabled {
		t.Error("路径不可用时开关必须保持关闭")
	}
	if warned != 1 {
		t.Errorf("应告警一次，实际 %d 次", warned)
	}
}
