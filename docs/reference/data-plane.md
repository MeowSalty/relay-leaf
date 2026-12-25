# 数据面原生接口

RelayLeaf 直接承接 OpenAI、Anthropic 与 Gemini 三大原生协议族的无状态 AI 操作，并提供 4 条本地合成的标准模型发现端点。所有不在 `/api/admin/v1/`、`/admin/` 且不匹配 `/v<数字>.../` 的路径直接返回纯 `404`。

## 1. Gateway Key 认证载体与严格规则

客户端调用数据面接口时使用在管理台发放的 **Gateway Key**。网关采用**严格单载体认证**：同一请求中允许的认证载体总值个数必须**恰好等于 `1`**；缺失、重复同名头/参数或混用多种载体均直接返回 `401 authentication_required`，不做静默回退。

| 协议族 | 适用接口 | 支持的 Gateway Key 载体（单选其一） |
| --- | --- | --- |
| **OpenAI** | 原生 `POST /v1/*` | `Authorization: Bearer <key>` |
| **Anthropic** | 原生 `POST /v1/messages*` | `Authorization: Bearer <key>` 或 `X-Api-Key: <key>` |
| **Gemini** | 原生 `POST /v1/models/*`、`POST /v1beta/models/*`、`GET /v1beta/models*` | `Authorization: Bearer <key>`、`X-Goog-Api-Key: <key>` 或查询参数 `?key=<key>` |
| **共享 `v1` 模型发现** | `GET /v1/models`、`GET /v1/models/{model}` | 上述任一单一载体（并按协议头自动判别所属协议族，见下文） |

- `Authorization` 方案名不区分大小写，必须为 `Bearer <key>`；
- 密钥值不可为空，且不可包含空格、制表符或逗号；
- 转发给上游前，网关会自动剥离入站 `Authorization`、`Proxy-Authorization`、`X-Api-Key`、`X-Goog-Api-Key`、`Cookie` 与查询参数 `key`，再注入选中上游凭据自己的出站认证头。

## 2. 原生 `POST` 操作清单（三族 15 类操作 / 20 条固定入口）

凡匹配 `/v<数字>.../` 但不在下表或模型发现接口中的路径/方法，均返回 `404 operation_not_supported` 并记入观测日志。

### OpenAI（`v1`）

| 入口路径（`POST`） | 端点键 | 模型来源 | 流式请求判定 | 响应形态与备注 |
| --- | --- | --- | --- | --- |
| `/v1/responses` | `v1/responses` | 顶层 JSON `model` | 顶层 `"stream": true` | JSON 或 SSE；支持 `track_responses` 严格引用追踪 |
| `/v1/responses/compact` | `v1/responses_compact` | 顶层 JSON `model` | 否 | 非流式 JSON |
| `/v1/responses/input_tokens` | `v1/responses_input_tokens` | 顶层 JSON `model` | 否 | 非流式 JSON |
| `/v1/chat/completions` | `v1/chat_completions` | 顶层 JSON `model` | 顶层 `"stream": true` | JSON 或 SSE |
| `/v1/embeddings` | `v1/embeddings` | 顶层 JSON `model` | 否 | 非流式 JSON |
| `/v1/images/generations` | `v1/images_generations` | 顶层 JSON `model` | 顶层 `"stream": true` | JSON、SSE 或 `image/*` 二进制透传 |
| `/v1/audio/speech` | `v1/audio_speech` | 顶层 JSON `model` | 顶层 `"stream_format": "sse"` | 默认二进制音频流透传（`audio/*` / `application/octet-stream`）；也支持 SSE |
| `/v1/moderations` | `v1/moderations` | 顶层 JSON `model` | 否 | 非流式 JSON |

### Anthropic（`v1`）

| 入口路径（`POST`） | 端点键 | 模型来源 | 流式请求判定 | 响应形态与备注 |
| --- | --- | --- | --- | --- |
| `/v1/messages` | `v1/messages` | 顶层 JSON `model` | 顶层 `"stream": true` | JSON 或 SSE |
| `/v1/messages/count_tokens` | `v1/count_tokens` | 顶层 JSON `model` | 否 | 非流式 JSON |

### Gemini（`v1` 与 `v1beta` 严格独立匹配，互不回退）

| 入口路径（`POST`） | 端点键 | 模型来源与双位置校验 | 流式请求判定 | 备注 |
| --- | --- | --- | --- | --- |
| `/v1/models/{model}:generateContent`<br>`/v1beta/models/{model}:generateContent` | `v1/generate`<br>`v1beta/generate` | 路径 `{model}` | 否 | 无需正文检查/重试/策略读正文时直接流式上传原请求体 |
| `/v1/models/{model}:streamGenerateContent`<br>`/v1beta/models/{model}:streamGenerateContent` | `v1/stream_generate_content`<br>`v1beta/stream_generate_content` | 路径 `{model}` | **是**（强制要求 `?alt=sse`） | 缺少或重复 `alt` 参数返回 `400 invalid_query` |
| `/v1/models/{model}:countTokens`<br>`/v1beta/models/{model}:countTokens` | `v1/count_tokens`<br>`v1beta/count_tokens` | 路径 `{model}` + 可选 `generateContentRequest.model` | 否 | 正文出现模型时须与路径一致（忽略 `models/` 前缀） |
| `/v1/models/{model}:embedContent`<br>`/v1beta/models/{model}:embedContent` | `v1/embed_content`<br>`v1beta/embed_content` | 路径 `{model}` + 可选顶层 `model` | 否 | 正文出现模型时须与路径一致 |
| `/v1/models/{model}:batchEmbedContents`<br>`/v1beta/models/{model}:batchEmbedContents` | `v1/batch_embed_contents`<br>`v1beta/batch_embed_contents` | 路径 `{model}` + 每项 `requests[].model` | 否 | 每一子项须与路径一致 |

## 3. 本地合成模型发现 `GET` 端点（4 条）

为了兼容主流客户端和 SDK 的自动拉取模型列表功能，RelayLeaf 在本地直接基于当前调用方（Gateway Key → Request Profile）的活动配置合成标准模型响应，**不向上游发网络请求、不执行 Starlark 策略、不占用并发槽位、不写入观测数据库**。

| 入口路径（`GET`） | 版本 | 支持协议族 | 返回行为 |
| --- | --- | --- | --- |
| `/v1/models` | `v1` | `openai` / `anthropic` / `gemini` | 按协议族返回按字典序排序的模型列表 |
| `/v1/models/{model}` | `v1` | `openai` / `anthropic` / `gemini` | 精确匹配单个可见模型，不可见返回 `404 model_not_found` |
| `/v1beta/models` | `v1beta` | `gemini` | 返回 Gemini `v1beta` 可见模型列表 |
| `/v1beta/models/{model}` | `v1beta` | `gemini` | 返回 Gemini `v1beta` 单个可见模型 |

### `/v1/models` 协议自动判别顺序
1. 携带 `X-Goog-Api-Key` 或 `?key=` → 判为 `gemini`；
2. 携带 `X-Api-Key` 或 `Anthropic-Version` 头（哪怕认证用的是 `Authorization: Bearer`）→ 判为 `anthropic`；
3. 同时出现 `gemini` 与 `anthropic` 协议提示（例如同时传 `X-Goog-Api-Key` 和 `Anthropic-Version`）→ 返回 `400 invalid_request`；
4. 其余默认判为 `openai`。

### 暴露模式（`routing.model_list_mode`）
- **`public_and_passthrough_models`（默认）**：返回已命中当前配置目标的公开模型；当 Request Profile 的 `native_passthrough_mode` 为 `credential_models` 或 `any`（即非 `disabled`）时，合并当前接口族与版本下合法目标凭据已采纳名单中的原始模型 ID（去重并排除与任何已登记公开模型重名的条目，防止影子覆盖）。在 `credential_models` 模式下，列表展示的直通集合与实际可调用直通集合严格一致；在 `any` 模式下，列表仅表达可发现名单，不限制调用未列出的原始模型 ID。
- **`public_only`**：仅返回已命中当前配置目标的公开模型。
- **`disabled`**：鉴权通过后直接返回 `404 model_list_disabled`。

## 4. 请求体限制与二进制透传边界

- **需要检查的请求体上限**：**`16 MiB`**（超限返回 `413 request_too_large`），读取等待上限 **`30 秒`**（超时返回 `408 request_timeout`）。支持检查 `Content-Encoding: gzip` 请求体（解压检查同样受 `16 MiB` 限制），未修改时按原压缩字节透传。
- **二进制响应透传**：当上游返回非 `text/event-stream` 且 `Content-Type` 属于 `audio/*`、`image/*`、`video/*` 或 `application/octet-stream` 时，网关直接流式透传原始字节，跳过 `response_body` 策略窗口和正文观测缓存（`prepare_request`、`response_headers`、`attempt_result` 仍正常运行）。
- **OpenAI Responses** 支持在提交业务响应前对未压缩 SSE 中的指定错误[自动重试](/guide/routing#openai-responses-早期流错误重试)，默认关闭。
- **不支持的协议形态**：不支持 `multipart/form-data` 文件上传类接口、批处理查询/删除接口，以及 WebSocket 升级（上游返回 `101` 将被拒绝并返回 `502 upstream_upgrade`）。

## 5. 并发准入与常见网关拒绝错误码

当请求未能发出或被网关本地拒绝时，返回结构化 JSON 错误响应（不会触发上游重试或被动冷却）。并发满额有界等待（见 [路由、粘性与故障转移 — 并发满额有界等待](/guide/routing#并发满额有界等待)）引入的两类 `429` 拒绝与常规目标不可用 `503` 严格区分：

| HTTP 状态 | 错误码（`code`） | 触发条件与语义 |
| --- | --- | --- |
| `429 Too Many Requests` | `capacity_queue_full` | 请求配置开启了 `wait_when_exhausted` 或 `wait_highest_priority`，但当前请求配置排队数已达 `capacity_wait_max_queue` 上限或触发进程全局排队上限（`4096`） |
| `429 Too Many Requests` | `capacity_wait_timeout` | 请求在 FIFO 队列中等待已满 `capacity_wait_timeout_ms` 仍未取得并发槽位（在 `wait_highest_priority` 模式下已完成到期后的单次低优先层溢流检查且仍无可用目标） |
| `503 Service Unavailable` | `no_target` | 不存在满足模型映射/直通、目标筛选与认证准入的合法候选，或候选全部处于停用、撤销、被动冷却、运行态自动隔离，或在 `capacity_wait_mode: "reject"`（默认）下全部并发满额 |
| `503 Service Unavailable` | `selection_unavailable` | 合法候选超过 `1` 个但请求配置未声明 `routing.selection`（`weighted` / `priority`） |
