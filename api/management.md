# 管理 API

管理界面从同源 `/admin/` 与命令行 HTTP 客户端共享 `/api/admin/v1` 接口。本文路径均相对于 `/api/admin/v1` 前缀。

## 契约分工（权威来源）

- **`api/openapi.json`（OpenAPI 3.1.0）**：由 `backend/internal/management` 经 `task api:gen` 离线导出（服务端二进制不暴露 OpenAPI/Docs HTTP 端点），为全部 **88** 个 `/api/admin/v1` 端点的权威机器可读 Schema 契约，涵盖路径、HTTP 方法、路径/查询/请求体与响应 DTO、`marks` 字段结构、安全方案（`sessionCookie`、`adminToken`）以及 RFC 9457 `Problem` / `ProblemDetails` 错误结构。前端类型 `frontend/src/api.generated.ts` 由此文件生成，并通过 `task api:check` 与 CI 校验零漂移。
- **`api/management.md`（本文件）**：OpenAPI Schema 之外的权威**行为、安全、并发、运行态、Starlark 与数据面契约**。

## HTTP、会话与管理 API 令牌

### 传输、序列化与可选空正文

- 请求与响应采用 UTF-8 JSON；业务对象、管理令牌与独立数组成员编号为正十进制数字字符串，管理账号编号为不透明字符串。请求体上限 `2 MiB`，服务端处理超时 `30 秒`，严格拒绝未知 JSON 字段与多余尾部数据。
- 普通读取及全部管理响应均附带 `Cache-Control: no-store`（及 `X-Content-Type-Options: nosniff`），资源访问除下文明确列出的公开/双态入口外均需有效管理认证（Cookie 会话或管理 API 令牌）。
- **空集合规范化**：所有空数组与空映射统一序列化为 `[]` / `{}`，不返回 `null`（如列表 `items: []`、`policy_bindings: []`、`qualifications: {}`、`known_gaps: []`）。
- **可选空正文 `POST`**：`POST /admin-tokens/{id}/revoke` 与 `POST /catalog/refresh` 统一接受纯空/空白请求体（此时无需 `Content-Type` 头，或传 `application/json`）或携带 `Content-Type: application/json` 的空对象 `{}`；仍严格拒绝非 JSON `Content-Type`、非对象 JSON、未知字段、多余尾部数据及超过 `2 MiB` 的正文。

### 密码会话、管理 API 令牌与响应边界核验

- **浏览器 / 密码会话（`sessionCookie`）**：`POST /session` 下发 `HttpOnly; SameSite=Strict` 会话 Cookie（`relay_leaf_admin`，`Path=/api/admin/v1`，非本地回环地址启用 `Secure`）；API 客户端可保留同一 Cookie。会话保存在进程内存（最多 `1024` 并发会话），采用固定期限（默认 12 小时 / `43200` 秒，可通过系统设置 `lifetimes.admin_session_ttl_sec` 调整，新登录生效），服务重启或改密后须重新登录。`DELETE /session` 注销当前会话，成功返回 `204 No Content`。Cookie 鉴权与登录/登出修改请求须通过同源 `Origin` / `Sec-Fetch-Site` 校验（拒绝 `Sec-Fetch-Site: cross-site`，存在 `Origin` 头时须与当前请求协议/主机一致，否则返回 `403 forbidden`）。
- **受控管理 API 令牌（`adminToken`）**：自动化脚本或外部集成可在请求头传递 `Authorization: Bearer rlm_<token>`（`rlm_` 前缀加 32 字节密码学随机无填充 base64url）。只要请求携带 `Authorization` 头即严格走令牌鉴权路径，**绝不回退到 Cookie**；令牌鉴权不依赖 Cookie，故免除浏览器 CSRF 同源 `Origin` 校验。数据库仅持久化存储 SHA-256 摘要，完整原文仅在 `POST /admin-tokens` 返回 `201` 时交付一次且不可回读；服务重启后保持有效，直至到期、显式吊销/删除或所属管理账号被停用。
- **令牌作用域矩阵与永久红线**：令牌创建时显式选择正交枚举 `read`、`config:write` 的非空子集。有效令牌访问未获授权或禁止接口返回 `403 forbidden`；无效、过期或已吊销令牌返回 `401 authentication_required`：
  - `GET /status` 与 `GET /admin-tokens/current`：任意有效令牌均可调用（用于连通性与作用域自检；其中 `GET /admin-tokens/current` 仅允许有效令牌调用，密码会话调用返回 `403 forbidden`）。
  - `read`：允许读取配置列表/详情（`/upstreams`、`/credentials`、`/request-profiles`、`/gateway-keys`、`/proxies`、`/models`、`/policies`、`/catalog`、资格/目录状态查询）、发布与运行态（`/publication`、`/runtime/health`、`/runtime/in-flight*`）、系统只读视图（`GET /system/settings`、`GET /system/overview`）、观测与诊断（`GET /observations*`）以及只读无出网预览（`POST /upstream-models/filter-preview`、`POST /labels/rename-preview`）。
  - `config:write`：允许维护业务配置与运行态运维（`/upstreams*`、`/credentials*` 除 `/secret`、`/upstream-access`、`/minimal-access`、`/request-profiles*`、`/gateway-keys*` 除 `/secret`、`/proxies*` 除 `/secret`、`/models*`、`/labels/rename`、`/catalog/refresh`、`/upstream-models/preview`、`/runtime/cooldowns/clear`）。
  - **永久禁止（仅密码会话）**：`GET /credentials/{id}/secret`、`GET /gateway-keys/{id}/secret`、`GET /proxies/{id}/secret`；`/policies` 写操作（`POST`/`PATCH`/`DELETE`）；`/accounts*`；`/session*`；`/admin-tokens` 列表/创建/吊销/删除；`POST /observations/clear`；`PATCH /system/settings`、`POST /system/maintenance/cleanup`、`POST /runtime/log-level`。
- **响应边界二次核验（`DeliverAdmin`）**：受保护管理接口在缓冲成功响应后、向客户端写出状态码与正文之前，须在数据库事务锁下复核当前会话或令牌及所属账号仍有效；若请求执行期间遭遇改密、`admin recover`、账号停用或令牌吊销，响应边界立即拒绝交付并返回 `401 authentication_required`。
- **`GET /status` 双态鉴权与发布语义**：未认证时仅返回可核实的初始化状态（`initialization`），不返回发布状态；有效密码会话或任意有效管理令牌认证后同时返回 `publication`（`"not_configured"` | `"ready"` | `"pending"` | `"unavailable"`）。`not_configured` 表示已初始化数据库中没有保存的请求配置；存在请求配置时，有活动配置返回 `ready`，已有发布记录但无活动配置返回 `pending`，无发布记录返回 `unavailable`。`ready` 与 `pending` 仅表示本地发布状态，上游可达性需独立核实。数据库状态无法核实时返回服务错误（`503 unavailable` / `incompatible_database`）。

### RFC 9457 错误契约、认证门控 `404`/`405` 与提交语义

- **RFC 9457 Problem Details（`application/problem+json`）**：所有管理错误响应均以 `Content-Type: application/problem+json` 返回平铺的 `Problem` JSON 对象（Schema 见 `api/openapi.json` 的 `Problem` 与 `ProblemDetails`）：
  - 标准字段：`type`（当前固定 `"about:blank"`）、`title`（标准 HTTP 状态短语）、`status`（HTTP 状态码整数）、`detail`（人类可读错误说明）。
  - 扩展字段：必填 `code`；按需附带 `field?`（逻辑字段路径）、`line?` / `column?`（从 1 起计的 Starlark 策略源码位置）及 `details?`（如 `gateway_key_ids`、`upstream_ids`、`credential_ids`、`request_profile_ids`、`reason`、`env`、`kind`、`upstream_status`）。
  - `code` 完整枚举（12 项）：`invalid_input`（400，含校验失败、JSON 语法/未知字段/Media-Type/体积超限归并）、`authentication_required`（401）、`forbidden`（403）、`not_found`（404）、`method_not_allowed`（405）、`conflict`（409）、`edit_baseline`（409）、`commit_unknown`（409）、`catalog_fetch_failed`（502 / 504 / 408）、`incompatible_database`（503）、`unavailable`（503）、`internal_error`（500）。
- **认证门控的 `404` / `405` 语义**：未知路径与不允许的 HTTP 方法不得向未认证或令牌调用方泄露路由存在性或 `Allow` 头。携带有效 Bearer 令牌请求未匹配或方法不匹配的路由始终默认拒绝返回 `403 forbidden`（不附 `Allow`）；未认证或会话过期（通过同源 `Origin` 校验后）返回 `401 authentication_required`（不附 `Allow`）；**仅已认证的密码会话**在路径存在但方法不允许时返回 `405 method_not_allowed` 并附带 `Allow` 响应头，路径不存在时返回 `404 not_found`。
- **`commit_unknown` 禁止盲目重试**：`409 commit_unknown` 表示数据库提交边界结果未知、不能判断是否已持久写入；客户端应先读取当前状态供人工核实，**严禁对创建类请求自动重发**。
- **变更结果与字段级乐观并发（CAS `marks`）**：
  - 创建/更新/删除统一返回 `result: {persistence: "saved", application: "applied" | "pending" | "failed" | "not_applicable"}`（创建另含 `id`，组合创建各自返回编号）。明确未保存与提交未知采用不同错误。`application` 表示本次已知应用状态，`failed` 可在自动准备恢复后转为 `applied`，当前态以列表/详情和 `GET /publication` 为准。
  - `GET /<resource>/{id}` 返回 `{item, marks}`（`marks` 为按逻辑字段组织的不透明内容标记，包含尚未配置的连接或认证字段标记，具体键结构见 `api/openapi.json`）。`PATCH /<resource>/{id}` 仅提交本次变动字段，每项为 `{baseline, value}`，省略表示不修改；支持清除的可选标量字段传 `value: null` 清除（特例：`connections.<family>.base_url` 传 `""` 恢复继承、传 `null` 移除整条连接；`policy_bindings` 等数组传 `[]` 清空、传 `null` 返回 `400 invalid_input`）。基线不匹配或运行期失效返回 `409 edit_baseline`，须重新读取详情后再提交。

## 配置维护

配置维护端点分组包括 `/upstreams*`、`/proxies*`、`/credentials*`、`/request-profiles*`、`/gateway-keys*`、`/minimal-access`、`/upstream-access`、`/labels/rename-preview` 与 `/labels/rename`。完整路径、请求/响应字段及 `marks` 结构见 `api/openapi.json`，以下为必须共同遵守的领域与行为契约：

### 敏感材料保密、掩码与删除引用冲突

- **凭据与网关 Key**：普通列表/详情永不回显明文材料。凭据返回 `material_set: true`、只读截断指纹 `material_fingerprint`（`sha256:<原材料 UTF-8 SHA-256 前 8 字节 16 位小写十六进制>`，供外部脚本/插件无明文精确查重）及可选安全首尾掩码 `material_hint`（Unicode 字符数 `<12` 省略；`12–19` 留首 2 尾 2；`20–27` 留首 4 尾 4；`>=28` 留首 6 尾 4，中间以 `...` 连接）。网关 Key 仅在 `POST /gateway-keys` / `POST /minimal-access` 创建响应中附带 `material`，普通 GET 仅返回按同一规则计算的 `material_hint`。
- **出站代理**：普通 GET 仅返回 `password_set` 不回显口令；`DELETE /proxies/{id}` 遇到仍有上游引用（含停用项）时返回 `409 conflict`，`details.upstream_ids` 包含引用上游编号。
- **请求配置**：`DELETE /request-profiles/{id}` 遇到仍有 Gateway Key 引用时返回 `409 conflict`，`details.gateway_key_ids` 包含引用 Key 编号。
- **明文读取红线**：`GET /credentials/{id}/secret`、`GET /gateway-keys/{id}/secret` 与 `GET /proxies/{id}/secret` 仅限密码会话调用。

### 原生协议矩阵（3 族、15 类操作、20 条固定 `POST` 入口）

接口族取值为 `openai`、`anthropic`、`gemini`（共 3 族、15 类操作、20 条固定 `POST` 入口；不纳入 `multipart/form-data` 上传端点与清单外操作）。端点 key 使用 `版本/operation`：

- `openai`（`v1`）：`v1/responses`（`POST /v1/responses`）、`v1/responses_compact`（`POST /v1/responses/compact`）、`v1/responses_input_tokens`（`POST /v1/responses/input_tokens`）、`v1/chat_completions`（`POST /v1/chat/completions`）、`v1/embeddings`（`POST /v1/embeddings`）、`v1/images_generations`（`POST /v1/images/generations`）、`v1/audio_speech`（`POST /v1/audio/speech`）、`v1/moderations`（`POST /v1/moderations`）。同一上游下 `openai` 共享接口连接 Base URL、凭据认证方式与凭据模型名单，各操作按需勾选启用。
- `anthropic`（`v1`）：`v1/messages`（`POST /v1/messages`）、`v1/count_tokens`（`POST /v1/messages/count_tokens`）。
- `gemini`（`v1` 与 `v1beta` 独立匹配，互不回退）：`v1/generate`、`v1/stream_generate_content`、`v1/count_tokens`、`v1/embed_content`、`v1/batch_embed_contents`，以及对应 `v1beta/*` 端点（分别对应 `POST /v1[beta]/models/{model}:generateContent`、`:streamGenerateContent?alt=sse`、`:countTokens`、`:embedContent`、`:batchEmbedContents`）。

### 连接继承、凭据认证继承与出站代理约束

- **`default_base_url` 继承与移除**：`default_base_url` 是可选公共默认地址。创建时 `connections` 中列出的接口为已配置接口，`base_url` 非空表示显式覆盖，空字符串或省略表示继承默认地址；已保存连接回读用空字符串 `""` 表示继承，不存在连接项的接口保持未配置。`effective_connections` 按接口返回 `{base_url, inherited, urls}`，Gemini 路径保留 `{model}` 占位。`PATCH /upstreams/{id}` 时，将 `connections.<family>.base_url.value` 设为 `""` 恢复继承，设为 `null` 移除连接并须同次清除其 `default_authentication` 及剩余端点；`default_authentication.value: null` 清除默认认证；将 `default_base_url.value` 设为 `null` 清空默认地址时，同次保存须为仍配置的继承接口补齐覆盖或移除连接。
- **凭据 `inherit` 认证非阻断保存与 `/minimal-access` 例外**：凭据的 `authentication[interface]` 键缺省或 PATCH 提交 `null` 表示未绑定；绑定时支持 `{mode: "inherit"}`、`{mode: "bearer"}` 或 `{mode: "header", header_name, prefix}`，其字段标记 `marks.authentication[interface]` 仅覆盖凭据自身声明源值（不含上游默认认证解析结果）。上游未配置该接口/默认认证，或后续清空/移除默认认证或改为 `bearer` 导致含空格材料不兼容时，均不阻断保存；此时只读 `effective_authentication[interface]` 返回 `resolved: false` 与对应 `issue`（`missing_upstream_connection`、`missing_upstream_default` 或 `invalid_bearer_material`），运行时排除该接口且绝不降级无认证。`POST /minimal-access` 例外：仍要求至少一个接口同时具备非空端点与有效可解析认证。
- **出站代理校验与直连隔离**：代理 `url` 仅支持 `http`、`https` 与 `socks5` 协议（`socks5` 由代理端解析目标域名），须包含非空主机名与合法端口（`1–65535`，省略时沿用协议默认端口），禁止内嵌 `userinfo`、路径、查询串与片段。可选认证通过独立 `username` 与 `password` 维护（`null` 清除，不可传空字符串）；`socks5` 认证须在有效 `username` 下配置 `password` 且字节长度均不超过 `255`；`http`/`https` 用户名不可含 `:`。上游新建（含 `/upstream-access` 与 `/minimal-access`）及编辑提交非空 `proxy_id` 时在同事务校验代理存在，不存在或格式错误返回 `400 invalid_input`；上游直连模式（`proxy_id: null`）显式忽略部署环境变量 `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`，代理故障绝不回退直连。

### 组合创建、资格查询、直通模式与状态操作

- **原子回滚与字段前缀**：`/upstream-access` 创建后按整组实际相关的请求配置报告采用结果（无相关请求配置时为 `not_applicable`），凭据编号按输入顺序返回。任一对象失败时整组不写入，组合校验错误的 `field` 为 `upstream`、零起始的 `credentials.N` 或带子路径的字段（如 `upstream.policy_bindings.0.policy_id`、`credentials.1.policy_bindings`）。`/minimal-access` 与 `POST /credentials/{id}/replace` 的挂接校验错误分别使用 `upstream.` / `credential.` 前缀。
- **`qualifications` 未知态容忍**：组合创建的 `qualifications` 以凭据编号为键，无凭据时为空对象 `{}`。每项资格与 `GET /credentials/{id}/qualification` 同形，`state` 为 `known` 或 `unknown`，`gaps` 的 `kind` 为 `endpoint` 或 `authentication`（`kind: "authentication"` 时可选 `reason`: `unbound` | `missing_upstream_default` | `invalid_bearer_material`）。资格未知时，创建仍交付已核实的保存和采用结果。
- **`native_passthrough_mode` 与公开模型优先**：控制未登记模型的原生直通模式（创建时省略默认 `"disabled"`；非法取值返回 `400 invalid_input`，`field` 为 `"native_passthrough_mode"`）：
  - `"disabled"`（默认）：关闭未登记模型直通，仅允许已登记公开模型。
  - `"credential_models"`：仅凭据已采纳名单直通——未登记模型按协议解码后原字符串区分大小写完整精确匹配各合法目标凭据在对应原生接口族的已采纳名单（手工 `M` ∪ 筛选后的 `D`），仅命中的目标参与统一选路，无人包含返回 `503 no_target`；目标准备策略改写 `wire_model` 后仍须存在于所选凭据对应接口族的已采纳名单中，否则返回 `400 policy_failure`。
  - `"any"`：任意模型直通——不检查凭据模型名单（名单为空或未配置均不限制），直接将当前请求配置下所有满足目标筛选、原生接口/端点与认证准入的合法目标纳入候选并按统一选路策略选择；目标准备策略允许改写为非空原始模型。
  - **公开模型严格优先**：已登记公开模型始终优先且仅走公开模型映射规则，零命中返回 `503 no_target`，无论 `native_passthrough_mode` 为何值均不回退直通。`routing.allow_model_independent`（不适用于 Gemini）为独立原生分支，与 `native_passthrough_mode` 解耦。
- **凭据替换、标签改名与启停限制**：
  - `POST /credentials/{id}/replace` 原子新建同上游凭据并替换明确选择的引用；引用由 `GET /request-profiles` 定位，并提交对应请求配置详情的 `marks.conditions[id].objects` 作为 `objects_baseline`。
  - `POST /labels/rename-preview` 支持 `dimension: "upstream" | "credential" | "both"`；`POST /labels/rename` 凭预览返回的 `scope_baseline` 在单事务内按预览范围原子改名。
  - `POST /gateway-keys/{id}/state`、`POST /credentials/{id}/state` 与 `POST /upstreams/{id}/state` 必须提交详情 `marks.enabled` 作为 `baseline`（省略拒绝，内容失配或运行期失效返回 `409 edit_baseline`）；仅停用时允许设置 `abort`；返回中的 `restriction.installed` 表示当前限制状态已有本地证据。

## 账号、发布、模型、策略与观测

本节对应 `/accounts*`、`/session/password`、`/admin-tokens*`、`/publication`、`/models*`、`/policies*`、`/catalog*`、`/upstream-models/*`、`/credentials/{id}/(catalog-models|catalog-status|refresh-models)`、`/runtime/*`、`/system/*` 与 `/observations*` 端点分组。完整路径、查询参数与请求/响应 Schema 见 `api/openapi.json`，以下为必须遵守的跨对象、运行态、Starlark 与数据面契约：

### 账号、令牌联动与 `policy_bindings` 契约

- **账号与改密联动**：`POST /accounts/{id}/state` 停用失败（如最后一个活跃管理员）可返回 `409 conflict`；停用成功在同一事务内同步吊销目标账号名下全部有效管理 API 令牌，且后续重新启用不复活旧令牌。`POST /session/password` 成功后当前及其他旧密码会话全部失效；`revoke_tokens` 默认 `false`，显式传 `true` 时同事务吊销当前账号名下全部有效管理 API 令牌。`POST /admin-tokens/{id}/revoke` 不可逆地设置 `revoked_at`（已吊销时幂等成功）；`DELETE /admin-tokens/{id}` 永久删除记录（有效令牌同步立即失效）；目标不存在返回 `404 not_found`。
- **策略删除冲突**：`DELETE /policies/{id}` 仅删除未引用的源码；仍有引用（含停用项）时返回 `409 conflict`，`details` 包含 `upstream_ids`、`credential_ids`、`request_profile_ids`。
- **`policy_bindings` 挂接契约**：请求配置、上游与凭据统一使用有序数组 `policy_bindings` 维护策略挂接（最多 8 项，无挂接时回读为空数组 `[]`），每项为 `{policy_id, enabled, recovery_memory}`。创建省略取空，PATCH 省略不修改，提交空数组 `[]` 清空，提交 `null` 返回 `400 invalid_input`。列表作为单一字段按完整顺序与各项字段计算 `marks.policy_bindings` 基线。校验失败返回 `400 invalid_input` 并附 `field`：超限为 `policy_bindings`，单项 `policy_id` 格式错误、不存在、不可编译（附 `line`/`column`）或同列表重复（含停用项）为 `policy_bindings.<i>.policy_id`。`GET /policies/{id}` 的 `references` 列出全部已保存引用（按 `owner_kind`、`owner_id`、`position` 排序，`owner_kind` 取 `request_profile`、`upstream` 或 `credential`，`position` 从 1 起计，`runtime_active` 表示该引用当前是否已进入运行采用）。

### 路由调度、并发等待、重试、保活、超时与模型列表

- **软粘性、按需覆写与权重/优先级**：`routing.soft_affinity` 显式启用客户会话软粘性，默认关闭；设置 `session_sources` 只声明来源，不开启软粘性，也不改变独立的 `track_responses`。`selection` 取 `weighted` 或 `priority`，省略时缺少内置多目标选择声明。`upstream_weights`、`upstream_priorities`、`credential_weights` 与 `credential_priorities` 为**请求配置按需覆盖**：仅当对象 ID 显式出现在映射中时覆写该对象的默认权重或优先级（包含显式覆写优先级为 `0`），未出现的对象自动继承其自身默认值；权重取值 `1–1,000,000`，优先级为非负整数（高值优先）。上游 `runtime_settings` 与凭据自身 `concurrency_limit`/`weight`/`priority` 中，`concurrency_limit` 与 `cooldown_ms` 为 `0` 或省略表示关闭限制，`weight` 为 `0` 或省略时运行时按 `1` 处理，`priority` 默认 `0`。
- **有界并发等待（`capacity_wait_*`）**：受进程内保守全局排队上限（`4096`）兜底保护：
  - `capacity_wait_mode`：
    - `"reject"`（默认；规范化回读 JSON 中省略，同时清空并省略 `capacity_wait_timeout_ms` 与 `capacity_wait_max_queue`）：不排队；高优先级满额时立即溢流至同层或较低优先级的可用候选，全部不可用时返回 `503 no_target`。
    - `"wait_when_exhausted"`：优先立即路由至任意当前可用的合法候选（含较低优先级）；仅当固定候选集全部不可用且至少存在一个仅因 `concurrency_limit` 满额受阻的非故障合法候选时，进入单配置 FIFO 有界队列等待任一合法目标释放槽位。
    - `"wait_highest_priority"`：在 `selection: "priority"` 下，当排除停用、撤销、被动冷却与运行态自动隔离后的当前最高生效优先层全员并发满额时，先进入 FIFO 有界队列仅等待该最高优先层释放槽位，最长等待 `capacity_wait_timeout_ms`；超时仍无高优空槽时立即执行单次非等待溢流尝试发往当前可用的较低优先层，仍无可用目标则以 `429 capacity_wait_timeout` 失败（绝不叠加二次等待）。在非 `priority` 政策或不存在较低优先层时等效于全满单次等待。
  - `capacity_wait_timeout_ms`（`1–300000` ms）与 `capacity_wait_max_queue`（`1–1000`）在启用等待时必填；非法模式、越界或缺失均返回 `400 invalid_input`（`field` 对应 `routing.capacity_wait_*`）。
  - **运行态与数据面行为**：仅作用于**首次发送准入**（后续故障转移/重试 attempt 与 Starlark 策略显式延迟均不排队，也不与单请求 60 秒累计纯退避等待上限叠乘）；仅等待并发满额（`concurrency_limit`），绝不等待停用、撤销、被动冷却或自动隔离目标，若排队期间所等候集合全部转为非满额阻挡则立即唤醒退出（返回 `503 no_target`，或在 `wait_highest_priority` 下存在可用健康低优先层时立即溢流）；采用基于槽位释放的事件驱动 FIFO 唤醒（无轮询），唤醒后在整请求固定快照内重核认证、限制、冷却/隔离、容量、软粘性与 Responses 硬引用再原子占槽（最后槽位争抢未得时自动重核剩余可用候选）；客户端取消与请求总截止时间优先于等待超时（立即退队、不记 attempt、不触发冷却）；`sse_keepalive_precommit` 仅在首次并发准入通过后启动，保持 `429` 拒绝语义干净。触发单配置队列上限或进程全局上限（`4096`）时数据面返回 `429 Too Many Requests`（`code: "capacity_queue_full"`），等待超时返回 `429 Too Many Requests`（`code: "capacity_wait_timeout"`），与 `503 no_target` 区分。
- **重试与故障转移**：
  - `routing.max_attempts` 为单次请求总尝试数（含首次，范围 `1–32`，缺省 `3`）；后续尝试需开启 `allow_retries`。内置故障转移/重试与脚本显式继续动作默认允许原样重放当前未修改业务正文；**单次请求累计纯等待硬上限为 60 秒**（不含上游通信与响应耗时）。
  - 默认策略按 `failover_statuses`（HTTP `400–599`）、`failover_transport_errors`（`connect`、`write`、`timeout`、`response`、`other`）或 `failover_stream_errors`（`rate_limit_exceeded`、`server_error`，默认空）匹配。
  - 默认策略与分流规则中，列入 HTTP 状态码或流错误码即允许重发，可能产生额外费用。传输失败时，确认未发送的请求可重发，已发送或发送结果未知的请求须命中 `failover_duplicate_transport_errors`。Starlark 主动申请重发可能已送达的请求须开启 `allow_possible_duplicate`。两项许可默认关闭。
  - 默认兜底策略采用统一四态 `retry_mode`（默认 `failover_only`）：`failover_only`（仅 0ms 切换其他未尝试可用候选）、`failover_first`（先 0ms 切换其他候选，无可用候选再同渠道延迟重试）、`same_target_first`（先同渠道延迟重试至单候选上限，再 0ms 切换其他候选）或 `same_target_only`（仅同渠道延迟重试，绝不切换其他候选）。允许同渠道重试时，`same_target_max_attempts`（`1–32`，`0` 或省略跟随 `max_attempts`）与 `same_target_retry_delay_ms`（`0–30000` ms，默认 `0`）生效；`retry_mode` 为 `failover_only` 或省略时落库省略这三项，越界或非法取值仍返回 `400 invalid_input`。
  - **冷却/挂起预检跳过**：内置同渠道延迟重试在安排等待前，先检查目标、凭据与上游三粒度的运行态自动隔离（挂起）状态及剩余有效冷却时长；若目标已挂起或剩余冷却时长严格大于生效的 `same_target_retry_delay_ms`，则直接跳过本次内置同渠道重试而不等待（`same_target_first` 立即切换其余可用候选；否则停止并透传未提交的上游响应，不空等返回 `503 continuation_unavailable`）。
  - **`routing.retry_rules`** 最多 16 条。每次尝试按顺序采用首条命中的规则，均未命中时使用默认策略。每条规则必填 `mode`，并至少填写 `statuses`、`transport_errors`、`stream_errors` 中的一项，取值范围同默认策略，任一条件匹配即命中。命中后若无重发许可，立即停止。`failover_only` 禁止填写同渠道参数。其他模式下，`same_target_retry_delay_ms` 省略时继承顶层间隔，显式填 `0` 则覆盖继承值。
  - **Responses 流错误重试** 仅适用于 `openai/responses` 的 HTTP `2xx`、`text/event-stream` 响应，`Content-Encoding` 须为空或 `identity`。
    - 按原始事件的 JSON `type` 读取 `response.failed` 的 `response.error.code` 或 `error` 的顶层 `code`。若有 SSE 事件名，须与 `type` 一致。相关对象含重复键时不匹配。
    - 业务响应提交前可暂存无输出、无错误的 `response.created`、`response.queued`、`response.in_progress` 以及 SSE 注释与控制字段。预读上限为 `256 KiB`，最长等待 `5` 秒。出现输出、未知事件或达到上限时，结束预读并继续转发。Starlark 的显式决定、异常和冲突优先于内置重试。
    - 同渠道重试要求生效的 `same_target_retry_delay_ms` 大于 `0`。为 `0` 时跳过同渠道重试，仍可按模式切换候选。流错误保留原始 HTTP 状态和统计分类。
- **SSE 保活与预提交**：
  - `routing.sse_keepalive_interval_sec`（`0–300` 秒，`0` 或省略关闭）：上游返回未压缩（无 `Content-Encoding` 或 `identity`）的 `text/event-stream` 且响应已提交时，在 SSE 帧边界空闲达到设定间隔写入 `: keep-alive\n\n` 并立即刷新；不影响重试边界、观测报告与 TTFT 统计。
  - `routing.sse_keepalive_precommit`（默认 `false`，仅在 `sse_keepalive_interval_sec > 0` 时保留）与 `routing.sse_keepalive_precommit_delay_sec`（`0–600` 秒，`0` 或省略沿用 `sse_keepalive_interval_sec`，仅在开启预提交且间隔 `> 0` 时保留，非法取值仍返回 `400 invalid_input`）：仅对确认的流式请求（Gemini `streamGenerateContent?alt=sse`、`openai/responses` / `openai/chat_completions` / `openai/images_generations` / `anthropic/messages` 请求体顶层 `"stream": true`，以及 `openai/audio_speech` 请求体顶层 `"stream_format": "sse"`）生效，且仅在首次并发容量准入通过后才启动计时与预提交。按整请求累计等待上游响应头（跨换源/重试不重置）达到阈值仍未提交时，网关提前向客户端写入 `200 text/event-stream` 并立即发送首帧 `: keep-alive\n\n`，此后按 `sse_keepalive_interval_sec` 周期保活，且出站请求将 `Accept-Encoding` 设为 `identity`（若上游仍返回 `gzip` 则解压续接）。在写出首个上游业务事件前仍允许按既有规则换源/重试；但一旦触发预提交，将放弃上游响应头透传，全部尝试失败或最终上游返回非 `2xx`/非 SSE 时改为输出对应协议的 SSE 错误帧并关闭流（不伪造成功尾标，观测不记为正常 `committed`）。
- **单次 attempt 三项超时保护**（单位秒，范围 `0–3600`，`0` 或省略关闭，非法取值返回 `400 invalid_input`）：
  - `routing.stream_first_byte_timeout_sec`：仅对上述确认流式请求生效，限制从发起到收到上游响应头的等待时间（若上游返回 `2xx` SSE，则延至收到首个非空响应体原始字节）。超时按 `timeout` 传输失败处理（触发上游 `cooldown_transport_failure` 并可按规则换源/重试）；不再重试时返回 `504`（`code: "upstream_timeout"`；预提交模式改发对应协议 SSE 错误帧）。
  - `routing.stream_idle_timeout_sec`：仅对进入读取阶段的 SSE 响应生效，限制两次从上游读取数据的最大静默间隔（仅计阻塞读上游耗时，不被网关发送的 `: keep-alive` 重置，也不因慢客户端写背压误触发）。超时立即中断上游释放并发占用、不透明重试、记录 `incomplete`/`partial` 与 `transport_error: "timeout"` 并触发上游 `cooldown_transport_failure`。
  - `routing.non_stream_timeout_sec`：对非流式请求（含其余全部非流式操作及返回二进制音频流的 `openai/audio_speech`）生效，限制单次 attempt 从发起到响应读取完成的总时间。响应头前超时按 `timeout` 参与冷却与获准重试（无重试返回 `504 upstream_timeout`）；响应头到达后读正文超时中断传输、释放并发占用、记录 `incomplete`/`timeout` 并触发 `cooldown_transport_failure`（未向客户端提交时返回 `504 upstream_timeout`）。客户端取消与管理强中止优先级高于网关配置超时，绝不归类为 `timeout`。
- **`routing.model_list_mode`（数据面模型发现暴露策略）**：控制 `GET /v1/models`、`GET /v1/models/{model}`、`GET /v1beta/models`、`GET /v1beta/models/{model}` 的暴露语义：`disabled`（认证并取得活动配置后返回 `404`）、`public_only`（仅返回当前接口族与版本下至少存在 1 个合法目标候选的已登记公开模型）与 `public_and_passthrough_models`（默认值；包含上述可访问公开模型，当 `native_passthrough_mode` 为 `credential_models` 或 `any` 时合并当前接口族与版本下合法目标凭据已采纳名单中的原始模型 ID 并去重，且与任一已登记公开模型重名的原始 ID 不得补入；在 `credential_models` 下列表与可调用直通集合严格一致，在 `any` 下列表仅表达可发现名单，不限制调用未列出的原始 ID）。

### 模型目录、快照留存与失败错误分类

- **Models.dev 目录（`/catalog`、`/catalog/refresh`）**：首次拉取前返回空列表。数据库已记录版本但缺少可用索引且对应文件无法读取或核验时返回空列表与 `unavailable: true`（省略 `fetched_at`），已采纳跟随范围保留；调用 `POST /catalog/refresh`（可选空正文）成功刷新可恢复索引。按 `base_id` 查询时，`matches` 按各凭据当前有效名单精确对照（无匹配不禁止手工采纳，也不代表全部运行资格或实时可调用）；基准暂缺时 `base_found: false`，已保存关联与规则保持，采纳仍需人工提交精确规则（`mode: "exact", ignore_case: false`）。
- **凭据 `model_access` 筛选与自动更新** 目录筛选支持省略（无目录贡献）、`{mode: "all"}`（完整快照全部 ID）、`{mode: "selected", selected: [...]}`（与完整快照交集，暂缺 ID 保留在声明中）与 `{mode: "regex", include?, exclude?}`（先留 `include` 再删 `exclude`，Go 正则默认区分大小写局部搜索，`(?i)` 可忽略大小写，无效表达式返回 `400 invalid_input`）。最终已采纳名单先从筛选结果扣除 `catalog_exclude`，再与手工 `models` 取并集（手工填写的 ID 始终保留）。
  - 开启 `auto_update` 须保存明确的 `catalog_filter`。同次保存采用的完整预览算作首轮结果，否则后台安排首轮获取。关闭自动更新会保留最近完整快照及其贡献。服务启动时也为已开启自动更新的有效接口安排首轮获取。
  - 周期由系统设置 `catalog.upstream_refresh_interval_sec`（`GET`/`PATCH /system/settings` 的 `catalog` 分组）控制，默认 `3600` 秒，范围 `300–604800` 秒。保存回复独立于后台获取结果。
- **显式刷新、预览与快照一致性**：
  - `POST /credentials/{id}/refresh-models` 默认只读返回完整候选供手工勾选；传 `adopt_catalog: true` 要求已有保存的 `catalog_filter`，完整成功后替换快照并重发布，失败或结果不完整时保留最近完整快照。
  - `POST /upstream-models/preview` 使用当前草稿获取完整目录，成功返回 `models`（可为空数组）及 `preview_token`，不写入配置或持久快照。新建时提供 `material`。编辑已有凭据时传 `credential_id`，省略 `material` 时服务端复用原材料，轮换时传新值。两种情况均提供具体有效的 `authentication`、`native_interface` 和 `base_url`。
  - `proxy_id` 省略或 `null` 表示直连并忽略进程代理环境变量，指定代理时使用其已保存的认证材料。传 `credential_id` 时，凭据和所属上游须已启用，地址和代理编号须匹配该上游当前接口的有效地址与出口。响应不回显凭据材料或代理密码。
  - `POST /credentials` 和 `PATCH /credentials/{id}` 的请求体可带 `"catalog_previews":{"openai":"<preview_token>"}`。组合接入、最小接入及新建并替换时放在对应凭据对象内。每个指定接口须绑定认证并设置 `catalog_filter`。在同一事务内核对预览和保存后的实际列举来源，按接口替换完整快照并应用最终筛选。未指定的接口保留原快照。随保存采用的预览可直接满足首次自动更新，无需二次请求。
  - 预览标识限定在原管理身份、目标凭据和接口，最多有效 30 分钟。新建时仅适用于来源一致的新凭据。对已有凭据，同一管理身份在同一接口开始新一轮列举后，旧预览立即失效，即使新一轮失败或取消也不会恢复。服务重启、缓存淘汰、已保存目录变化或来源不符也可使标识失效。提交失效标识会返回 `409 conflict`、`details.reason: "catalog_changed"` 和对应的 `field`，整次提交回滚。客户端可重新预览或移除失效标识后提交。
  - `GET /credentials/{id}/catalog-models` 完整空名单返回 `state: "available"`、`total: 0` 与 `snapshot_id`；`absent` 时省略 `total` 和 `snapshot_id`；`refresh` 状态独立于已存快照。
  - `POST /upstream-models/filter-preview` 的 `models`、`credential_id`、`preview_token` 三者互斥。使用预览标识可核算完整预览，无需回传名单。自报 `models` 仅供计算，受 `2 MiB` 请求上限约束，`[]` 表示完整空名单。仅 `credential_id` 可附带 `snapshot_id` 固定已存快照，内容已变返回 `409 conflict`。来源尚无完整快照时仅返回 `{"state": "absent"}`。
  - `GET /credentials/{id}/catalog-status` 与 `catalog-models` 中的 `refresh` 按凭据和原生接口返回相同结构。`state` 表示本进程对当前来源的最近一次已知结果（`unknown`、`current` 或 `refresh_failed`）。可选的 `activity` 表示自动更新排队中（`queued`）或正在刷新并采纳目录（`refreshing`），空闲时省略。只读预览不计入刷新。刷新期间保留上次结果，失败保留已有完整名单和最近成功时间。重启后无运行期证据时返回 `unknown`。
  - 编辑凭据时仍按整个 `model_access` 校验保存基线。刷新结果按接口核验，单独修改其他接口的模型声明不会使当前接口的在途结果过期。修改本接口的声明或获取来源后，过时的刷新结果不能覆盖已保存目录。
- **`catalog_fetch_failed` 错误分类**：`/catalog/refresh`、`/credentials/{id}/refresh-models` 与 `/upstream-models/preview` 的出站目录获取失败返回 `code: "catalog_fetch_failed"`（仅携带可公开失败类别与状态码；采纳回复丢失时通过已保存目录和发布状态核实）：

| `details.kind` | HTTP | 含义 |
| --- | --- | --- |
| `upstream_http_status` | 502 | 上游返回非 200，`details.upstream_status` 保存其数字状态（上游 401/403/404 也使用此格式） |
| `upstream_unreachable` | 502 | 请求上游失败（如连接失败） |
| `timeout` | 504 | 目录请求或正文读取超时（出站分页共享同一截止时间，并受更早请求截止约束） |
| `invalid_response` | 502 | 响应格式无效或目录不完整 |
| `response_too_large` | 502 | 达到响应字节数、模型数、分页或游标上限 |
| `canceled` | 408 | 出站获取被取消且仍可交付错误响应 |

- **目录入口本地校验（`400 invalid_input`）**：下表校验失败随错误返回 `field` 与 `details.reason`（`<interface>` 为所选原生接口）：

| `details.reason` | `field` |
| --- | --- |
| `invalid_native_interface` | `native_interface` |
| `invalid_base_url` | `base_url`、`default_base_url` 或 `connections.<interface>.base_url` |
| `invalid_catalog_path` | `catalog_path` 或 `model_access.<interface>.catalog_path` |
| `invalid_catalog_header`、`invalid_catalog_query` | `catalog_headers`、`catalog_query` 或具体的 `.<从 0 开始的下标>.name` / `.value`。凭据配置带 `model_access.<interface>.` 前缀，组合新建再带 `credentials.<下标>.` 前缀 |
| `invalid_proxy_id`、`proxy_not_found` | `proxy_id` |
| `invalid_authentication`、`invalid_material` | `authentication`、`material` |
| `missing_connection`、`missing_authentication` | `connections.<interface>`、`authentication.<interface>` 或 `connections.<interface>.default_authentication` |
| `upstream_disabled`、`credential_disabled` | `upstream.enabled`、`enabled` |
| `missing_catalog_filter` | `model_access.<interface>.catalog_filter` |

### 获取上游模型列表时的静态参数

凭据的 `model_access.<interface>` 和 `POST /upstream-models/preview` 请求体在 `catalog_path` 同级接受两组可选参数。例如某个上游使用租户头和版本参数时，模型配置可写为

```json
{
  "model_access": {
    "openai": {
      "catalog_headers": [{ "name": "X-Tenant-ID", "value": "tenant-example" }],
      "catalog_query": [{ "name": "api-version", "value": "2024-10-21" }],
      "catalog_filter": { "mode": "all" }
    }
  }
}
```

每组最多 32 项。名称为 1–128 字节，值为 1–4096 个 UTF-8 字节，禁止控制字符和全空白值。参数均按普通配置保存和回读，具有 `read` 权限的管理 API 令牌也能读取。密钥只填入凭据材料。参数不执行模板或脚本。

| 字段 | 名称和值 | 保护范围 |
| --- | --- | --- |
| `catalog_headers` | HTTP 请求头名称，忽略大小写判重。值不能带首尾空白 | 禁止有效认证头、常用密钥头、Cookie、Host、传输控制、转发来源、范围与缓存条件头，以及固定的 `Accept` 和 `Anthropic-Version` 等 |
| `catalog_query` | 名称支持 ASCII 字母、数字、点、下划线、波浪号、连字符和成对的方括号后缀。区分大小写判重。值由服务端编码 | 忽略大小写拒绝认证和分页参数，包括 `key`、`api_key`、`access_token`、`after_id`、`before_id`、`pageToken`、`pageSize`、`limit` 等，另保留 `alt` |

手动获取和自动更新只使用已保存的参数，每页保持一致。修改参数后，旧来源的在途结果不能覆盖当前名单，最近完整快照保留至下一次成功采纳。若后续修改上游默认认证造成同名冲突，获取在发出请求前失败。附加参数不传给正常模型调用、本地模型发现或 Models.dev。

### 诊断文本通道、动态分层、会话来源与 Responses 共享范围

- **诊断文本开关与预算**：`routing.save_policy_error_text`（默认 `false`）显式开启可取得策略错误文本采集与持久化；`routing.save_upstream_error_text`（默认 `false`）显式开启有界上游错误文本采集与持久化，涵盖已缓冲的非流式非 `2xx` 响应、SSE `error`/`response.failed` 帧、策略预读缓冲的错误响应，以及内置故障转移放弃未缓冲非 `2xx` 非二进制响应前的短超时有界前缀窥探（默认 ≤4 KiB / ≤100 ms）。两项开关在请求开始时固定，共用同一诊断文本通道（独立短保留期默认 24 小时、单条 512B / 单请求 4096B 预算、已知秘密与 URL 查询串脱敏、`scope: "text"` 清理及 `?text=true` 门控）。
- **`routing.dynamic_tiering`**：默认 `false`；开启后在硬准入与硬约束、静态最高可用 `priority` 层内先按绝对门槛过滤健康降级档，再结合软粘性保护与同池相对性能档位（`fast` / `normal` / `slow`）按生效权重分流。
- **`routing.session_sources`**：保存有序来源（`kind` 取 `header`、`query` 或点分 `json` 路径）。第一项有值但不可用时结束查找，只在缺失时检查下一项；同一个显式 `group` 共用会话命名空间。
- **`model_access.openai.response_scope`**：仅作用于 `openai` 接口族的 `responses` 操作；为空时按凭据定位严格续接范围，同一上游中显式填写相同非空值的凭据可共享该范围，发送前仍核验当前模型许可、原生上下文和限制。

### Starlark 回调输入与预提交窗口

策略 `facts` 提供 `original_model` 与 `original_model_state`（available/missing/invalid/ambiguous/unavailable）、当前准备值 `model`、`version`。

响应准备另含 `selected_wire_model`、实际 `wire_model`、`sending`、`transport_error`、`attempt_state`、`upstream_id`、`credential_id`。目标准备（`prepare_request` 且 `scope == "target"`）与响应/尝试窗口（`response_headers`、`response_body`、`response_frame`、`attempt_result`）的只读 `ctx.facts` 另提供四项整数进度字段：`attempt`（从 1 起计的当前尝试序号）、`max_attempts`（当前请求配置生效总尝试上限，缺省为 3）、`same_target_attempts`（当前逻辑候选上含本次在内的尝试次数，从 1 起计）与 `remaining_candidates`（固定候选快照内其余未尝试、当前获准且可用的候选数）。未发送本地失败也形成相应事实；这些事实不自动授予继续或重复执行许可。

- 目标准备及恢复窗口中的 `ctx.previous_failure` 提供上一真实 attempt 的可得状态、发送事实及目标，首次调用中为空。`ctx.previous_text()` 和 `ctx.previous_json()` 返回在额度内保留的上一实际出站业务正文。`ctx.replay_*()` 读取下一次准备所用的业务输入，`ctx.final_*()` 读取最近要发送的业务正文。读取方法返回值及可用性错误。
- 响应窗口中的 `ctx.continue_plan` 提供当前已提出的 `{action,delay_ms}`。继续计划可为 `stop`、`retry_same` 或 `reselect`，实际请求由宿主按已保存权限、当前限制和 `routing.max_attempts` 执行。单步 `continue.delay_ms` 上限为 30000 毫秒（30 秒，与内置同渠道固定间隔上限对齐），并与内置同渠道重试共享单请求 60 秒累计纯等待上限（超单步上限或剩余等待预算即拒绝该计划，不缩短等待）；脚本显式延迟保持两阶段接纳与到期重核语义，不受内置冷却预检跳过。
- `response_body`、`response_frame` 与 `attempt_result` 窗口同时提供剔除受保护头后的只读 `ctx.headers` 字典（无响应头的传输失败返回空字典 `{}`），供脚本结合有界错误正文读取 `retry-after` 等普通响应头；头修改权限仍仅限于 `prepare_request` 与 `response_headers` 窗口。
- 各策略窗口中的 `ctx.runtime_health` 提供当前目标的只读实时健康快照字典（仅当存在可识别目标时提供，否则为 `None`），包含 `error_rate`（浮点，0–1）、`smoothed_ttfb_ms`（整数或 `None`）、`tokens_per_sec`（浮点或 `None`）、`in_flight`（整数）、`tier`（`"fast"` | `"normal"` | `"slow"` | `"degraded"`）、`cooldown`（布尔）、`suspended`（布尔）、`sample_count`（整数）；该视图严格只读，脚本不得改写。
- 响应处理窗口（`response_headers`、`response_body`、`response_frame`）与尝试结果窗口（`attempt_result`）可返回受控隔离动作 `isolate`（字典）：`{"scope": "target"|"credential"|"upstream", "mode": "cooldown"|"suspend", "duration_ms"?: int, "reason": string}`。其中 `mode:"cooldown"` 须提供正整数 `duration_ms`（宿主按安全上限裁剪，最大 3600000 ms）；`mode:"suspend"` 挂起隔离直至管理员手动解除。宿主核验目标归属、当前活动配置相容性与安全边界后统一安装运行态阻挡，不修改数据库启停配置，也不越过固定候选快照或已提交响应边界。
- `response_headers` 可返回 `buffer`，其中 `max_bytes` 指定从 1 字节到默认输入限额 256 KiB 的预读范围，`allow_passthrough` 表达范围内无法完成处理时是否允许保持原响应。显式预提交读取等待上限为 5 秒。非流式窗口使用完整正文，SSE 按完整 frame 调用 `response_frame`。当上游响应 `Content-Type` 为二进制媒体类型（`audio/*`、`image/*`、`video/*`、`application/octet-stream`）且非 SSE 时，跳过正文观测缓冲（观测状态记为 `not_applicable`，不计入 `malformed_json` 或 `entity_limit`）与 `response_body` 策略窗口，直接流式透传原响应体；仍保留 `prepare_request`、`response_headers` 与 `attempt_result` 策略窗口。
- 严格 Responses 的首个 ID 必要观察各有 5 秒等待上限，按实际 JSON 或 SSE 形态执行。这项等待上限作用于必要观察阶段，普通 SSE 透传和后续正常流式交付继续沿各自传输生命周期。

### 运行态健康与冷却管理

涵盖 `GET /runtime/health`、`GET /runtime/in-flight`、`GET /runtime/in-flight/{id}/diagnostics`、`POST /runtime/cooldowns/clear` 与 `POST /runtime/log-level`（完整参数与 DTO 见 `api/openapi.json`）：

- **进程内存语义**：运行态统计、1 小时滑动窗口（`12 × 5 分钟` 分桶）、最近调用/失败摘要、冷却与自动隔离状态均仅存于当前进程内存，重启后归零，且不引入主动探测。
- **筛选与自动填充**：`GET /runtime/health` 传入 `upstream_id` 时过滤该上游、其所属凭据及关联冷却，默认自动填充该上游与所属凭据的 `buckets` 及该上游的 `short_window_targets`；传入 `credential_id` 时过滤该凭据、所属上游及关联该凭据或其所属上游级（`scope: "upstream"`）的冷却，默认自动填充该凭据的 `buckets` 与 `short_window_targets`（凭据 `health_tier` 仍继承所属上游挂起状态）；两者同传按交集过滤；`include_buckets` 仅接受严格布尔值 `"true"` 或 `"false"`（省略按 `false`，其余值返回 `400 invalid_input`），`include_buckets=true` 为全部返回项填充固定 12 桶。`short_window_targets` 按 `degraded` 优先、`error_rate` 降序、`sample_count` 降序、`credential_id` / `native_interface` / `wire_model` 升序排列，最多返回前 24 条。
- **`waiting_capacity` 重叠计数**：单个并发排队请求可同时监听多个候选，各上游或各凭据的 `waiting_capacity` 在单请求内按上游/凭据去重，因此各上游或各凭据的 `waiting_capacity` 之和可重叠并大于 `waiting_capacity_total`。
- **进程期 `last_*` 摘要与成功率口径**：`last_call_at`、`last_success_at` 与 `last_failure` 保留在当前进程生命周期内（不随 1 小时滑动窗口滚出，重启重置）；`success_2xx` 更新 `last_success_at`，`rate_limited_429`/`client_4xx`/`server_or_transport` 更新 `last_failure`，`canceled` 不更新成功或失败摘要。`last_failure` 仅含结构化字段，绝不包含自由错误文本、正文或密钥。成功率在展示层按 `success_2xx / (total - canceled)` 计算，排除客户端取消。`cooldowns` 中无自动过期的 `kind: "suspend"` 省略 `until` 且 `remaining_ms` 为 `0`。
- **在途查询与冷却/日志热操作**：`GET /runtime/in-flight` 仅读进程内存，绝不返回诊断文本正文、不写库、不计入观测统计与保存覆盖；首次并发满额排队阶段 `stage` 为 `"waiting_capacity"` 且不含 `current_attempt`。`GET /runtime/in-flight/{id}/diagnostics` 沿用 `?text=true` 门控，请求已结束或不存在时返回 `404 not_found`（客户端可回退 `GET /observations/{id}/diagnostics`）。`POST /runtime/cooldowns/clear` 须显式指定 `scope`（`"all"`、`"upstream"`、`"credential"` 或 `"target"`，按作用域携带对应必填标识且禁止混传其他作用域字段，缺失或冲突返回 `400 invalid_input`），无匹配项时幂等返回 `{"cleared": 0}`，不修改持久配置也不中断在途请求。`POST /runtime/log-level`（仅密码会话）仅在进程内存热切换，不落库且重启恢复默认；设 `duration_sec`（`60–86400`）且与启动级别不同时到期自动回退默认级别。

### 系统设置与数据维护

涵盖 `GET /system/settings`、`PATCH /system/settings`、`GET /system/overview` 与 `POST /system/maintenance/cleanup`（5 分组字段、默认值与取值边界见 `api/openapi.json`）：

- **环境变量锁定与预聚合解耦**：`observation` 分组对应的 `RELAY_LEAF_OBSERVATION_TTL`、`RELAY_LEAF_DIAGNOSTIC_TTL`、`RELAY_LEAF_OBSERVATION_MAX_GROUPS`、`RELAY_LEAF_ROLLUP_5M_TTL`、`RELAY_LEAF_ROLLUP_1H_TTL` 若在启动时显式设置，即锁定对应字段为只读并列入 `env_locks`（键为点分路径如 `"observation.main_ttl_sec"`）；在线尝试修改锁定字段返回 `400 invalid_input`（`field` 为点分路径，`details: {reason: "env_locked", env: "..."}`）。未设置时以数据库为权威且跨重启保留。两级预聚合留存（`rollup_5m_ttl_sec` / `rollup_1h_ttl_sec`）与主明细留存及 `max_groups` 独立解耦。
- **单调逻辑水位与非回溯时限**：`PATCH /system/settings`（仅密码会话）须至少包含一个分组，按分组基线做 CAS 校验（失配返回 `409 edit_baseline`），提交后热生效并立即唤醒后台任务。缩短 `observation` 留存或容量立即单调前推 `retention_state` 逻辑截断水位，调长绝不复活历史数据。修改 `lifetimes` 会话/粘性/续接/恢复记忆时限仅作用于新建立或续期记录，不回溯修改已有记录截止时刻。
- **运行概览脱敏与受控维护**：`GET /system/overview` 绝不回显本地文件系统路径、DSN 或任何密钥。`POST /system/maintenance/cleanup`（仅密码会话）支持 5 项动作（`observations_trim`、`response_bindings`、`admin_tokens`、`catalog_orphans`、`sqlite_compact`）；其中 `sqlite_compact` 仅 SQLite 支持（PostgreSQL 返回 `400 invalid_input`），串行执行 `VACUUM` 整理数据库文件空间，并发触发返回 `409 conflict`。

### 观测查询

涵盖 `GET /observations`、`POST /observations/clear`、`GET /observations/attempts`、`GET /observations/attempts/stats`、`GET /observations/stats`、`GET /observations/analytics` 与 `GET /observations/{id}/diagnostics`（查询参数与响应 Schema 见 `api/openapi.json`）：

- **明细与派生口径**：`ttft_ms` 仅在 SSE 流式且非 gzip 延迟解压时记录；`upstream_error_code` 仅限 OpenAI/Anthropic/Gemini 已知有限协议白名单；输出速率仅由前端/查询层基于可靠 `output_tokens` 与有效生成耗时派生，不写入原始报告。列表分页游标 `cursor` 不透明且跨接口不可混用，非法 `cursor` 返回 `400 invalid_input`。
- **清理范围与桶边界对齐**：`POST /observations/clear`（仅密码会话）支持三种 `scope`：`text` 仅清理所选 request 开始范围的显式诊断文本（不可与 `include_rollups: true` 同传）；`main` 清理主记录组及显式诊断文本，可选 `include_rollups: true` 同步清理预聚合；`rollup` 仅清理预聚合汇总不删主明细。涉及预聚合清理时，按 5 分钟 / 1 小时整桶向下对齐（含覆盖截止时刻的边界桶）单调推进 `rollup_5m_until`/`rollup_1h_until` 并物理删除对应行。
- **12 个计量语义分组**：统计与分析中的 `groups` 严格按 12 个计量语义分组分别汇总，不跨组混加、不补零：
  - `openai_generation`（`openai/responses` + `openai/chat_completions`）、`anthropic_generation`（`anthropic/messages`）、`gemini_generation`（`gemini/generate` + `gemini/stream_generate_content`）、`openai/responses_compact`、`openai/responses_input_tokens`、`openai/embeddings`、`openai/images_generations`、`openai/audio_speech`、`openai/moderations`、`anthropic/count_tokens`、`gemini/count_tokens`、`gemini/embeddings`。
- **宏观分析（`/observations/analytics`）**：
  - 基于两级 UTC 预聚合（5 分钟桶与 1 小时桶，不单独建 UTC 天表）；`series_step: "day"` 基于 1 小时桶按 `tz_offset_min`（`-720–840`）归组为调用方本地自然日。
  - `latency_mode: "histogram_estimated"` 标示 P50/P95 为固定 34 桶对数区间直方图合并估算值（区别于明细精确分位），封顶上界 `latency_cap_ms: 3600000` 毫秒（60 分钟，超出样本落入 `"inf"` 溢出桶并在分位触顶时返回该值）；同时返回不受封顶影响的精确平均值与样本数。
  - `breakdown` 单维排行按 `count` 降序、`key` 升序排列：`upstream`/`credential`/`wire_model` 固定 `scope: "attempt"`，`model`/`request_profile`/`operation` 固定 `scope: "request"`；跨表共享维度 `caller` 与 `reasoning_effort` 默认 `scope: "request"` 并双侧合并输出请求侧与尝试侧指标（`groups` 优先取请求侧、为空时回退尝试侧），当查询**仅含尝试侧筛选**（`upstream_id`/`credential_id`/`wire_model`）且不含请求侧专属筛选（`request_profile_id`/`model`/`operation`）时自动切换为 `scope: "attempt"`，避免未过滤请求行混入。
  - `breakdown_series` 沿用与 `breakdown` 一致的 `dimension` 与 `scope` 做零额外查询分桶拆解：`top_keys` 取 `breakdown.items` 前最多 5 个键；`points` 与顶层 `series` 严格 1:1 对齐（长度、顺序及 `start`/`end` 一致），各时间点 `items` 按 `top_keys` 顺序仅返回 `count > 0` 的桶，其余 `count > 0` 的键合并至 `other`（`key: "__other__"`）并置 `has_other: true`；各桶与 `other` 的 `groups` 保持 12 语义组隔离，且与 `series` 对应口径的计数与相容 Token 汇总守恒。
- **诊断归因与文本门控（`/observations/{id}/diagnostics`）**：单策略挂接失败填充 `owner_kind`、`owner_id`、`position`（从 1 起计的本位置启用列表顺序，跳过缺失钩子不重排）、`policy_id` 与 `revision`；多策略冲突或执行单元累计预算耗尽时改填 `scope`（`request_profile`、`target` 或 `response`），不归因到最后一项。显式传入 `text=true` 才返回仍有资格的脱敏有界诊断文本。
- **统一 `coverage` 对象与诚实覆盖语义**：所有观测列表、统计、分析与明细诊断接口（`GET /observations`、`GET /observations/stats`、`GET /observations/attempts`、`GET /observations/attempts/stats`、`GET /observations/analytics`、`GET /observations/{id}/diagnostics`）的 `coverage` 统一返回结构化对象 `{"state": "unverified", "scope": "global", "known_gaps": [...]}`。无可核实写入缺口时 `known_gaps` 为空数组 `[]`；有缺口证据时按当前保留范围和查询时钟裁切返回 `{since, until, reason}` 列表。全局缺口不归因于某个调用方或目标；已保存样本统计不补造缺失记录，也不声称完整。
