# 路由、粘性与故障转移

RelayLeaf 的所有调度策略都在 **Request Profile** 的 `routing` 字段及各上游/凭据运行参数中显式声明。默认定位是**可预测、不隐式重试**，只有显式启用对应能力后才会介入。

## 1. 候选解析与选择顺序

每次请求在认证通过并完成入口 `prepare_request` 策略后，按以下 5 步严格收敛到最终出站目标：

1. **硬约束与准入过滤**：
   - 满足 Request Profile 的 `target_selection`（上游与凭据两维允许/排除）；
   - 目标上游配置了对应 `native` 与 `version/operation` 端点，凭据具备有效认证；
   - 满足公开模型映射（命中已登记公开模型时只走映射，零命中直接返回 `503 no_target`，绝不回退直通），或按 `native_passthrough_mode` 满足未登记模型直通（`credential_models` 仅按原字符串区分大小写精确匹配各合法目标凭据在对应接口族的已采纳名单，`any` 直接纳入全部满足目标筛选与接口/认证准入的目标，`disabled` 拒绝未登记模型）；
   - 若请求携带 `previous_response_id` 且存在未过期的 Responses 绑定，仅保留绑定范围内的目标；
   - 排除处于并发上限（`concurrency_limit`）、被动冷却（`cooldown`）或隔离挂起（`suspend`）的目标；若 Request Profile 显式开启了[并发满额有界等待](#并发满额有界等待)，首次发送准入在满足对应满额条件时可进入 FIFO 有界队列等待槽位释放，而非立即溢流或直接返回 `503 no_target`。
2. **静态优先级收敛（仅 `selection: "priority"`）**：
   - 先筛选出有效 `priority` 最高的上游集合；
   - 再在每个上游内筛选出有效 `priority` 最高的凭据集合（数值越大优先级越高，默认 `0`；Request Profile 可按 ID 覆盖上游/凭据默认优先级）。
3. **动态健康剔除（仅开启 `dynamic_tiering: true`）**：
   - 剔除处于 `degraded` 降级态的目标；若全部候选均已降级，则回退到完整候选池避免全量不可用。
4. **软粘性优先（仅开启 `soft_affinity: true`）**：
   - 若当前调用方 + 会话键 + 原始模型命中了未过期软粘性记录，且该目标仍在当前健康候选池内，则直接复用该目标。
5. **动态速度分层与平台优先加权随机**：
   - 若开启 `dynamic_tiering`，按 `fast` → `normal` → `slow` 取最高非空档位；
   - 在最终候选池内采用**平台优先两段加权随机**：先按上游权重选上游，再按凭据权重选凭据（权重默认 `1`，合法范围 `1`–`1000000`，可在 Request Profile 覆盖），最后在该凭据命中的多个 `wire_model` 中均匀随机。

::: info 多候选时必须指定选择策略
当合法候选大于 `1` 个且 `routing.selection` 为空时，网关不会隐式猜测调度方式，而是返回 `503 selection_unavailable`；请明确设置为 `weighted` 或 `priority`。
:::

### 并发满额有界等待

上游与凭据的 `concurrency_limit` 仅声明供给侧物理并发容量上限；并发满额时是否等待以及等待护栏统一在 **Request Profile** 的 `routing` 中声明，并由进程内保守全局排队上限（**`4096`**）兜底防护内存。

| 模式（`capacity_wait_mode`） | 首次发送准入行为 |
| --- | --- |
| `reject`（默认） | 不排队。高优先级满额时立即溢流至同层或较低优先级的可用候选；全部不可用时返回 `503 no_target`（规范化回读 JSON 中省略该字段及下方两项护栏） |
| `wait_when_exhausted` | 优先立即路由至任意当前可用的合法候选（含较低优先级）；仅当固定候选集全部不可用且至少存在一个仅因 `concurrency_limit` 满额受阻的非故障合法候选时，进入单配置 FIFO 有界队列等待任一合法目标释放槽位 |
| `wait_highest_priority` | 在 `selection: "priority"` 下，当排除停用、撤销、冷却与自动隔离后的当前最高生效优先层全员并发满额时，先进入 FIFO 有界队列仅等待该最高优先层释放槽位，最长等待 `capacity_wait_timeout_ms`；超时仍无高优空槽时立即执行单次非等待溢流尝试发往当前可用的较低优先层，仍无可用目标则直接返回 `429 capacity_wait_timeout`（绝不叠加二次等待）。在非 `priority` 政策或不存在较低优先层时等效于全满单次等待 |

开启 `wait_when_exhausted` 或 `wait_highest_priority` 时，必须同时配置双有界护栏：

| 参数 | 允许范围 | 说明 |
| --- | --- | --- |
| `capacity_wait_mode` | `reject` \| `wait_when_exhausted` \| `wait_highest_priority` | 默认 `reject`；非法值返回 `400 invalid_input`（`error.field: "routing.capacity_wait_mode"`） |
| `capacity_wait_timeout_ms` | `1`–`300000` ms | 单请求最长等待时长；开启等待时必填，`reject` 模式下清空并省略；非法或缺失返回 `400 invalid_input`（`error.field: "routing.capacity_wait_timeout_ms"`） |
| `capacity_wait_max_queue` | `1`–`1000` | 单 Request Profile 最大排队数；开启等待时必填，`reject` 模式下清空并省略；非法或缺失返回 `400 invalid_input`（`error.field: "routing.capacity_wait_max_queue"`），另受进程全局总排队上限 `4096` 兜底约束 |

**运行边界与状态语义**：
- **仅作用于首次发送准入**：内置故障转移/重试的后续 attempt 与 Starlark 策略显式延迟均不排队，也不消耗或叠乘单请求 `60s` 累计纯等待预算。
- **只等并发满额，不等故障阻挡**：仅因停用、撤销、被动冷却或自动隔离不可用的目标绝不触发排队；排队期间若所等候集合全部转为非满额阻挡，网关会立即唤醒并退出（返回 `503 no_target`，或在 `wait_highest_priority` 下存在可用健康低优先层时立即溢流）。
- **FIFO 事件唤醒与固定快照重核**：由本地 transport 退出释放槽位时事件驱动唤醒（无轮询），等待期间不产生 attempt、不预占名额；唤醒后须在同一整请求固定快照内重新核验认证、限制、冷却/隔离、容量、软粘性与 Responses 硬引用，再原子取得并发许可；若最后槽位被其他并发请求抢占，会自动按剩余可用候选重核。
- **取消优先与预提交保活边界**：客户端取消与请求总截止时间优先于 `capacity_wait_timeout_ms`，取消后立即退队、不记 attempt 也不触发冷却；`sse_keepalive_precommit` 仅在首次并发准入通过后才启动，不会提前写响应头，确保队满与超时清晰返回 `429`。
- **明确的 `429` 拒绝与在途可见性**：单配置队列满或触发全局 `4096` 上限时返回 `429 capacity_queue_full`，等待超时无空槽返回 `429 capacity_wait_timeout`（区别于 `503 no_target`）；排队期间在 `GET /api/admin/v1/runtime/in-flight` 中可见 `stage: "waiting_capacity"`。

## 2. 粘性会话与 Responses 严格引用

### 客户会话软粘性（`soft_affinity`）

适合在多上游环境下提高 Prompt Cache 命中率。

- **显式开启**：必须在 Request Profile 中将 `routing.soft_affinity` 设为 `true`（仅声明会话提取来源不会自动开启粘性）。
- **会话来源提取**：通过 `routing.session_sources` 按序声明最多 `16` 条来源，每条支持：
  - `kind`: `"header"`、`"query"` 或 `"json"`（点分路径，最多 `6` 段、`256` 字节，仅检查 `<= 2 MiB` 的请求体）；
  - `group`: 可选等价命名空间，不同来源设置相同 `group` 时共享同一粘性键；
  - 禁止使用认证/敏感名称（如 `authorization`、`cookie`、`x-api-key`、`x-goog-api-key`、`key`、`previous_response_id` 等）。
- **隔离与有效期**：
  - 进程内保存，最多 `16384` 条，按 `(caller_id, 会话命名空间, 会话值, native, operation, 原始模型)` 做 SHA-256 隔离（Gemini `streamGenerateContent` 与 `generateContent` 共用同一粘性键）；
  - 默认**空闲 `30 分钟`（`1800` 秒）自动失效**（每次发起尝试时刷新有效期），可在「系统管理 → 系统设置 → 目录与路由」热调（`lifetimes.soft_affinity_ttl_sec`，范围 `60`–`86400` 秒，仅作用于新建立或续期记录）；
  - 属于“软优先”：当目标不可用、被冷却/隔离、跌出最高优先级或降级时自动无缝切换。

### OpenAI Responses 严格引用追踪（`track_responses`）

适用于前台 `POST /v1/responses`（非 `"background": true`）的 `previous_response_id` 连续对话：

- 开启 `routing.track_responses: true` 后，网关在向客户端提交 JSON 响应体或首个包含 `response.id` 的 SSE 帧之前（预提交观察窗口上限 `5s`），将 `response.id` 持久化绑定到 `(caller_id, upstream_id, credential_id 或共享 response_scope, OpenAI-Organization/Project 摘要)`；
- 默认 **`24 小时`（`86400` 秒）有效期**、数据库默认最多保留 **`100000` 条**（内存验证缓存 `16384` 条），服务重启后依然生效；可在「系统管理 → 系统设置 → 目录与路由」热调续接保证窗口（`lifetimes.response_binding_ttl_sec`，范围 `60`–`604800` 秒，仅作用于新建绑定）与最大条数上限（`lifetimes.response_binding_max_entries`，范围 `1000`–`1000000` 条）；
- 同一上游下的多份凭据若共享上游账户上下文，可在 OpenAI 凭据的 `model_access.openai.response_scope` 中填写相同标识，允许它们共同承接该上游的 Responses 续写；
- 后续携带 `previous_response_id` 的请求受到硬约束，不会跨到不兼容的上游或组织上下文。

::: tip 策略恢复记忆时长也可在同一页面热调
若策略挂接开启了 `recovery_memory`，其默认空闲有效期为 **`30 分钟`**（`1800` 秒），同样可在「系统设置 → 目录与路由」的「会话与缓存时限」热调（`lifetimes.recovery_memory_ttl_sec`，范围 `60`–`86400` 秒，仅作用于新写入或续期记录）。
:::

## 3. 超时与 SSE 保活

### 单次尝试上游超时（`0`–`3600` 秒，`0` 表示关闭）

所有超时参数按**单次上游尝试（attempt）**计算，超时后可结合重试/故障转移规则继续尝试其他候选：

| 字段 | 适用请求 | 计时范围 |
| --- | --- | --- |
| `stream_first_byte_timeout_sec` | 已确认的流式请求 | 从发出请求到收到响应头并读到首个非空 SSE 响应字节 |
| `stream_idle_timeout_sec` | SSE 流式响应交付期间 | 上游连续无数据可读的最大静默间隔（不受客户端慢读或保活注释帧影响） |
| `non_stream_timeout_sec` | 全部非流式请求（含二进制音频流） | 从发出请求到完整读完响应体 EOF |

**确认的流式请求判定规则**：
- Gemini `streamGenerateContent?alt=sse`；
- OpenAI `responses`、`chat_completions`、`images_generations` 及 Anthropic `messages` 请求体顶层 `"stream": true`；
- OpenAI `audio_speech` 请求体顶层 `"stream_format": "sse"`。

### 出站 SSE 保活（`sse_keepalive_*`）

当上游思考时间较长、中间反向代理（如 Nginx、Cloudflare）容易提前断开空闲连接时，可开启出站 SSE 保活：

- `sse_keepalive_interval_sec`（`0`–`300` 秒，`0` 关闭）：在 SSE 响应未压缩（`identity`）的完整事件边界定期向客户端发送 `: keep-alive\n\n` 注释帧；
- `sse_keepalive_precommit`（布尔，需先开启 `sse_keepalive_interval_sec > 0`）与 `sse_keepalive_precommit_delay_sec`（`0`–`600` 秒，默认等于间隔）：针对确认的流式请求，在首次并发容量准入通过后开始计时；若超过延迟仍未收到上游响应头，网关先向客户端提交 `200 text/event-stream` 并发送保活注释帧，同时在发出实际业务事件前**仍保留故障转移能力**；若最终全部尝试失败，会输出对应协议族格式的 SSE 错误事件（并发满额排队期间不会提前触发预提交，确保 `429` 拒绝响应保持干净）。

## 4. 受控重试与故障转移

默认 `routing.allow_retries` 为 `false`。显式开启后，可通过以下参数精细控制行为：

| 参数 | 默认值 | 范围与说明 |
| --- | --- | --- |
| `allow_retries` | `false` | 重试与故障转移总开关（含内置规则和 Starlark `continue`） |
| `max_attempts` | `3` | 单请求总尝试次数（含首次），范围 `1`–`32` |
| `allow_possible_duplicate` | `false` | 是否允许 Starlark 策略在请求可能已送达上游时主动申请重发 |
| `retry_rules` | 空 | 最多 `16` 条，按顺序采用首条命中的规则。每条规则至少填写 `statuses`、`transport_errors`、`stream_errors` 中的一项，任一条件匹配即按该规则的 `mode`、次数上限和间隔调度 |
| `retry_mode` | `failover_only` | 未命中 `retry_rules` 时的默认调度模式：`failover_only`（仅换源）、`failover_first`（优先换源，无候选再同渠道重试）、`same_target_first`（优先同渠道重试至上限再换源）或 `same_target_only`（仅同渠道重试） |
| `same_target_max_attempts` | 等于 `max_attempts` | 默认策略允许同渠道重试时的单目标最大尝试次数（含首次），范围 `1`–`32` |
| `same_target_retry_delay_ms` | `0` | 同渠道重试固定等待间隔，`0`–`30000` ms（切换其他候选始终 `0` ms） |
| `failover_statuses` | 空 | 默认策略触发重试/故障转移的 HTTP 状态码列表（`400`–`599`，命中即允许重发） |
| `failover_transport_errors` | 空 | 默认策略触发重试/故障转移的传输错误类别：`connect`、`timeout`、`write`、`response`、`other` |
| `failover_stream_errors` | 空 | 默认策略下触发重试的 OpenAI Responses 流错误码，可选 `rate_limit_exceeded`、`server_error` |
| `failover_duplicate_transport_errors` | 空 | 全局约束（含默认策略与 `retry_rules`）：允许在请求“已发送或发送结果未知”时仍继续重试的传输错误类别；`connect` 确认未发送无需勾选，`write`/`response`/`other` 与发包后的 `timeout` 须勾选才会重试 |

::: warning 安全硬边界
1. **单请求累计纯等待上限 `60s`**：内置同目标固定等待间隔与 Starlark `continue.delay_ms` 共享同一 `60s` 纯等待预算；超过预算或距离客户端超时不足时直接停止继续重试。首次准入的[并发满额有界等待](#并发满额有界等待)仅在首次发送前生效，不消耗此 `60s` 重试等待预算，后续重试 attempt 也不会再次排队。
2. **提交后不重放**：一旦向上游客户端提交了响应头和业务字节（预提交 SSE 保活尚未发业务事件除外），绝不会静默发起二次尝试。
3. **冷却前检**：执行同目标等待前，若该目标已被隔离挂起或剩余冷却时间大于本次固定等待间隔，网关会立即跳过等待（允许切换时直接故障转移）。
:::

### OpenAI Responses 早期流错误重试

流错误重试默认关闭。在请求配置中开启失败重试后，可在「默认兜底策略」（`failover_stream_errors`）或「按错误分流规则」（`retry_rules[].stream_errors`）中选择 Responses 流错误。**勾选错误码即允许重发请求，可能产生额外费用。**

```json
{
  "allow_retries": true,
  "max_attempts": 3,
  "retry_mode": "same_target_first",
  "same_target_retry_delay_ms": 1000,
  "failover_stream_errors": ["rate_limit_exceeded", "server_error"]
}
```

网关在提交业务响应前预读 HTTP `2xx` 的未压缩 SSE，匹配 `response.failed` 的 `response.error.code` 或 `error` 的顶层 `code`。预读最多 `256 KiB`，最长等待 `5` 秒，遇到输出或未知事件会提前结束。后续流错误不再触发内置重试。

分流规则未填写 `same_target_retry_delay_ms` 时继承默认间隔。流错误仅在实际间隔大于 `0` 时触发同上游重试。间隔为 `0` 时仍可按调度模式换源。

## 5. 被动冷却、自动隔离与动态健康分层

### 被动冷却（`cooldown`）与指数退避

在上游 `runtime_settings` 配置 `cooldown_ms`（`0`–`86400000` ms，最大 24 小时）及 `cooldown_statuses` / `cooldown_transport_failure` 后：
- 冷却按目标四元组 `(credential_id, native, version/operation, wire_model)` 独立生效；
- 连续遇到瞬态失败（传输失败、`429`、`5xx`）时冷却时长指数递增（`cooldown_ms × 2^(level-1)`，上限为 `max(cooldown_ms, 冷却阶梯上限)`；冷却阶梯上限默认 `600` 秒，可在「系统设置 → 目录与路由」热调 `10`–`86400` 秒）；任意一次 `2xx` 立即重置连续失败计数。

### 分级自动隔离（`suspend`）

以下明确的非瞬态故障默认会自动在进程内触发**挂起隔离（`suspend`）**，直到人工解除、更新凭据/上游配置或重启服务（不会修改数据库中的 `enabled` 开关）；三类规则均可在「系统管理 → 系统设置 → 目录与路由」中独立开启或关闭：

| 触发条件 | 隔离粒度 | 原因标识 | 系统设置开关（默认开启） |
| --- | --- | --- | --- |
| 上游返回 `401` 或 `403` | 凭据（`credential`） | `auth_failure` | `health.auto_suspend_auth_failure` |
| 上游返回 `402`，或错误码为 `insufficient_quota` / `billing_hard_limit_reached` | 凭据（`credential`） | `insufficient_balance` | `health.auto_suspend_insufficient_balance` |
| 上游返回 `404` 且错误码为 `model_not_found` | 目标（`target`） | `model_not_found` | `health.auto_suspend_model_not_found` |

此外，Starlark 策略也可通过 `isolate` 动作在 `target`、`credential`、`upstream` 粒度施加受控冷却（最长 `1h`）或挂起隔离。管理员可随时在管理台「运行概览」的通道运行态面板手动解除冷却与隔离，或调用 `POST /api/admin/v1/runtime/cooldowns/clear` 并显式指定 `scope`（`upstream` / `credential` / `target` / `all`）按上游、凭据、单个目标或全局一键解除全部冷却与隔离（不修改持久配置，也不中断在途请求）。

### 动态健康观测与速度档位分层（`dynamic_tiering`）

网关始终在内存中以短滑动窗口（默认 **`60s`**，最多保留最近 `20` 个非取消样本）跟踪每个 `(credential_id, native, wire_model)` 的短窗口指标：
- **错误率（`error_rate`）**：`429`、`5xx` 与传输失败占比（普通 `4xx` 客户端错误不计入上游健康错误率）；
- **平滑首包延迟（`smoothed_ttfb_ms`）**：EMA（`alpha = 0.3`）；
- **流式生成速率（`tokens_per_sec`）**：针对已完成的非取消 SSE 尝试（输出 token `>= 16`），以 EMA（`alpha = 0.3`）平滑计算。

在 Request Profile 中开启 `routing.dynamic_tiering: true` 后启用自动降级过滤与相对速度分层：
- **降级（`degraded`）**：`sample_count >= 降级最小样本数 && error_rate >= 错误率红线`（默认 `>= 3` 且 `>= 50%`），或 `smoothed_ttfb_ms >= 慢首包 TTFB 红线`（默认 `>= 15000 ms`）；
- **相对档位**（同优先级池内至少 `2` 个具备指标的候选时按池内中位数划分）：
  - **`fast`**：`TTFB <= 中位数 × 0.70` 且快于中位数至少 `200 ms`，或 `TPS >= 中位数 × 1.30` 且快于中位数至少 `5.0 tok/s`（且不同时触发 `slow`）；
  - **`slow`**：`TTFB >= 中位数 × 1.30` 且慢于中位数至少 `200 ms`，或 `TPS <= 中位数 × 0.70` 且慢于中位数至少 `5.0 tok/s`（且不同时触发 `fast`）；
  - **`normal`**：其余正常候选。

以上动态健康门槛、冷却阶梯上限与自动隔离开关均可在「系统管理 → 系统设置 → 目录与路由」（`PATCH /api/admin/v1/system/settings` 的 `health` 分组）在线热调：

| 参数 | 字段名 | 默认值 | 允许范围 |
| --- | --- | --- | --- |
| 短窗口时长 | `health.short_window_sec` | `60` 秒 | `10`–`600` 秒 |
| 降级最小样本数 | `health.degraded_min_samples` | `3` | `1`–`100` |
| 异常错误率红线 | `health.degraded_error_rate` | `50%`（`0.5`） | `5%`–`100%`（`0.05`–`1.0`） |
| 慢首包 TTFB 红线 | `health.degraded_ttfb_ms` | `15000` ms | `500`–`300000` ms |
| 冷却阶梯上限 | `health.cooldown_max_escalation_sec` | `600` 秒 | `10`–`86400` 秒 |
| 异常响应自动隔离开关 | `auto_suspend_auth_failure` / `auto_suspend_insufficient_balance` / `auto_suspend_model_not_found` | 全部 `true` | `true` / `false` |
