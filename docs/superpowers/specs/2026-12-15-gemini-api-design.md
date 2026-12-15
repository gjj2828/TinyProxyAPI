# Gemini 原生 API 透传设计

2026-12-15 · 待确认

## 目标和范围

让使用 Gemini 原生协议的客户端通过 TinyProxyAPI 访问 Google 或兼容中转站。用户已选定原生协议和通用模型操作透传，覆盖 `v1`、`v1beta`，模型列表与 OpenAI 共用全量模型集合。下文的鉴权、分页和错误细节为本次设计建议。

## 方案取舍

- 逐个登记生成、流式生成和计数等操作，范围直观，但每次增加操作都要改代理。
- **采用通用模型操作透传**。按 URL 中的模型路由，操作名交给上游判断。可直接转发嵌入等新操作，也意味着本地白名单允许调用上游开放的任何匹配操作。
- 代理整个 Gemini API 会引入没有模型名的资源，需要决定文件、任务等归属哪个平台，超出本次范围。

本次不转换 OpenAI 或 Anthropic 协议，不接入 Vertex AI、OAuth、Live、文件上传、独立任务管理、Interactions 或单模型详情查询。

## 请求与配置

匹配 `POST /{version}/models/{model}:{action}`。版本只接受 `v1` 和 `v1beta`。模型名取单个路径段中的裸名，操作名为字母开头、后接字母或数字的标识符，不维护操作白名单。按原始路径分段，只解码一次，要求分隔冒号为字面量。空名、点路径、控制字符、空白、斜杠、反斜杠、额外冒号、解码后仍有百分号或含查询及片段分隔符的模型名均无效。未知路径、错误方法和不匹配的路径返回 404，不送上游。

```toml
allowed_keys = ["local-demo-key"]

[platforms.google]
base_url = "https://generativelanguage.googleapis.com"
api_key = "upstream-demo-key"
model_aliases = { fast = "gemini-2.5-flash" }

[models.gemini]
fast = "google"
```

例如客户端调用 `POST /v1beta/models/fast:streamGenerateContent?alt=sse`，上游收到 `POST /v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse`。平台地址可含中转站路径前缀，版本由客户端提供。

- 复用现有配置解析和热重载。每次请求固定一个配置快照，依次查 `[models.gemini]`、`[models]`、`[default].platform`。鉴权成功后再轮询和限流。同一客户端模型的各版本和操作共用 Gemini 轮询位置，平台 RPM 跨协议共享。失败不重试、不改投。
- 选定平台后，仅改写 URL 的模型段。别名目标要符合相同的单段模型名规则，非法目标在申请 RPM 前返回本地 500，不改变其他协议的别名规则。
- 请求体和响应体保持原样，包括嵌套模型字段。调用包含模型引用的操作时，客户端需确保正文中的模型名能被上游接受。代理不解析正文来路由或校验 JSON。流式响应及时传递，客户端断开时取消上游请求。上游状态码及错误正文原样返回。
- 在现有代理中分离协议识别、模型提取和出站改写，共用路由、轮询、限流、反向代理与失败日志。保留旧协议从正文取模型和改写别名的行为。内部函数拆分和测试组织由实现者决定。

## 鉴权与日志

Gemini 接受 `x-goog-api-key` 或查询参数 `key`，使用顶层 `allowed_keys` 校验。优先推荐请求头。缺失、空值或不在白名单返回 401。两处同时出现或任一处重复返回 400，查询解析失败也返回 400。旧协议保持原有鉴权方式。

出站清理客户端的 `Authorization`、`x-api-key`、`x-goog-api-key` 和 Gemini 查询凭证，再以 `x-goog-api-key` 写入选中平台的密钥。保留 `alt=sse` 等其他参数的顺序、重复值及原始编码。仅在 Gemini 请求选中平台后检查平台地址。如果地址无效、查询串解析失败或包含 `key` 参数，在申请 RPM 前返回本地 500，不在日志或错误正文中包含平台地址。配置加载、热重载及其他协议不受这项检查影响。

本地 Gemini 错误采用 `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"missing api key"}}` 形式，按状态码设置相应的错误名称。未匹配路由或平台不存在返回 404，限流器异常返回 503，连接失败返回 502。普通失败日志沿用现有字段，记录原始路径、客户端模型、协议和平台，不记录查询串或密钥。托盘手动开启的原始请求记录保持现有行为，文档明确提示其中包含客户端凭证和正文。

## 模型列表

- `GET /v1beta/models` 按 Gemini 处理。`GET /v1/models` 同时服务两个协议，带 `x-goog-api-key` 或 `key` 时走 Gemini 鉴权与响应，其余沿用现有 OpenAI 列表逻辑。Gemini 凭证无效时不回退到其他凭证。
- 采用用户选定的全量列表。Gemini 与 OpenAI 均使用 `Matcher.GetModels()`，合并 `[models]` 和所有 `[models.<协议>]` 的客户端模型名，同名只列一次。只有 `[models]` 时也返回全部配置的模型。无需配置 `[models.gemini]`，不枚举默认平台的上游模型，不额外列出别名目标。
- Gemini 按客户端模型名排序后分页，不按名称、路径规则或协议过滤。列表仅表示模型已配置。例如，仅在 `[models.anthropic]` 中声明的模型也会列出，但 Gemini 请求不会使用该映射。实际调用仍须满足 Gemini 路径规则、路由规则和上游能力要求。
- 返回 `{"models":[{"name":"models/fast","displayName":"fast"}]}`，空列表为 `{"models":[]}`。不请求上游，不占 RPM 或推进轮询，不虚构能力和上下文长度。依赖 `supportedGenerationMethods` 筛选的客户端可能需要手动指定模型。
- 按 [Google 列表接口](https://aistudio.google.com/api-reference/models/list-models) 支持 `pageSize`（默认 50，上限 1000）和 `pageToken`，还有下一页时返回 `nextPageToken`。令牌表示下一页起始位置，无效或越界返回 400。每页使用当时的配置快照，不跨热重载冻结列表。

## 验收与交付

1. 用 Go 测试上游验证两个版本、任意合法操作、生成、计数、嵌入和 SSE 首块及时到达。验证别名、平台路径前缀、正文逐字节透传、查询凭证剥离、上游错误和客户端取消。
2. 覆盖路径边界、两种鉴权、重复凭证、带 `key` 的平台地址仅在 Gemini 请求时拒绝且不消耗配额、路由优先级、跨操作轮询、RPM、热重载、列表分页和两种列表格式共存。验证失败不泄露凭证，旧协议测试全部通过。
3. 分别测试只有 `[models]`、混合多个协议子表和空配置的情况。固定配置下，合并 Gemini 全部分页并去掉每项 `name` 的首个 `models/` 前缀，结果应与 OpenAI 的 `data[].id` 集合一致，且无重复。覆盖跨表重名、仅其他协议声明的模型、含斜杠的名称和平台别名。
4. 同步中英文 README、配置示例和内置模板。运行 `go test ./...` 并在独立 worktree 使用 `build.cmd` 构建。若启动验收实例，遵循项目约定使用空闲的 3179 或更高端口，隔离状态与日志，保留日常实例和主配置。

协议参考：[Gemini 鉴权](https://ai.google.dev/api)、[生成和流式生成](https://ai.google.dev/api/generate-content)、[模型资源](https://ai.google.dev/api/models)。
