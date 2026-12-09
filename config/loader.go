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
	// Models 是协议无关的默认映射：model -> 平台候选列表（轮询顺序即列表顺序）。
	// 单值字符串写法在解析时归一化为单元素列表，向后兼容。
	Models map[string][]string
	// ModelsByProtocol 是按协议覆盖的映射：protocol -> model -> 平台候选列表。
	// 通过 [models.<protocol>] 段落配置，优先级高于 Models。
	ModelsByProtocol map[string]map[string][]string
	// Revision 是配置修订号：不从 TOML 读取，由 main 赋值
	// （初始加载为 1，每次热重载成功递增），随 matcher 的配置快照流转，
	// 轮询注册表用它识别旧 revision 的迟到在途请求。
	Revision uint64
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
	// ModelAliases 是该平台的上游模型名别名表：
	// 键 = 客户端可见的模型名，值 = 上游真实模型名。
	// 缺省为空表示不改写——请求体的 model 原样转发给上游。
	ModelAliases map[string]string `toml:"model_aliases"`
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
		Models:           make(map[string][]string),
		ModelsByProtocol: make(map[string]map[string][]string),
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

	// 别名键与别名值都不得为空：空别名意味着「静默不改写」或「把模型名改成空」，
	// 两者都是配置写错而非可接受的语义，必须显式报错。
	for id, p := range cfg.Platforms {
		for alias, upstream := range p.ModelAliases {
			if alias == "" {
				return nil, fmt.Errorf("config: [platforms].%s.model_aliases must not contain an empty alias key", id)
			}
			if upstream == "" {
				return nil, fmt.Errorf("config: [platforms].%s.model_aliases.%s must not be empty", id, alias)
			}
		}
	}

	for key, val := range raw.Models {
		if sub, ok := val.(map[string]any); ok {
			// 协议覆盖写法：[models.<protocol>] 下的 "model" = platform id 或候选列表
			scope := "models." + key
			inner := make(map[string][]string, len(sub))
			for model, platform := range sub {
				ids, err := parsePlatformIDs(scope, model, platform)
				if err != nil {
					return nil, err
				}
				inner[model] = ids
			}
			cfg.ModelsByProtocol[key] = inner
			continue
		}
		// 通用映射：[models] 下的 "model" = platform id 或候选列表
		ids, err := parsePlatformIDs("models", key, val)
		if err != nil {
			return nil, err
		}
		cfg.Models[key] = ids
	}

	return cfg, nil
}

// parsePlatformIDs 把 [models] 映射里的平台值归一化成候选列表。
// 接受 string（单值兼容写法）、[]any（TOML 数组解析结果）与 []string（程序化输入）；
// 字符串保持现有兼容行为，数组必须非空且元素为非空字符串。
// 错误文本固定包含 scope、model 与具体原因；通用映射 scope 为 models，
// 协议映射 scope 为 models.<protocol>。
func parsePlatformIDs(scope, model string, value any) ([]string, error) {
	var raw []string
	switch v := value.(type) {
	case string:
		// 单值兼容写法：等价于单元素候选列表
		raw = []string{v}
	case []string:
		raw = v
	case []any:
		raw = make([]string, len(v))
		for i, el := range v {
			s, ok := el.(string)
			if !ok {
				return nil, fmt.Errorf("config: [%s].%s expects a platform id string, got %T", scope, model, el)
			}
			raw[i] = s
		}
	default:
		return nil, fmt.Errorf("config: invalid [%s] entry %q: unsupported value type %T", scope, model, value)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("config: [%s].%s must be a non-empty array of platform ids", scope, model)
	}
	for _, id := range raw {
		if id == "" {
			return nil, fmt.Errorf("config: [%s].%s platform id must not be empty", scope, model)
		}
	}
	return raw, nil
}
