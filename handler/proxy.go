// handler/proxy.go
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/matcher"
	"github.com/gjj2828/TinyProxyAPI/modelalias"
	"github.com/gjj2828/TinyProxyAPI/routing"
)

// 上游协议种类。取值同时是 config.toml 中 [models.<协议>] 的段名，
// 由客户端调用的端点（见 endpointProtocol）决定，不由模型名决定。
const (
	protocolResponses = "responses"
	protocolOpenAI    = "openai"
	protocolAnthropic = "anthropic"
	protocolGemini    = "gemini"
)

// Gemini 响应须保持压缩内容原样；独立 transport 避免改变其他协议。
var geminiTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true
	return t
}()

// 客户端未携带 anthropic-version 时补的默认版本。
const defaultAnthropicVersion = "2023-06-01"

// endpointProtocol 把客户端请求路径映射到协议种类。
// 客户端调哪个端点，就以哪种协议透传到上游同名端点。
// key 与服务端精确路径相等，不做前缀或正则匹配。
// /v1/alpha/search 是 Codex 的 standalone 联网搜索端点，请求体带 model 字段，
// 与 /v1/responses 同属 responses 族，复用同一套模型映射与轮询。
var endpointProtocol = map[string]string{
	"/v1/responses":              protocolResponses,
	"/v1/responses/input_tokens": protocolResponses, // Responses 系列的 token 计数
	"/v1/alpha/search":           protocolResponses, // Codex standalone 联网搜索
	"/v1/chat/completions":       protocolOpenAI,
	"/v1/messages":               protocolAnthropic,
	"/v1/messages/count_tokens":  protocolAnthropic, // Messages 系列的 token 计数
}

// rateLimiter 是 handler 对平台级限流器需要的最小能力集合：申请槽位 + 观察配额。
// *limiter.Registry 天然满足它；测试可以替换为假实现（假实现同样提供 Stats）。
type rateLimiter interface {
	Acquire(ctx context.Context, platformID string, rpm int) (limiter.Result, error)
	Stats(platformID string) (int, int)
}

// ProxyHandler 是 HTTP server 持有的单例 handler。
// matcher 通过 atomic.Pointer 持有，支持运行时原子替换（热重载）。
// limiters 是平台级限流器注册表，为 nil 时完全不限流。
// rotator 是跨热重载存活的轮询注册表：轮询位置保存在它里面，
// 只由构造函数创建（外部传入或内部新建），Update 绝不替换它。
type ProxyHandler struct {
	matcher  atomic.Pointer[matcher.Matcher]
	limiters rateLimiter
	rotator  *routing.Registry
}

// NewProxyHandler 创建 handler。registry 为 nil 时不做任何限流；
// rotator 为 nil 时内部创建一个新的轮询注册表。
//
// registry 必须显式判 nil：把 typed-nil 的 *limiter.Registry 直接装入
// 接口会得到一个装着 nil 指针的非 nil 接口，h.limiters == nil 恒为 false，
// 且对其中方法调用会 panic。只有非 nil 指针才赋给接口。
func NewProxyHandler(m *matcher.Matcher, registry *limiter.Registry, rotator *routing.Registry) *ProxyHandler {
	h := &ProxyHandler{}
	if registry != nil {
		h.limiters = registry
	}
	if rotator == nil {
		rotator = routing.NewRegistry()
	}
	h.rotator = rotator
	h.matcher.Store(m)
	return h
}

// Update 原子替换当前 matcher，用于配置热重载。
// 只替换 matcher：rotator 与 limiters 跨热重载存活，
// 轮询位置与限流窗口历史不因重载清零。
func (h *ProxyHandler) Update(m *matcher.Matcher) {
	h.matcher.Store(m)
}

// currentMatcher 返回当前 matcher。每个请求都重新 Load，
// 这样 Update 后所有后续请求立即生效。
func (h *ProxyHandler) currentMatcher() *matcher.Matcher {
	return h.matcher.Load()
}

func (h *ProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 每个请求先固定响应元数据的初始值：协议/模型/平台未知时为 -，
	// 后续路径按需覆盖；请求结束时统一输出一行失败日志（2xx 静默）。
	outcome := &requestOutcome{protocol: "-", endpoint: "-", model: "-", platformID: "-"}
	sw := &statusWriter{ResponseWriter: w, outcome: outcome}
	defer logRequestFailure(outcome)

	// 客户端请求的原始路径：与协议无关（未知路径也照实记），
	// 用于在失败日志里区分同一协议族下的不同端点
	// （/v1/responses 与 /v1/alpha/search 都属 responses）。
	if r.URL.Path != "" {
		outcome.endpoint = r.URL.Path
	}

	if r.Method == http.MethodGet && (r.URL.Path == "/v1beta/models" || (r.URL.Path == "/v1/models" && hasGeminiCredential(r))) {
		outcome.protocol = protocolGemini
		handleGeminiModels(sw, r, h.currentMatcher())
		return
	}

	// Handle GET /v1/models
	if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
		h.handleListModels(sw, r)
		return
	}

	// 按端点确定协议，仅处理已支持协议的 POST 请求
	protocol, supported := endpointProtocol[r.URL.Path]
	ep, gemini := parseGeminiEndpoint(r.URL)
	if gemini {
		protocol, supported = protocolGemini, true
	}
	if r.Method != http.MethodPost || !supported {
		http.NotFound(sw, r)
		return
	}
	// 已支持端点：记下协议，供请求结束时的失败日志使用。
	outcome.protocol = protocol

	var bodyBytes []byte
	var err error
	var reqBody struct {
		Model string `json:"model"`
	}
	if gemini {
		reqBody.Model = ep.model
	} else {
		// 读取 body 一次，后面需要复用
		bodyBytes, err = io.ReadAll(r.Body)
		if err != nil {
			sw.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(sw).Encode(map[string]interface{}{
				"error": map[string]string{
					"message": "failed to read request body",
					"type":    "invalid_request_error",
				},
			})
			return
		}

		// 解析 body 获取 model
		if err := json.Unmarshal(bodyBytes, &reqBody); err != nil {
			sw.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(sw).Encode(map[string]interface{}{
				"error": map[string]string{
					"message": "invalid request body",
					"type":    "invalid_request_error",
				},
			})
			return
		}
		// 记下模型名（解析成功；空 model 保持 - 占位）。
		if reqBody.Model != "" {
			outcome.model = reqBody.Model
		}

		// 恢复 body 给后续 ReverseProxy 使用
		r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}
	if gemini {
		outcome.model = ep.model
	}

	// 解析候选列表 —— 每次请求取最新 matcher，按 (协议, 模型) 得到候选列表、
	// 来源与配置修订号。这一步只解析，不校验候选平台是否存在。
	m := h.currentMatcher()
	route, err := m.Match(protocol, reqBody.Model)
	if err != nil {
		if gemini {
			writeGeminiError(sw, 404, "model not configured")
			return
		}
		// 模型既无映射也无默认平台：本地 404（Match 现在只返回这一种错误，
		// 不需要再按错误类型分支）。
		// 此 404 发生在鉴权之前：目标都解析不出的请求无需先过白名单。
		sw.WriteHeader(http.StatusNotFound)
		json.NewEncoder(sw).Encode(map[string]interface{}{
			"error": map[string]string{
				"message": "model not configured: " + reqBody.Model + " (add it to [models] or set [default].platform)",
				"type":    "invalid_request_error",
			},
		})
		return
	}

	// API Key 验证（兼容 OpenAI 的 Authorization: Bearer 与 Anthropic 的 x-api-key）。
	// 鉴权必须先于轮询选择：未通过白名单的请求不得推进轮询位置，
	// 也不得申请限流槽位——否则一批 401 就能把轮询状态推走。
	var cleanQuery string
	if gemini {
		var authorized bool
		cleanQuery, authorized = authorizeGemini(sw, r, m.GetAllowedKeys())
		if !authorized {
			return
		}
	} else {
		authKey := clientAPIKey(r)
		if authKey == "" {
			writeAuthError(sw, "missing api key")
			return
		}
		if !isAllowedKey(m.GetAllowedKeys(), authKey) {
			writeAuthError(sw, "invalid api key")
			return
		}

	}

	// 轮询选择本次请求的平台：注册表按候选列表顺序严格轮询并记住位置。
	// 键是 (协议, 来源, 模型) 三元组，revision 取自 matcher 的配置快照：
	// 旧 revision 的迟到在途请求只会取回自己旧列表的第一个元素，
	// 绝不改写当前状态（见 routing.Registry.Next 文档），
	// 否则新 revision 已推进的位置会被打回旧列表，造成重复或跳号。
	platformID, ok := h.rotator.Next(routing.Key{
		Protocol: protocol,
		Source:   route.Source,
		Model:    reqBody.Model,
	}, route.Revision, route.PlatformIDs)
	if !ok {
		if gemini {
			writeGeminiError(sw, 404, "model not configured")
			return
		}
		// 空候选列表不可达（配置解析保证列表非空，无映射时必有默认平台兜底），
		// 404 纯属防御。
		sw.WriteHeader(http.StatusNotFound)
		json.NewEncoder(sw).Encode(map[string]interface{}{
			"error": map[string]string{
				"message": "model not configured: " + reqBody.Model + " (add it to [models] or set [default].platform)",
				"type":    "invalid_request_error",
			},
		})
		return
	}
	// 轮询选中平台：记下 platform ID，供失败日志使用。
	outcome.platformID = platformID

	// 查平台配置：候选通过鉴权后才查配置；未知 platform 本地 404，
	// 不访问上游、不申请 RPM 槽位，错误体包含实际的 platform ID。
	platform, ok := m.Platform(platformID)
	if !ok {
		if gemini {
			writeGeminiError(sw, 404, "platform not found")
			return
		}
		sw.WriteHeader(http.StatusNotFound)
		json.NewEncoder(sw).Encode(map[string]interface{}{
			"error": map[string]string{
				"message": "platform not found in [platforms]: " + platformID,
				"type":    "invalid_request_error",
			},
		})
		return
	}

	// 上游模型名改写：平台可以声明「客户端可见模型名 → 上游真实模型名」的别名表。
	// 同一个客户端模型名打到不同上游时，各上游的真实模型名可能不同，
	// 由平台的别名表在转发前改写。未命中或新旧同名则原样转发——
	// 未配置别名的平台行为与改写功能上线前完全一致。
	if upstreamModel, ok := platform.ModelAliases[reqBody.Model]; !gemini && ok && upstreamModel != reqBody.Model {
		newBody := modelalias.SetModel(bodyBytes, upstreamModel)
		r.Body = io.NopCloser(bytes.NewReader(newBody))
		// 长度同步有两处是必须的：
		//   - ContentLength 字段：出站 Content-Length 由它生成；
		//   - TransferEncoding 必须清空——Go transport 里 TransferEncoding 的优先级
		//     高于 ContentLength，chunked 请求不清它，上游收到的是长度不明的流。
		// Content-Length 头在出站时会被 net/http 排除（reqWriteExcludeHeader），
		// 设置它只为请求自洽、便于观测，不影响上游收到什么。
		r.ContentLength = int64(len(newBody))
		r.Header.Set("Content-Length", strconv.Itoa(len(newBody)))
		r.TransferEncoding = nil
	}

	var target *url.URL
	var targetPath string
	if gemini {
		var valid bool
		target, targetPath, valid = geminiTarget(platform, ep)
		if !valid {
			writeGeminiError(sw, 500, "invalid platform configuration")
			return
		}
	}

	// 平台级 RPM 限流：额度耗尽时在代理内部排队，直到窗口腾出空位。
	// 槽位在鉴权与轮询选择之后才申请，因此本地 401/404/400 不消耗配额。
	// 零重试语义：上游状态原样转发（含 5xx），连接失败仍为 502，
	// 不调用下一个候选——失败转移不在本代理的职责内。
	// platform.RPM == 0 表示未配置限流，完全不申请槽位。
	if h.limiters != nil && platform.RPM > 0 {
		result, err := h.limiters.Acquire(r.Context(), platform.ID, platform.RPM)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				// 客户端在排队期间断开：不写任何 HTTP 响应（Go server 的
				// 隐式空响应由 server 兜底），只记录一条取消事件。
				// 此时 outcome 仍是 200 占位，defer 的 logRequestFailure 静默。
				log.Printf("platform %s rate limiter canceled: client disconnected while waiting for slot", platform.ID)
				return
			}
			// 客户端断开以外的错误不应被静默吞掉，否则请求会「消失」，
			// 客户端拿到空的 200 而排障毫无线索：回 503 + OpenAI 风格错误体，
			// 失败日志（defer）带 status=503 与底层错误。
			if gemini {
				writeGeminiError(sw, 503, "platform rate limiter error")
				return
			}
			outcome.err = err
			log.Printf("platform %s rate limiter error: %v", platform.ID, err)
			sw.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(sw).Encode(map[string]interface{}{
				"error": map[string]string{
					"message": "platform rate limiter error: " + err.Error(),
					"type":    "api_error",
				},
			})
			return
		}
		if result.Waited {
			log.Printf("platform %s rate-limited: waited %s (window count %d, queue %d)",
				platform.ID, result.WaitedFor, result.WindowCount, result.QueueLen)
		}
	}

	// 构建目标 URL —— NewSingleHostReverseProxy 会把 r.URL.Path 追加到 target.Path 后面，
	// 所以这里只设置 Scheme/Host，不要手动设置 Path，否则会变成 /v1/responses/v1/responses。
	if !gemini {
		target, _ = url.Parse(platform.BaseURL)
	}

	// 创建 ReverseProxy
	proxy := httputil.NewSingleHostReverseProxy(target)

	// 自定义 Director：替换 Host，并按上游协议设置鉴权头。
	// 客户端的凭证不会被转发：先清除，再写入平台自己的 key。
	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)
		req.Host = target.Host
		req.Header.Del("Authorization")
		req.Header.Del("x-api-key")
		if protocol == protocolAnthropic {
			req.Header.Set("x-api-key", platform.APIKey)
			if req.Header.Get("anthropic-version") == "" {
				req.Header.Set("anthropic-version", defaultAnthropicVersion)
			}
		} else {
			req.Header.Set("Authorization", "Bearer "+platform.APIKey)
		}
	}

	if gemini {
		// Rewrite 在标准逐跳头清理后执行，客户端不能通过 Connection 删除上游凭证。
		proxy.Director = nil
		proxy.Transport = geminiTransport
		proxy.Rewrite = func(pr *httputil.ProxyRequest) {
			req := pr.Out
			req.URL.Path = targetPath
			req.URL.RawPath = ""
			req.URL.RawQuery = cleanQuery
			originalDirector(req)
			req.Host = target.Host
			req.Header.Del("Authorization")
			req.Header.Del("x-api-key")
			req.Header.Del("x-goog-api-key")
			req.Header.Set("x-goog-api-key", platform.APIKey)
		}
	}

	// 自定义 ErrorHandler：只记录 outcome.err 并写 502，不重复输出日志
	// （失败日志统一由请求结束时的 logRequestFailure 输出；连接失败此时
	// 尚未写任何响应头，502 是最终状态码）。
	proxy.ErrorHandler = func(rw http.ResponseWriter, _ *http.Request, err error) {
		if gemini {
			writeGeminiError(rw, 502, "upstream connection failed")
			return
		}
		outcome.err = err
		rw.WriteHeader(http.StatusBadGateway)
	}
	// 流式响应中途断开等无法再改写状态码的错误（响应头已发 200 后，
	// 状态码定格，失败日志走不了 logRequestFailure）由 ReverseProxy.ErrorLog
	// 捕获：前缀带 protocol/endpoint/model/platform，logger 复用标准库 log 的现有
	// 输出出口（log.Writer/log.Flags，main.go 已把 log 接到日志文件）。
	proxy.ErrorLog = log.New(log.Writer(),
		"proxy upstream error: protocol="+outcome.protocol+" endpoint="+outcome.endpoint+
			" model="+outcome.model+" platform="+outcome.platformID+" ",
		log.Flags())

	proxy.ServeHTTP(sw, r)
}

// handleListModels 处理 GET /v1/models 请求，返回 OpenAI 兼容的模型列表
func (h *ProxyHandler) handleListModels(w http.ResponseWriter, r *http.Request) {
	m := h.currentMatcher()

	// API Key 验证（兼容 OpenAI 的 Authorization: Bearer 与 Anthropic 的 x-api-key）
	authKey := clientAPIKey(r)
	if authKey == "" {
		writeAuthError(w, "missing api key")
		return
	}
	if !isAllowedKey(m.GetAllowedKeys(), authKey) {
		writeAuthError(w, "invalid api key")
		return
	}

	// 构建模型列表
	models := m.GetModels()
	data := make([]struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}, 0, len(models))

	for modelID, platformIDs := range models {
		data = append(data, struct {
			ID      string `json:"id"`
			Object  string `json:"object"`
			Created int64  `json:"created"`
			OwnedBy string `json:"owned_by"`
		}{
			ID:      modelID,
			Object:  "model",
			Created: 1788944949,
			OwnedBy: strings.Join(platformIDs, ","),
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"object": "list",
		"data":   data,
	})
}

// clientAPIKey 提取客户端提交的 API Key。
// 兼容 OpenAI/Responses 风格的 Authorization: Bearer <key>
// 与 Anthropic 风格的 x-api-key: <key>。
func clientAPIKey(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimPrefix(auth, "Bearer ")
	}
	return r.Header.Get("x-api-key")
}

// isAllowedKey 判断 key 是否在白名单中。
func isAllowedKey(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// writeAuthError 输出 OpenAI 风格的 401 错误响应。
func writeAuthError(w http.ResponseWriter, message string) {
	w.WriteHeader(http.StatusUnauthorized)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error": map[string]string{
			"message": message,
			"type":    "invalid_request_error",
		},
	})
}
