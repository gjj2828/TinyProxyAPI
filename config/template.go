// config/template.go
package config

import (
	"os"
	"path/filepath"
)

// EnsureConfigFile checks if the configuration file at path exists.
// If not, it populates it using a disk example (config.toml.example in the same directory)
// if present and non-empty, or fallbackTemplate otherwise.
// Returns (true, nil) if a new config file was created, or (false, nil) if it already existed.
func EnsureConfigFile(path string, fallbackTemplate []byte) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return false, nil
	}
	if !os.IsNotExist(err) {
		return false, err
	}

	content := fallbackTemplate
	examplePath := filepath.Join(filepath.Dir(path), "config.toml.example")
	if exampleData, readErr := os.ReadFile(examplePath); readErr == nil && len(exampleData) > 0 {
		content = exampleData
	}

	// 配置包含密钥，仅限当前用户读写。并发初始化时不能覆盖已有配置。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false, err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}

	return true, nil
}
