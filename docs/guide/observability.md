# 用量与观测诊断

RelayLeaf 内置异步、低侵入的请求观测与实时运行态监控，帮助管理员追踪 Token 用量、响应耗时分布、上游错误原因与在途请求状态，且确保观测写入故障绝不阻塞数据面转发。

## 1. 异步记录与覆盖率保障

- **非阻塞队列**：除 4 条本地合成的模型发现 `GET` 接口外，所有数据面 AI 请求完成后会异步投递到容量为 `256` 的内存缓冲队列，由后台落库；
- **缺口如实披露（`coverage`）**：若极端高压下队列满或数据库瞬时写入失败，网关不会默默丢弃而不告知，而是在 `256` 槽位的环形缓冲中记录缺口原因（`queue_full` / `encoding_failed` / `save_failed`），并在观测列表与统计查询响应的 `coverage` 字段中明确呈现；
- **单条观测序列化上限**：每条请求主观测 JSON 上限 `64 KiB`；响应体观察采用有界流式抓取（非流式/gzip 响应前缀上限 `256 KiB`，单 SSE 帧上限 `64 KiB`，最多提取 `4096` 个事件），二进制媒体响应与 Gemini 嵌入成功响应跳过正文缓存。

## 2. 记录内容与多维统计

### 请求与尝试事实
每条请求记录包含完整的请求级与尝试（attempt）级事实：
- **基础归属**：`caller_id`（Gateway Key ID）、`request_profile_id`、`profile_revision`、`operation`（如 `openai/v1/chat_completions`）、请求模型与状态（`available`/`missing`/`invalid`/`ambiguous`/`unavailable`）、`reasoning_effort`、认证状态、终止阶段（`stage`）、错误码与交付状态（`delivery.attempt` 与 `delivery.state`）；
- **单次尝试明细**：起止时间、`upstream_id`、`credential_id`、`wire_model`、`reported_model`、HTTP 状态码、`sending` 状态（`sent` / `not_sent` / `unknown`）、结构化传输错误与细分（`transport_error` / `transport_error_detail`）、上游错误码（`upstream_error_code`）、响应形态（`response_mode`）及 `canceled` 标记；
- **客观耗时指标**：
  - **`ttfb_ms`**：首字节/响应头到达耗时；
  - **`ttft_ms`**：流式回复首个有效内容 token 耗时；
  - **总耗时**：`finished_at - started_at`。
- **结果五分类**：`success_2xx`、`rate_limited_429`、`client_4xx`、`server_or_transport`、`canceled`。

### 双视图用量与分组统计
管理台「观测」页面及管理 API 提供两类统计视角：
- **请求级统计（`GET /api/admin/v1/observations/stats?view=delivery|all`）**：
  - `view=delivery`：仅统计最终实际交付给客户端的那次尝试的用量；
  - `view=all`：汇总包含重试/故障转移在内的全部尝试用量（按 12 类原生操作语义分组汇总，避免不同协议的计数语义混加）。
- **尝试级多维统计（`GET /api/admin/v1/observations/attempts/stats`）**：
  - 支持按 `since`、`until`、`caller_id`、`upstream_id`、`credential_id`、`wire_model`、`reasoning_effort`、`outcome` 过滤；
  - 支持 `group_by` 按 **`upstream`**、**`credential`**、**`wire_model`**、**`caller`**、**`reasoning_effort`** 分组输出五分类结果计数与 **`TTFB` / `TTFT` / `Duration` 的 P50、P95 及样本数**。

## 3. 实时运行态与在途诊断

除历史观测库外，管理台还提供完全基于进程内存的实时视图（零额外磁盘 I/O）：
- **运行态健康（`GET /api/admin/v1/runtime/health`）**：
  - 展示 `1 小时` 滚动窗口（`12 × 5 分钟` 桶）内各上游与凭据的请求结果统计及 `TTFB` / `TTFT` / `Duration` P50/P95；
  - 展示 `60 秒` 短窗口动态健康指标（`error_rate`、`smoothed_ttfb_ms`、`tokens_per_sec`、`tier`）；
  - 列出当前全部活跃冷却（`cooldown`）与挂起隔离（`suspend`）条目，并支持按上游、凭据或单个目标一键解除。
- **在途请求与时间线（`GET /api/admin/v1/runtime/in-flight`）**：
  - 实时查看当前正在处理中的请求、当前所处尝试、已完成历史尝试及内存中的在途诊断详情（支持分页与单条诊断展开）。

## 4. 可选诊断文本与隐私边界

默认情况下，观测记录只保存**结构化失败事实**（如 `category`、`status`、`error_code`、挂接位置 `owner_kind` / `position` / `policy_id` / `window`），**不保存**上游错误正文或 Starlark `fail(...)` 的原始文本。

排查上游兼容问题或调试策略脚本时，可在对应的 **Request Profile** 中按需显式开启：
- `routing.save_policy_error_text`（默认 `false`）：保存脱敏截断后的策略报错文本；
- `routing.save_upstream_error_text`（默认 `false`）：保存脱敏截断后的上游非 2xx 错误摘要（包含 SSE 错误帧、HTML `<title>` 摘要，以及对未缓冲故障转移响应的有界预窥探：`<= 4 KiB` 原始 / `<= 8 KiB` gzip / `100ms` 上限）。

**隐私与容量约束**：
- 每请求最多记录 `32` 条诊断（其中策略诊断最多 `8` 条），单条诊断文本上限 **`512` 字节**，单请求诊断文本总预算 **`4096` 字节**；
- 写入前自动剔除控制字符并脱敏当前 Gateway Key、上游凭据材料、代理口令、内联 `Bearer ...`、`sk-...`、`AIza...` 及常见 `api_key` / `access_token` / `authorization` 键值；
- 诊断文本单独存储在 `diagnostic_text` 列，具备更短的独立 TTL（默认 `24h`），查询诊断接口时必须显式传入 `?text=true` 才会返回。

## 5. 保留策略与手动清理

观测保留参数通过部署侧环境变量在 `serve` 启动时配置（见 [部署与运维](/guide/deployment#环境变量全表)）：

| 环境变量 | 默认值 | 允许范围 |
| --- | --- | --- |
| `RELAY_LEAF_OBSERVATION_TTL` | `168h`（7 天） | `1s`–`8760h`（365 天） |
| `RELAY_LEAF_DIAGNOSTIC_TTL` | `24h` | `1s`–`8760h`（365 天） |
| `RELAY_LEAF_OBSERVATION_MAX_GROUPS` | `100000` | `1`–`1000000` |

- 后台每 `1 分钟` 按批（每批 `256` 行）回收过期或超量记录；
- 若重启时调短了保留时长，逻辑截断点会立即前推，过期记录不再对查询可见；
- 管理员也可在管理台或调用 `POST /api/admin/v1/observations/clear` 按时间点主动清理主观测记录（`scope: "main"`）或仅清理诊断文本（`scope: "text"`）。
