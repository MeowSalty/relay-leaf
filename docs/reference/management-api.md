# 管理 API 概览

RelayLeaf 的所有控制面能力均通过同源 REST JSON 接口 **`/api/admin/v1`** 暴露，内嵌管理台（`/admin/`）也是该接口的标准客户端。机器可读的完整路径、DTO、字段类型、`marks` 结构与安全方案以仓库内的 OpenAPI 3.1.0 规范 **`api/openapi.json`**（由 `task api:gen` 从后端代码离线导出，运行时二进制不暴露 OpenAPI HTTP 端点）为准，行为语义与 Starlark 契约见 **`api/management.md`**；本页提供面向自动化集成与运维脚本的核心约定与端点索引。

## 1. 基础约定与安全机制

- **前缀与格式**：固定前缀 `/api/admin/v1`，UTF-8 `application/json`，**严格拒绝未知字段**与多余尾部数据；单请求 JSON 体积上限 **`2 MiB`**，服务端处理超时 **`30 秒`**；所有响应均附带 `Cache-Control: no-store` 与 `X-Content-Type-Options: nosniff`。空数组与空映射统一序列化为 `[]` / `{}`，不返回 `null`。
- **可选空正文 `POST`**：`POST /admin-tokens/{id}/revoke` 与 `POST /catalog/refresh` 同时接受空请求体（无需 `Content-Type` 头）或携带 `Content-Type: application/json` 的 `{}`，仍严格拒绝未知字段与非对象 JSON。
- **资源 ID 格式**：业务对象、管理令牌与子成员 ID 为正十进制数字字符串（如 `"1"`、`"2"`）；管理员账号 `account.id` 为不透明字符串。
- **密码会话认证（网页管理）**：
  - `POST /api/admin/v1/session` 提交 `{"username", "password"}` 登录后下发 `HttpOnly; SameSite=Strict` 的 `relay_leaf_admin` Cookie（`Path=/api/admin/v1`，非本地回环地址自动启用 `Secure`）；
  - 会话保存在进程内存中（最多 `1024` 并发会话），固定有效期默认 **`12 小时`**（`43200` 秒，可通过系统设置 `lifetimes.admin_session_ttl_sec` 调整，范围 `300`–`2592000` 秒，新登录生效）；服务重启或改密后自动失效；
  - 除 `POST /session`、`DELETE /session` 和仅返回初始化状态的 `GET /status` 外，其余所有接口必须携带有效管理认证（未认证返回 `401 authentication_required`）。
- **受控管理 API 令牌（自动化脚本与外部集成）**：
  - 管理员可在管理台「系统管理 → 管理令牌」签发持久化 Bearer 令牌（格式 `rlm_<43位随机字符>`，数据库仅保存 SHA-256 摘要，完整原文仅在创建成功时展示一次），通过请求头 `Authorization: Bearer <token>` 调用 `/api/admin/v1`；
  - 请求一旦携带 `Authorization` 头即严格走令牌路径且绝不回退到 Cookie，免除浏览器 CSRF 同源 `Origin` 校验，服务重启后依然有效，直至到期、手动吊销/删除或所属管理账号被停用（停用账号会同事务吊销名下全部令牌且重新启用不复活）；
  - 令牌按正交作用域（`read`、`config:write`）受限：
    - `GET /status` 与 `GET /admin-tokens/current`：任意有效令牌均可调用（用于连通性与作用域自检）；
    - `read`：允许读取配置元数据、发布与运行态、模型目录、系统只读视图（`GET /system/settings`、`GET /system/overview`）、观测与诊断及只读无出网预览（不含明文秘密）；
    - `config:write`：允许维护上游、凭据、组合接入、代理、请求配置、Gateway Key、公开模型、标签改名、目录刷新、模型探测与运行态冷却解除（含 `{"scope":"all"}`）；
    - **永久红线（仅密码会话）**：任何令牌均禁止调用 `/secret` 读明文、增删改 Starlark 策略 `/policies`、访问 `/accounts*` / `/session*`、管理 `/admin-tokens`、执行 `POST /observations/clear`，以及修改系统设置 `PATCH /system/settings`、触发系统维护清理 `POST /system/maintenance/cleanup` 或热切运行期日志级别 `POST /runtime/log-level`（越权返回 `403 forbidden`）。
- **CSRF / Origin 校验**：Cookie 会话与登录/登出的非 `GET`/`HEAD` 请求会拒绝 `Sec-Fetch-Site: cross-site`，若存在 `Origin` 头则校验其主机与协议与当前请求匹配（不通过返回 `403 forbidden`）。CLI 脚本直接调用时省略 `Origin` 头或改用 Bearer 管理令牌即可正常通过。

## 2. RFC 9457 错误格式、乐观编辑与提交语义

### 错误格式（`application/problem+json`）

所有错误响应均遵循 **RFC 9457 Problem Details**，返回 `Content-Type: application/problem+json` 与平铺 JSON 对象：

```json
{
  "type": "about:blank",
  "title": "Bad Request",
  "status": 400,
  "detail": "observation.main_ttl_sec is locked by environment variable RELAY_LEAF_OBSERVATION_TTL",
  "code": "invalid_input",
  "field": "observation.main_ttl_sec",
  "details": {
    "reason": "env_locked",
    "env": "RELAY_LEAF_OBSERVATION_TTL"
  }
}
```

- 必含字段为 `type`（当前固定 `"about:blank"`）、`title`、`status`、`detail` 与机器可读错误码 `code`；按场景附带 `field`（逻辑字段路径）、`line` / `column`（1-based 源码坐标，Starlark 策略编译失败时返回）或 `details`（如冲突对象 ID、环境锁信息或上游目录获取失败细节）。
- 未知路径与不允许的方法实行**认证门控**：未认证请求返回 `401 authentication_required`、携带有效 Bearer 令牌返回 `403 forbidden`（均不泄露路由存在性或 `Allow` 头）；仅已认证密码会话在路径存在但方法不允许时返回 `405 method_not_allowed` 并附带 `Allow` 响应头，路径不存在时返回 `404 not_found`。

| `code` | 常见 HTTP 状态 | 含义与处理建议 |
| --- | --- | --- |
| `invalid_input` | `400` | 参数校验失败、JSON 语法/未知字段/Media-Type 错误、请求体超限或尝试修改环境变量锁定字段 |
| `authentication_required` | `401` | 未认证、会话过期/失效、令牌无效或响应边界核验发现会话/账号已撤销 |
| `forbidden` | `403` | 跨站 `Origin`/`Sec-Fetch-Site` 被拒、令牌越权或访问密码会话专属接口 |
| `not_found` | `404` | 目标资源、在途诊断或路径不存在（仅密码会话） |
| `method_not_allowed` | `405` | 路径存在但 HTTP 方法不受支持（仅密码会话，附带 `Allow` 响应头） |
| `conflict` | `409` | 资源仍被引用（如代理/请求配置/策略）、快照已变更、无法停用最后活跃管理员或 `VACUUM` 并发冲突 |
| `edit_baseline` | `409` | 乐观并发 `baseline` 过期或失配，须重新读取最新详情后提交 |
| `commit_unknown` | `409` | 数据库提交边界结果未知，禁止盲目重发创建请求，应先读取当前状态核实 |
| `catalog_fetch_failed` | `502` / `504` / `408` | 拉取 `Models.dev` 或上游模型目录失败（`details.kind` 与 `details.upstream_status` 给出细类） |
| `incompatible_database` | `503` | 数据库 Schema 或预聚合直方图格式与当前二进制不兼容 |
| `unavailable` | `503` | 数据库或依赖状态当前无法核实 |
| `internal_error` | `500` | 未预期服务端内部错误 |

### 字段级乐观并发（`marks` 与 `edit_baseline`）

- 读取详情（`GET /<resource>/{id}`）会同时返回 `item` 与字段基线标记 `marks`；
- 局部更新（`PATCH /<resource>/{id}`）只提交本次改动字段，并携带对应基线：`{"baseline": "<mark>", "value": <new_value>}`；启停接口（`POST /<resource>/{id}/state`）同样要求回传 `marks.enabled`；
- 若期间数据已被其他会话修改，服务端拒绝写入并返回 `409 edit_baseline`，调用方须重新读取最新详情后再提交。

### 保存、运行应用与提交未知

- 变更成功返回 `"result": {"persistence": "saved", "application": "applied" | "pending" | "failed" | "not_applicable"}`，明确区分持久落库与数据面热生效结果；
- 若数据库提交边界发生 I/O 异常无法确认是否落盘，接口返回 **`409 commit_unknown`**——**自动化脚本切勿对创建类请求盲目重试 `POST`**，应先查询列表/详情核实实际状态。

## 3. 核心端点分组速查

以下所有路径均省略 `/api/admin/v1` 前缀：

| 资源分组 | 端点列表 | 主要职责 |
| --- | --- | --- |
| **状态、会话与管理员** | `GET /status`<br>`POST /session` · `GET /session` · `DELETE /session`<br>`POST /session/password`<br>`GET /accounts` · `POST /accounts`<br>`POST /accounts/{id}/state` | 检查初始化与发布就绪态；登录、查看会话、登出与自行改密（可选 `revoke_tokens: true` 一并吊销本人管理令牌）；列举、新建与启停其他管理员账号（禁止停用最后一个活跃管理员；停用同步吊销目标名下全部管理令牌） |
| **管理 API 令牌** | `GET /admin-tokens` · `POST /admin-tokens`<br>`POST /admin-tokens/{id}/revoke` · `DELETE /admin-tokens/{id}`<br>`GET /admin-tokens/current` | 密码会话创建（一次性返回 `rlm_...` 明文）、列举、吊销（支持空请求体或 `{}`）与删除受控 Bearer 管理令牌；有效令牌通过 `/current` 自检归属账号与已授作用域 |
| **上游与组合接入** | `GET /upstreams` · `POST /upstreams`<br>`GET /upstreams/{id}` · `PATCH /upstreams/{id}` · `DELETE /upstreams/{id}`<br>`POST /upstreams/{id}/state` · `GET /upstreams/{id}/credentials`<br>`POST /upstream-access` · `POST /minimal-access`<br>`POST /labels/rename-preview` · `POST /labels/rename` | 维护上游地址、接口连接、默认认证、代理绑定与运行设置；组合原子创建（上游+多凭据 / 四对象最小接入）；标签改名预览与原子执行 |
| **上游凭据** | `GET /credentials` · `POST /credentials`<br>`GET /credentials/{id}` · `PATCH /credentials/{id}` · `DELETE /credentials/{id}`<br>`GET /credentials/{id}/secret` · `POST /credentials/{id}/state`<br>`POST /credentials/{id}/replace` · `GET /credentials/{id}/qualification` | 维护凭据认证（继承/覆盖）、模型名单与策略；普通列表/详情返回只读脱敏掩码 `material_hint` 与截断指纹 `material_fingerprint` 便于无明文辨识与查重；显式查看密钥原文（仅密码会话）；启停（可附 `abort: true`）；原子新建并替换引用；查看配置资格与认证缺口 |
| **出站代理** | `GET /proxies` · `POST /proxies`<br>`GET /proxies/{id}` · `PATCH /proxies/{id}` · `DELETE /proxies/{id}`<br>`GET /proxies/{id}/secret` | 管理 `http` / `https` / `socks5` 出站代理与认证口令（查看口令仅密码会话）；查看被引用上游列表（被引用时拒绝删除） |
| **请求配置** | `GET /request-profiles` · `POST /request-profiles`<br>`GET /request-profiles/{id}` · `PATCH /request-profiles/{id}` · `DELETE /request-profiles/{id}` | 维护目标筛选、三态模型直通（`native_passthrough_mode`）、路由/并发有界等待/重试/超时/保活/粘性/动态健康/诊断开关与入口策略挂接（仍被 Key 引用时拒绝删除） |
| **Gateway Key** | `GET /gateway-keys` · `POST /gateway-keys`<br>`GET /gateway-keys/{id}` · `PATCH /gateway-keys/{id}` · `DELETE /gateway-keys/{id}`<br>`GET /gateway-keys/{id}/secret` · `POST /gateway-keys/{id}/state` | 签发、改绑、启停（可附 `abort: true`）、删除与显式查看数据面调用方 Key（普通列表/详情返回只读脱敏掩码 `material_hint`，查看原文仅密码会话） |
| **模型与目录同步** | `GET /models` · `POST /models`<br>`GET /models/{id}` · `PATCH /models/{id}` · `DELETE /models/{id}`<br>`POST /models/{id}/rules` · `PATCH /models/{id}/rules/{rule_id}` · `DELETE /models/{id}/rules/{rule_id}`<br>`GET /catalog` · `POST /catalog/refresh`<br>`GET /credentials/{id}/catalog-models` · `GET /credentials/{id}/catalog-status` · `POST /credentials/{id}/refresh-models`<br>`POST /upstream-models/preview` · `POST /upstream-models/filter-preview` | 维护公开模型与映射规则；检索/刷新本地 `Models.dev` 目录（`/catalog/refresh` 支持空请求体或 `{}`）；预览、筛选与刷新上游凭据模型目录 |
| **Starlark 策略** | `GET /policies` · `POST /policies`<br>`GET /policies/{id}` · `PATCH /policies/{id}` · `DELETE /policies/{id}` | 维护策略源码并即时编译校验；查询引用对象与活跃状态（仍被挂接引用时拒绝删除） |
| **发布与实时运行态** | `GET /publication`<br>`GET /runtime/health`<br>`GET /runtime/in-flight` · `GET /runtime/in-flight/{id}/diagnostics`<br>`POST /runtime/cooldowns/clear`<br>`POST /runtime/log-level` | 查看各请求配置活动发布态；查询 1h 滚动健康与 `12 × 5 分钟` 分桶（支持 `upstream_id`、`credential_id`、`include_buckets=true\|false`）、短窗口汇总与子目标明细、进程期最近成功/失败摘要、并发排队关联计数、活跃冷却/隔离与在途请求（含 `waiting_capacity` 并发排队阶段）；按显式 `scope`（`upstream` / `credential` / `target` / `all`）解除冷却与隔离；内存热切运行期日志级别（仅密码会话，可选 `60–86400` 秒自动回退，重启恢复默认） |
| **系统设置与数据维护** | `GET /system/settings` · `PATCH /system/settings`<br>`GET /system/overview`<br>`POST /system/maintenance/cleanup` | 读取与分段乐观编辑 5 组系统设置（观测留存、自动清理、目录刷新、动态健康与隔离、会话与缓存时限；`PATCH` 仅密码会话，拒绝修改环境变量锁定字段）；查询运行概览、表记录规模、缓存与数据库占用（不暴露本地路径、DSN 或密钥）；按动作触发观测回收、过期绑定清理、失效令牌清理、孤立缓存清扫或 SQLite `VACUUM` 空间整理（仅密码会话） |
| **历史观测与统计** | `GET /observations` · `GET /observations/stats`<br>`GET /observations/attempts` · `GET /observations/attempts/stats`<br>`GET /observations/analytics`<br>`GET /observations/{id}/diagnostics`<br>`POST /observations/clear` | 游标分页查询请求与尝试历史（`coverage` 统一返回结构化对象 `{"state":"unverified","scope":"global","known_gaps":[...]}`）；请求级与多维分组统计；基于两级 UTC 预聚合的趋势、多维排行与错误诊断分析；查看结构化与可选脱敏诊断文本；按时间点清理主记录、诊断文本或按桶边界清理预聚合（支持 `include_rollups` 与 `scope: "rollup"`，清理仅密码会话） |

### 上游目录请求

`POST /upstream-models/preview` 使用草稿中的有效地址、认证方式、列表路径和可选的 `catalog_headers`、`catalog_query`。编辑已有凭据时传 `credential_id`，省略 `material` 即可复用已保存的密钥。地址和代理须与该上游一致。预览不会写入配置或更新已保存目录。

成功后，将返回的 `preview_token` 传给 `POST /upstream-models/filter-preview` 可检查筛选结果。保存凭据时，把标识放在凭据请求的 `catalog_previews.<接口族>`，在 `model_access.<接口族>` 中配置相同请求参数和目录范围。预览失效时返回 `409 conflict` 和 `details.reason: "catalog_changed"`，需重新预览或移除对应标识再提交。

`POST /credentials/{id}/refresh-models` 直接使用已保存的设置。参数示例见[上游模型列表请求参数](/guide/concepts#上游模型列表请求参数)。

用 `GET /credentials/{id}/catalog-status?native_interface=openai` 查看该接口的刷新进度。`activity` 为 `queued` 时表示已排队，`refreshing` 表示正在刷新，空闲时省略。`state` 单独记录最近一次已知结果。刷新结束后，用相同的接口参数读取 `GET /credentials/{id}/catalog-models`，即可区分尚无目录（`absent`）和已保存的空目录（`available` 且 `total` 为 `0`）。

名称或值不合法时，检查 `400 invalid_input` 的 `field` 和 `details.reason`。例如 `catalog_headers.0.name` 指向第一行请求头名称，原因码为 `invalid_catalog_header`。查询参数的原因码为 `invalid_catalog_query`。

::: tip 查看 OpenAPI 规范与行为契约
- 机器可读的完整端点、DTO 与错误 Schema：查阅代码仓库中的 `api/openapi.json`（OpenAPI 3.1.0，由 `task api:gen` 导出，可用于生成多语言客户端类型）。
- 并发、安全边界、运行态与 Starlark 回调行为契约：查阅代码仓库中的 `api/management.md`。
:::
