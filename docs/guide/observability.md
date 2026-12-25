# 用量与观测诊断

RelayLeaf 内置异步、低侵入的请求观测与实时运行态监控，帮助管理员追踪 Token 用量、响应耗时分布、上游错误原因与在途请求状态，且确保观测写入故障绝不阻塞数据面转发。

## 1. 异步记录与记录完整度

- **非阻塞队列与有界微批落盘**：除 4 条本地合成的模型发现 `GET` 接口外，所有数据面 AI 请求完成后会异步投递到容量为 `1024` 的内存缓冲队列，由后台按有界微批（单批最多 `64` 条或最长等待 `150ms`）合并提交落库；进程优雅停机时会在短超时（`2s`）内尽力排空队列中的在途批次，避免阻塞停机；
- **热列与独立 `attempt` 索引表优化**：主观测记录表提取常用查询热列，并配套维护独立的尝试索引表（`relay_attempt_observations`），加速按调用方、模型、上游、凭据、结果与时间范围的游标分页检索及多维统计；
- **记录完整度与写入缺失如实披露（`coverage`）**：若极端高压下队列满或数据库瞬时写入失败，网关不会默默丢弃而不告知，而是在 `256` 槽位的环形缓冲中记录写入缺失原因（`queue_full` / `encoding_failed` / `save_failed`），并在观测列表与统计响应的 `coverage` 字段及管理台顶部提示条中明确呈现（无缺口时标注“未发现写入缺失 · 样本参考”，存在缺口时提示“记录完整度待核实 · 发现 N 段写入缺失”）；
- 每条请求写入数据库的主观测 JSON 上限为 `64 KiB`。二进制媒体响应与 Gemini 嵌入成功响应跳过正文观测。

### 长响应的用量采集

网关随转发持续识别 SSE 事件，并对 JSON 响应及相关事件增量提取模型、用量和错误码，跳过生成内容、向量和图片数据等无关字段。即使前面已有数千个文本增量事件，仍会检查后续用量。结果在 JSON 或事件完整校验后采纳，原始响应字节不因用量采集而改写。

| 流式接口 | 用量来源 |
| --- | --- |
| OpenAI Responses | 读取 `response.completed`、`response.incomplete` 和 `response.failed` 中的 `response.usage`，保留上游实际报告的有效计数 |
| OpenAI Chat Completions | 读取 `[DONE]` 前的 `usage` 块。需要上游报告用量时，客户端可设置 `stream_options.include_usage`。网关默认不追加该参数 |
| Anthropic Messages | 从 `message_start` 取得初值，按 `message_delta` 的累计计数更新对应字段 |
| Gemini 流式生成 | 使用最近一份有效的 `usageMetadata`，不逐块累加。正常结束且字段完整、缺少协议终结确认时标为 `unfinalized` |

HTTP 200 和正常结束都不能保证上游提供了用量。可在管理 API 的请求明细中查看对应尝试的 `report`。上游只返回 `usage: null` 时，`report.usage.completeness` 为 `"null"`。未观察到用量报告时，`report.usage` 缺省。两种情况都不补零。

观测器对每个被解析的 JSON 或 SSE 事件设置 `64 KiB` 的元数据预算，重复字段也计入预算；最多扫描 `256` 层嵌套，SSE 事件名上限为 `256` 字节。gzip 响应按解压后的大小累计观察最多 `64 MiB`。

观测超限或传输中断时，网关保留已取得的有效计数，`report.issue` 记录首先发现的问题。单个事件超限（`frame_limit`）后仍会尝试读取后续事件。gzip 解压累计超限（`gzip_decoded_limit`）后停止旁路解码，原响应继续转发。

## 2. 记录内容与多维统计

### 请求与尝试事实
每条请求记录包含完整的请求级与尝试（attempt）级事实：
- **基础归属**：`caller_id`（Gateway Key ID）、`request_profile_id`、`profile_revision`、`operation`（如 `openai/v1/chat_completions`）、请求模型与状态（`available`/`missing`/`invalid`/`ambiguous`/`unavailable`）、`reasoning_effort`、认证状态、终止阶段（`stage`）、错误码与交付状态（`delivery.attempt` 与 `delivery.state`）；
- **单次尝试明细**：起止时间、`upstream_id`、`credential_id`、`wire_model`、`reported_model`、HTTP 状态码、`sending` 状态（`sent` / `not_sent` / `unknown`）、结构化传输错误与细分（`transport_error` / `transport_error_detail`）、上游错误码（`upstream_error_code`）、响应形态（`response_mode`）及 `canceled` 标记；
- **客观耗时指标**：
  - **`ttfb_ms`**：首字节/响应头到达耗时；
  - **`ttft_ms`** 表示从发起上游请求到收到首个有效 SSE 事件的耗时。gzip 流不记录此值。
  - **总耗时**：`finished_at - started_at`。
- **结果五分类**：`success_2xx`、`rate_limited_429`、`client_4xx`、`server_or_transport`、`canceled`。

上游返回 HTTP `200` 后仍可能通过 SSE 报告生成失败，错误事件也可能完整交付（`committed`）。请求列表与详情按实际交付的那次尝试显示状态。`report.terminal` 为 `failed` 或 `error` 时显示「上游流式错误」，为 `incomplete` 时显示「上游响应未完成」。结果筛选和统计仍按 HTTP 状态与传输结果分类。

### 双视图用量与分组统计
管理台「明细观测」页面（`/admin/observations`）及管理 API 提供两类精确明细统计视角：
- **请求级统计（`GET /api/admin/v1/observations/stats?view=delivery|all`）**：
  - 支持按 `since`、`until`、`caller_id`、`request_profile_id`、`operation`、`model`、`reasoning_effort`、`outcome` 筛选；
  - `view=delivery`：仅统计最终实际交付给客户端的那次尝试的用量；
  - `view=all`：汇总包含重试/故障转移在内的全部尝试用量（按 12 类原生操作语义分组汇总，避免不同协议的计数语义混加）。
- **尝试级多维统计（`GET /api/admin/v1/observations/attempts/stats`）**：
  - 支持按 `since`、`until`、`caller_id`、`upstream_id`、`credential_id`、`wire_model`、`reasoning_effort`、`outcome` 过滤；
  - 支持 `group_by` 按 **`upstream`**、**`credential`**、**`wire_model`**、**`caller`**、**`reasoning_effort`** 分组输出五分类结果计数与 **`TTFB` / `TTFT` / `Duration` 的 P50、P95 及样本数**。

## 3. 两级 UTC 预聚合与「统计分析」页面

面向长时间范围的趋势观察与多维排行，管理台提供独立的「统计分析」页面（`/admin/analytics`），对应管理 API `GET /api/admin/v1/observations/analytics`，避免对海量明细表做全量扫描：

- **两级 UTC 预聚合与本地自然日归组**：后台微批落盘时同步维护 **5 分钟桶**（默认保留 `48h`，可调范围 `1h`–`30d`）与 **1 小时桶**（默认保留 `90d`，可调范围 `1d`–`365d`）两级 UTC 预聚合数据；**不单独建 UTC 天表**，当按日查看趋势（`series_step=day` 或 `auto` 选中按日步长）时，服务端直接基于 1 小时桶按浏览器本地时区偏移（`tz_offset_min`，范围 `-720`–`840`）实时归组为本地自然日。
- **3 张窄维度预聚合表**：预聚合按职责拆分为**请求用量**、**尝试性能**与**错误诊断**三张窄维度表，控制组合维度基数与写入开销，同时覆盖请求成功率/重试兜底、多维耗时吞吐与错误归因。
- **34 桶固定对数直方图与精确均值并列**：请求用量与尝试性能预聚合为耗时指标（`TTFB`、`TTFT` 与总耗时）维护 `34` 桶固定对数直方图（上界对齐单次尝试最大可配超时 `60` 分钟 / `3600000` ms，含 `>60m` 溢出桶），在查询聚合时合并直方图估算 P50/P95（接口通过 `latency_mode: "histogram_estimated"` 与 `latency_cap_ms` 显式标明估算语义与封顶上界），并与不受封顶影响的精确平均值及样本数并列呈现；管理台「延迟与速率」视图支持按 `TTFB` / `TTFT` / `总耗时` / `流式速率 (tok/s)` 单指标切换，采用 60 进制时间友好纵轴与容器宽度感知的自适应范围柱（超密时段自动回退区间面积带）及独立速率纵轴。
- **12 语义组隔离与缓存趋势**：Token 用量统计沿用 12 类原生操作计量语义分组（如 `openai_generation`、`anthropic_generation`、`gemini_generation` 等），严格按相容分组汇总，不跨组混加、不补零；「Token 消耗」趋势图同步呈现所选语义组内的缓存命中率变化。
- **维度拆解、交互聚焦与一键下钻**：响应同步返回当前排行维度的分时段 Top 5 + 其他拆解序列（`breakdown_series`），支持在趋势图中按当前排行维度拆解流量与 Token 构成、点击图例显隐系列、悬停数据点实时预览单时段汇总、拖拽刷选放大时间窗；全部 8 维排行（其中 `caller` 与 `reasoning_effort` 同时合并请求侧与尝试侧延迟/速率指标）支持点击对象名在本页聚焦筛选（并随单侧筛选自动对齐请求/尝试展示口径）或一键下钻至「明细观测」页面排查原始记录。

## 4. 实时运行态与在途诊断

除历史观测库外，管理台还在「运行概览」「上游接入」「上游凭据」与「明细观测」页面提供完全基于进程内存的实时视图（零额外磁盘 I/O）：
- **运行态健康（`GET /api/admin/v1/runtime/health`）**：
  - 支持可选查询参数 `upstream_id`、`credential_id` 与 `include_buckets=true`（仅接受严格 `true` / `false`）；展示 `1 小时` 滚动窗口（`12 × 5 分钟` 桶）内各上游与凭据的请求结果分布、颗粒走势与 `TTFB` / `TTFT` / `Duration` 窗口 P50/P95 及分桶 Min/P50/P95/Max 分布；无近期调用且无阻挡时如实呈现中性「待观测」状态，不发送主动探测；
  - 展示短窗口（默认 `60 秒`，可在「系统设置 → 目录与路由」热调 `10`–`600` 秒）动态健康指标（`error_rate`、`smoothed_ttfb_ms`、`tokens_per_sec`、`health_tier`），单上游/单凭据详情同步拆解活跃短窗子目标（`short_window_targets`），按降级与错误率优先排序；
  - 追踪当前进程生命周期内的最近调用、最近成功与结构化最近失败摘要（`last_call_at`、`last_success_at`、`last_failure`，不含自由错误文本或正文），以及当前并发占用与并发满额排队关联计数（`waiting_capacity_total`、`waiting_capacity`）；
  - 列出当前全部活跃冷却（`cooldown`）与挂起隔离（`suspend`）条目，并支持按上游、凭据、单个目标或全局一键解除全部冷却与隔离；管理台内各 5 分钟颗粒支持点击直接下钻至对应时间段的「明细观测」。
- **在途请求与时间线（`GET /api/admin/v1/runtime/in-flight`）**：
  - 实时查看当前正在处理中的请求、所处阶段（含并发满额有界排队期间的 `waiting_capacity` 阶段）、当前活跃尝试、已完成历史尝试及内存中的在途诊断详情（支持分页与单条诊断展开；不计入历史统计与记录完整度）。

## 5. 可选诊断文本与隐私边界

默认情况下，观测记录只保存**结构化失败事实**（如 `category`、`status`、`error_code`、挂接位置 `owner_kind` / `position` / `policy_id` / `window`），**不保存**上游错误正文或 Starlark `fail(...)` 的原始文本。

排查上游兼容问题或调试策略脚本时，可在对应的 **Request Profile** 中按需显式开启：
- `routing.save_policy_error_text`（默认 `false`）：保存脱敏截断后的策略报错文本；
- `routing.save_upstream_error_text`（默认 `false`）：保存脱敏截断后的上游非 2xx 错误摘要（包含 SSE 错误帧、HTML `<title>` 摘要，以及对未缓冲故障转移响应的有界预窥探：`<= 4 KiB` 原始 / `<= 8 KiB` gzip / `100ms` 上限）。

**隐私与容量约束**：
- 每请求最多记录 `32` 条诊断（其中策略诊断最多 `8` 条），单条诊断文本上限 **`512` 字节**，单请求诊断文本总预算 **`4096` 字节**；
- 写入前自动剔除控制字符并脱敏当前 Gateway Key、上游凭据材料、代理口令、内联 `Bearer ...`、`sk-...`、`AIza...` 及常见 `api_key` / `access_token` / `authorization` 键值；
- 诊断文本单独存储在 `diagnostic_text` 列，具备更短的独立 TTL（默认 `24h`），查询诊断接口时必须显式传入 `?text=true` 才会返回。

## 6. 留存、容量与清理维护

主记录留存、诊断文本留存、最大条数上限、两级预聚合留存与后台回收周期默认由数据库持久化管理，可在管理台「系统管理 → 系统设置 → 留存与清理」（或 `PATCH /api/admin/v1/system/settings`）在线热调并跨重启保留：

| 参数项 | 对应环境变量（可选锁定） | 默认值 | 允许范围 |
| --- | --- | --- | --- |
| 主记录保留时长（`observation.main_ttl_sec`） | `RELAY_LEAF_OBSERVATION_TTL` | `168h`（7 天） | `1s`–`8760h`（365 天） |
| 诊断文本保留时长（`observation.diagnostic_ttl_sec`） | `RELAY_LEAF_DIAGNOSTIC_TTL` | `24h` | `1s`–`8760h`（365 天） |
| 最大主记录条数（`observation.max_groups`） | `RELAY_LEAF_OBSERVATION_MAX_GROUPS` | `100000` 条 | `1`–`1000000` 条 |
| 5 分钟预聚合保留时长（`observation.rollup_5m_ttl_sec`） | `RELAY_LEAF_ROLLUP_5M_TTL` | `48h`（2 天） | `1h`–`720h`（30 天） |
| 1 小时预聚合保留时长（`observation.rollup_1h_ttl_sec`） | `RELAY_LEAF_ROLLUP_1H_TTL` | `2160h`（90 天） | `24h`–`8760h`（365 天） |
| 观测过期回收间隔（`cleanup.observation_reclaim_interval_sec`） | 无（始终可在线热调） | `60s`（1 分钟） | `10s`–`86400s`（24 小时） |

- **两级预聚合留存独立解耦**：5 分钟桶与 1 小时桶的留存策略与主明细留存（`main_ttl_sec`）及主记录条数上限（`max_groups`）完全独立；即使明细记录因短留存或高流量触达 `max_groups` 被回收，已落盘的预聚合趋势仍可按自身 TTL 继续保留。
- **环境变量锁定规则**：若启动 `serve` 时显式传入了前五项中某项环境变量，该字段会在启动期应用并锁定为只读（界面展示「环境变量锁定」标识，见 [部署与运维](/guide/deployment#环境变量全表)）；未传入环境变量的字段继续支持在线热调。
- **单调截断语义**：缩短留存时长或调小最大条数后，对应逻辑截断水位会立即单调前推，超出记录立刻在查询中隐藏并由后台按批（每批 `256` 行）物理回收；**调长留存时长或上限不会复活此前已截断或清理的历史数据**。
- **按时间点主动清理**：管理员可在「系统管理 → 系统设置 → 留存与清理」的按时间点清理面板或调用 `POST /api/admin/v1/observations/clear`，按指定时间点主动清理：
  - `scope: "main"`：清理主观测记录（含关联尝试索引与诊断文本），支持可选布尔参数 `include_rollups`（默认 `false`；设为 `true` 时同步按 5 分钟 / 1 小时整桶边界清理预聚合数据）；
  - `scope: "rollup"`：仅按 5 分钟 / 1 小时整桶边界清理预聚合汇总，保留主明细记录；
  - `scope: "text"`：仅清理显式诊断文本，保留主记录与预聚合汇总。
- **存储概览、立即回收与 SQLite 空间整理**：在「系统管理 → 系统设置 → 留存与清理」的「存储概览与手动维护」面板（对应 `GET /api/admin/v1/system/overview` 与 `POST /api/admin/v1/system/maintenance/cleanup`）可查看观测总条数、含诊断文本条数、尝试索引行数、三张预聚合表行数、最早记录时间及数据库文件/可回收空间，并支持手动触发**立即回收**（`observations_trim`）以及 SQLite **整理空间**（`sqlite_compact`，即 `VACUUM`，执行期间短暂锁定数据库写入）。
