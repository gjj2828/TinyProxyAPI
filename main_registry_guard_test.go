package main

import (
	"os"
	"strings"
	"testing"
)

// TestReloadPathNeverWritesRegistry 热重载路径绝不能碰注册表。
//
// 用户在任务管理器「启动」里手工关掉开机自启后，一次无关的配置重载
// 不应该把它悄悄写回来。热重载逻辑在 main.go 的 reload goroutine 里，
// 这里做源码级断言：reload goroutine 所在的代码块里不得出现 autostart.Set
// 或 autostart.Current。
func TestReloadPathNeverWritesRegistry(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("读取 main.go 失败: %v", err)
	}
	text := string(src)
	// 截取热重载 goroutine 所在的代码块：从 "go func() {" 到
	// "for range reload {" 之后的那一段。
	idx := strings.Index(text, "for range reload {")
	if idx < 0 {
		t.Fatal("main.go 里找不到热重载循环")
	}
	block := text[idx:]
	if end := strings.Index(block, "\n\t}\n"); end > 0 {
		block = block[:end]
	}
	for _, forbidden := range []string{"autostart.Set", "autostart.Current", "setAutostart("} {
		if strings.Contains(block, forbidden) {
			t.Errorf("热重载路径不得出现 %s", forbidden)
		}
	}
}
