// config/loader.go
package config

import (
	"fmt"
	"os"

	"github.com/pelletier/go-toml/v2"
)

// [log] 段的默认值。
const (
	// DefaultMaxLines 是托盘日志窗口默认保留的最大行数，0 表示不限制。
	DefaultMaxLines = 1000
	// DefaultLogToFile 是是否默认写入日志文件。
	DefaultLogToFile = true
	// DefaultMaxFileMB 是单个日志文件的默认体积上限（MB），0 表示不按体积轮转。
	DefaultMaxFileMB = 1
	// DefaultKeepFiles 是默认保留的日志文件总份数（含当前文件）。
	DefaultKeepFiles = 3
)

type Config struct {
	Server      ServerConfig
	Default     DefaultConfig
	AllowedKeys []string `toml:"allowed_keys"`
	Platforms   map[string]Platform
	// Log 是 [log] 段的解析结果，整段缺省时为默认值。
	Log LogConfig
	// Models 是协议无关的默认映射：model -> platform。
	Models map[string]string
	// ModelsByProtocol 是按协议覆盖的映射：protocol -> model -> platform。
	// 通过 [models.<protocol>] 段落配置，优先级高于 Models。
	ModelsByProtocol map[string]map[string]string
}

type ServerConfig struct {
	Addr string
}

type DefaultConfig struct {
	Platform string
}

// LogConfig 是 [log] 段的配置。
type LogConfig struct {
	// MaxLines 是托盘日志窗口保留的最大行数，0 表示不限制。
	MaxLines int
	// LogToFile 表示是否把日志同时写入日志文件。
	LogToFile bool
	// MaxFileMB 是单个日志文件的体积上限（MB），0 表示不按体积轮转。
	MaxFileMB int
	// KeepFiles 是保留的日志文件总份数（含当前文件）。
	KeepFiles int
}

type Platform struct {
	BaseURL string `toml:"base_url"`
	APIKey  string `toml:"api_key"`
	// RPM 是该平台每分钟允许的请求数（严格滚动 60 秒窗口）。
	// 0 或缺省表示不限流；负数是配置错误。
	RPM int `toml:"rpm"`
	// ID 是该平台在 [platforms] 中的 key，由 matcher 填充。
	// 带 toml:"-" 以免 go-toml 把平台表里的 id key 当成配置解析。
	ID string `toml:"-"`
}

// rawConfig 用于解析 config.toml。
// [models] 段是混合类型：既可能是扁平的 "model" = "platform"，
// 也可能是按协议分组的 [models.<protocol>] 子表，因此用 map[string]any 接收后归一化。
type rawConfig struct {
	Server      ServerConfig
	Default     DefaultConfig
	AllowedKeys []string `toml:"allowed_keys"`
	Platforms   map[string]Platform
	Models      map[string]any
	// Log 是 [log] 段，整段缺省时为 nil。
	Log *rawLogConfig `toml:"log"`
}

// rawLogConfig 用指针字段接收 [log] 段，才能区分「配置里没写」与「显式写了 0」。
type rawLogConfig struct {
	MaxLines  *int  `toml:"max_lines"`
	LogToFile *bool `toml:"log_to_file"`
	MaxFileMB *int  `toml:"max_file_mb"`
	KeepFiles *int  `toml:"keep_files"`
}

func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var raw rawConfig
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}

	cfg := &Config{
		Server:           raw.Server,
		Default:          raw.Default,
		AllowedKeys:      raw.AllowedKeys,
		Platforms:        raw.Platforms,
		Models:           make(map[string]string),
		ModelsByProtocol: make(map[string]map[string]string),
	}

	// [log] 段整体缺省不算错误，走默认值；显式写的值覆盖默认值。
	log := LogConfig{
		MaxLines:  DefaultMaxLines,
		LogToFile: DefaultLogToFile,
		MaxFileMB: DefaultMaxFileMB,
		KeepFiles: DefaultKeepFiles,
	}
	if raw.Log != nil {
		if raw.Log.MaxLines != nil {
			log.MaxLines = *raw.Log.MaxLines
		}
		if raw.Log.LogToFile != nil {
			log.LogToFile = *raw.Log.LogToFile
		}
		if raw.Log.MaxFileMB != nil {
			log.MaxFileMB = *raw.Log.MaxFileMB
		}
		if raw.Log.KeepFiles != nil {
			log.KeepFiles = *raw.Log.KeepFiles
		}
	}
	// 负数是配置错误：静默按 0 处理会让「不限制」变成用户没写过的语义。
	if log.MaxLines < 0 {
		return nil, fmt.Errorf("config: [log].max_lines must not be negative, got %d", log.MaxLines)
	}
	if log.MaxFileMB < 0 {
		return nil, fmt.Errorf("config: [log].max_file_mb must not be negative, got %d", log.MaxFileMB)
	}
	if log.KeepFiles < 0 {
		return nil, fmt.Errorf("config: [log].keep_files must not be negative, got %d", log.KeepFiles)
	}
	// keep_files 至少保留 1 个，否则轮转会删光历史文件。
	if log.KeepFiles < 1 {
		log.KeepFiles = 1
	}
	cfg.Log = log

	// rpm 为负数是配置错误：静默按 0（不限流）处理会让限流形同虚设。
	for id, p := range cfg.Platforms {
		if p.RPM < 0 {
			return nil, fmt.Errorf("config: [platforms].%s.rpm must not be negative, got %d", id, p.RPM)
		}
	}

	for key, val := range raw.Models {
		switch v := val.(type) {
		case string:
			// 扁平写法：[models] 下的 "model" = "platform"
			cfg.Models[key] = v
		case map[string]any:
			// 协议覆盖写法：[models.<protocol>] 下的 "model" = "platform"
			inner := make(map[string]string, len(v))
			for model, platform := range v {
				s, ok := platform.(string)
				if !ok {
					return nil, fmt.Errorf("config: [models.%s].%s must be a platform id string", key, model)
				}
				inner[model] = s
			}
			cfg.ModelsByProtocol[key] = inner
		default:
			return nil, fmt.Errorf("config: invalid [models] entry %q", key)
		}
	}

	return cfg, nil
}
