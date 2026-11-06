package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0644); err != nil { t.Fatal(err) }
	return p
}

func TestLogSectionDefaults(t *testing.T) {
	p := writeConfig(t, "allowed_keys = [\"k\"]\n")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatal(err) }
	if cfg.Log.MaxLines != 1000 { t.Errorf("MaxLines 默认应为 1000，实际 %d", cfg.Log.MaxLines) }
	if !cfg.Log.LogToFile { t.Error("LogToFile 默认应为 true") }
	if cfg.Log.MaxFileMB != 1 { t.Errorf("MaxFileMB 默认应为 1，实际 %d", cfg.Log.MaxFileMB) }
	if cfg.Log.KeepFiles != 3 { t.Errorf("KeepFiles 默认应为 3，实际 %d", cfg.Log.KeepFiles) }
}

func TestLogSectionParsed(t *testing.T) {
	p := writeConfig(t, "allowed_keys = [\"k\"]\n\n[log]\nmax_lines = 500\nlog_to_file = false\nmax_file_mb = 8\nkeep_files = 5\n")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatal(err) }
	if cfg.Log.MaxLines != 500 || cfg.Log.LogToFile || cfg.Log.MaxFileMB != 8 || cfg.Log.KeepFiles != 5 {
		t.Errorf("[log] 解析错误: %+v", cfg.Log)
	}
}

func TestLogMaxLinesZeroMeansUnlimited(t *testing.T) {
	p := writeConfig(t, "allowed_keys = [\"k\"]\n\n[log]\nmax_lines = 0\n")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatal(err) }
	if cfg.Log.MaxLines != 0 { t.Errorf("显式 max_lines=0 应保留 0，实际 %d", cfg.Log.MaxLines) }
}

func TestLogMaxFileMBZeroMeansNoRotation(t *testing.T) {
	p := writeConfig(t, "allowed_keys = [\"k\"]\n\n[log]\nmax_file_mb = 0\n")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatal(err) }
	if cfg.Log.MaxFileMB != 0 { t.Errorf("显式 max_file_mb=0 应保留 0（不按体积轮转），实际 %d", cfg.Log.MaxFileMB) }
}

func TestLogKeepFilesZeroNormalizedToOne(t *testing.T) {
	p := writeConfig(t, "allowed_keys = [\"k\"]\n\n[log]\nkeep_files = 0\n")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatal(err) }
	if cfg.Log.KeepFiles != 1 { t.Errorf("显式 keep_files=0 应归一到 1，实际 %d", cfg.Log.KeepFiles) }
}

func TestExampleConfigParses(t *testing.T) {
	p := filepath.Join("..", "config.toml.example")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatalf("解析 %s 失败: %v", p, err) }
	if cfg.Log.MaxLines != 1000 { t.Errorf("示例配置 MaxLines 应为 1000，实际 %d", cfg.Log.MaxLines) }
	if !cfg.Log.LogToFile { t.Error("示例配置 LogToFile 应为 true") }
	if cfg.Log.MaxFileMB != 1 { t.Errorf("示例配置 MaxFileMB 应为 1，实际 %d", cfg.Log.MaxFileMB) }
	if cfg.Log.KeepFiles != 3 { t.Errorf("示例配置 KeepFiles 应为 3，实际 %d", cfg.Log.KeepFiles) }
}

func TestLogNegativeValuesRejected(t *testing.T) {
	for _, body := range []string{
		"[log]\nmax_lines = -1\n",
		"[log]\nmax_file_mb = -1\n",
		"[log]\nkeep_files = -1\n",
	} {
		p := writeConfig(t, "allowed_keys = [\"k\"]\n\n"+body)
		_, err := LoadConfig(p)
		if err == nil { t.Fatalf("%q 应报配置错误", body) }
		if !strings.Contains(err.Error(), "[log]") {
			t.Errorf("错误信息应指明 [log] 段，实际: %v", err)
		}
	}
}
