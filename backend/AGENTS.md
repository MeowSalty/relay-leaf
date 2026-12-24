# 后端工作规则

- 本目录为独立的 Go 模块。部署命令入口在 `cmd/relay-leaf`，账号输入检查和密码保存格式在 `internal/admin`，数据库连接、初始结构及事务在 `internal/database`。
- 使用已安装的 Go 1.26 工具链，开发和验证时将 `GOTOOLCHAIN` 设为 `local`。SQLite 驱动采用纯 Go 实现（`modernc.org/sqlite`）。当前数据库结构定义在 `internal/database/ent/schema`。
- 本文件记录目录工作约定和实现层用法。对外行为、业务契约与数据语义的权威在 `design/` 设计专题；本文件与设计冲突时以设计为准，并把冲突交用户裁决。
- 在本目录按改动影响选择测试用例和所属包，需要整模块检查时可执行 `go test ./...`。单独验证 PostgreSQL 时，在 `RELAY_LEAF_TEST_POSTGRES_DSN` 提供测试实例的连接 URL，连接角色须具备建库权限。例如执行 `go test -count=1 ./internal/database -run '^TestMinimalAccess$/^postgres$'` 验证最小接入。测试每轮创建并回收独立随机命名的数据库。SQLite 测试使用 Go 测试临时目录。

## 部署侧建号与管理命令

```powershell
$env:GOTOOLCHAIN = 'local'
go run ./cmd/relay-leaf admin init --username admin
go run ./cmd/relay-leaf admin status
go run ./cmd/relay-leaf admin recover --username admin
go run ./cmd/relay-leaf serve --listen 127.0.0.1:8080
```

`admin recover` 重置指定已有账号的密码，`--enable` 显式启用已停用账号。恢复提交与已有会话的授权交付共同排序，在线恢复可用。普通管理账号可在有会话时自行改密（可选同步吊销名下管理 API 令牌），并可管理其他账号的启用状态。密码会话默认有效期为 12 小时（可通过系统设置 `lifetimes.admin_session_ttl_sec` 在线热调，范围 300–2592000 秒，仅对新登录生效），服务重启后仍要求重新登录。受控管理 API 令牌使用 `rlm_` 前缀（持久化存储 SHA-256 摘要，重启后保持有效，支持 `read` 与 `config:write` 作用域，不依赖 Cookie 故免除跨站 Origin 校验且带 `Authorization` 头时绝不回退 Cookie），到期、显式吊销/删除或所属账号停用后立即失效且账号重新启用不复活旧令牌。

`serve` 监听地址缺省为 `127.0.0.1:8080`。可用 `RELAY_LEAF_LISTEN` 覆盖缺省值，`--listen` 指定本次地址。`serve` 进程使用 Go 标准库 `log/slog` 将结构化运维日志输出到 `stderr`（同时向 `stdout` 输出 `"Listening on <addr>"` 供脚本探测监听就绪），支持 `RELAY_LEAF_LOG_LEVEL` / `--log-level`（`debug`/`info`/`warn`/`error`，默认 `info`）、`RELAY_LEAF_LOG_FORMAT` / `--log-format`（`text`/`json`，默认 `text`）与 `RELAY_LEAF_LOG_SOURCE`（`true`/`false`，默认 `false`）；非法参数以退出码 2 拒绝启动。运行期支持通过管理 API `POST /api/admin/v1/runtime/log-level`（仅密码会话）在进程内存中热切日志级别（可选 `60–86400` 秒到期自动回退至启动默认级别），不落库且重启后恢复启动参数/环境变量确定的默认级别。`admin` 子命令默认静默，不输出结构化日志。日志绝不记录密码、Gateway Key、上游凭据材料、管理 API 令牌（`rlm_` 原文与 `Authorization` 请求头）、Session Cookie、PostgreSQL DSN 密码、请求/响应正文或会话键原文。开发运行提供 `/api/admin/v1/` 和原生数据面。通过 `./build-admin.ps1` 生成带 `/admin/` 静态资源的本地二进制。已有 `frontend/dist` 时可用 `-UseExistingAssets`。在项目规定环境恢复前端依赖后运行构建。

Models.dev 的完整 JSON 保存在本地专用目录，SQLite 默认在数据库文件路径后加 `.catalog`（默认 `relay-leaf.db.catalog/`），PostgreSQL 默认使用工作目录下的 `relay-leaf.catalog/`。可通过 `RELAY_LEAF_CATALOG_CACHE_DIR` 指定独立的持久目录，每套数据库使用自己的目录。刷新时自动创建目录，需要读写权限。

显式刷新走管理 API，默认开启后台自动更新并每小时刷新；可通过系统设置 `catalog` 分组关闭 Models.dev 自动更新（离线静默模式）并独立热调 Models.dev 与上游凭据目录的后台刷新周期（均默认 3600 秒，范围 300–604800 秒），孤立缓存与旧快照默认由后台周期清扫（`cleanup.catalog_orphan_cleanup`）。文件名为 `models-dev-<SHA-256>.json`，数据库保存版本摘要、获取时间和已采纳的跟随成员。启动时按已提交版本校验文件并建立内存索引。文件缺失或损坏可重新刷新，原有跟随范围从数据库恢复。上游凭据的周期跟随按保存声明独立执行。

请求观测主记录默认保留 `168h`（604800 秒），显式诊断文本默认保留 `24h`（86400 秒），默认容量为 100000 组；两级 UTC 预聚合留存与主明细留存及 `max_groups` 独立解耦，5 分钟桶默认保留 `48h`（172800 秒，范围 `1h`–`720h`），1 小时桶默认保留 `2160h`（90 天 / 7776000 秒，范围 `24h`–`8760h`）。未设置对应部署环境变量时，五者由数据库系统设置（`GET`/`PATCH /api/admin/v1/system/settings` 的 `observation` 分组）权威管理并跨重启保留；若启动时显式传入 `RELAY_LEAF_OBSERVATION_TTL`、`RELAY_LEAF_DIAGNOSTIC_TTL`（Go duration，`1s`–`8760h`）、`RELAY_LEAF_OBSERVATION_MAX_GROUPS`（`1`–`1000000`）、`RELAY_LEAF_ROLLUP_5M_TTL`（Go duration，`1h`–`720h`）或 `RELAY_LEAF_ROLLUP_1H_TTL`（Go duration，`24h`–`8760h`），则在启动期应用至数据库并锁定对应字段为只读（`env_locks`，在线修改返回 `400 invalid_input` 与 `reason:"env_locked"`），未设定的同组字段仍可在线热调。缩短留存或容量会立即单调前推逻辑截断水位，调长不复活历史数据。文本范围需由请求配置显式启用。

严格 Responses 关系默认有效期为 24 小时（默认上限 100000 条）、软粘性默认空闲 30 分钟失效、策略恢复记忆默认 30 分钟失效；三者均可在系统设置 `lifetimes` 分组热调（仅作用于新建立或续期记录，不回溯修改已有记录），其中软粘性须显式设置 `routing.soft_affinity`，仅声明会话来源不会开启。动态健康参数（短窗口 `10–600s`、降级最小样本 `1–100`、错误率红线 `0.05–1.0`、慢首包 TTFB 红线 `500–300000ms`、冷却阶梯上限 `10–86400s`）及三项异常自动隔离开关（401/403、402/额度不足、404 模型不存在，默认均开启）可在系统设置 `health` 分组热调；后台自动维护周期与开关（观测回收间隔、Responses 过期清理、失效管理令牌按天自动清理、孤立目录缓存清扫）在 `cleanup` 分组热调，并支持通过 `POST /api/admin/v1/system/maintenance/cleanup`（仅密码会话）按需触发单项清理与 SQLite 串行 `VACUUM` 空间整理。

管理 JSON 入口上限 2 MiB。需要检查的原生请求体缓冲上限 16 MiB，读取等待上限 30 秒，并受更早的请求或策略截止约束。Gemini 生成操作在无需正文信息时直接转发原流；显式读取、Gemini 双模型位置（`countTokens`、`embedContent`、`batchEmbedContents`）及其他必要检查仍适用读取预算。

Starlark 默认每次回调的输入与输出额度各为 256 KiB；单步 `continue.delay_ms` 上限为 30 秒（30000 ms），与内置同渠道固定间隔重试（单步间隔上限 30000 ms、统一四态 `retry_mode` 与分错误规则 `retry_rules` 上限 16 条）共享单请求合计 60 秒纯等待上限。显式申请的响应预读与严格 Responses 的首个 ID 必要观察各有 5 秒等待上限。续试按请求配置的总尝试数执行，含首次，缺省 3 次，可设为 1 到 32。请求配置另可显式设置单次 attempt 的流式首包、流式空闲与非流式超时（0–3600 秒，默认 0 关闭）；确认的流式请求包括 Gemini `streamGenerateContent?alt=sse`、`openai/responses` / `openai/chat_completions` / `openai/images_generations` / `anthropic/messages` 请求体顶层 `"stream": true` 与 `openai/audio_speech` 请求体顶层 `"stream_format": "sse"`，非流式请求含其余所有非流式操作及返回二进制音频流的 `audio_speech`。回调输入（含目标准备与响应/尝试窗口的只读进度事实及后继窗口只读 `ctx.headers`）和配置字段见[管理 API](../api/management.md#starlark-回调输入与预提交窗口)。

默认使用当前工作目录的 `relay-leaf.db`。部署可通过 `RELAY_LEAF_SQLITE_PATH` 指定文件路径，父目录须已存在。PostgreSQL 部署设置 `RELAY_LEAF_DB_ENGINE=postgres`，并从部署环境通过 `RELAY_LEAF_POSTGRES_DSN` 提供含单一主机及库名的 PostgreSQL URL，使用专用空数据库，连接角色须具备 `public` 中的建表及读写权限。

交互运行时，命令从终端读取不回显的密码。可按 Ctrl+C 取消密码输入，退出码为 130。自动化可将一行 UTF-8 密码经受控管道交给标准输入。用户名长度为 1 至 128 个 UTF-8 字节，密码长度为 1 至 1024 个 UTF-8 字节。

`admin status` 以退出码 0 和 `uninitialized` 或 `initialized` 表示可核实的当前状态。缺少 SQLite 文件、连接失败、状态无法核实、重复建号和写入错误以退出码 1 报告。用法错误退出码为 2。提交结果未知时，先使用同一部署连接运行 `admin status`。

首次建号与恢复的业务语义以[管理专题的初始化边界](../design/management-operations.md#首次初始化与恢复边界已确认)为准，后续建号材料沿[密码维护与建号材料契约](../design/management-operations.md#密码维护与建号材料已确认)；退出码与命令形态属实现约定，在本文件维护。

## 上游接入和数据库结构

本节索引当前实现的调用入口，便于定位代码。对象职责、关系与业务约束的权威在[数据库专题的对象职责导航](../design/database-editing.md#对象职责导航)。下游调用方使用 `internal/database` 的 `Open` 打开数据库，再调用 `Store.CreateUpstream` 独立保存接入，按提交成功后返回的编号调用 `Store.GetUpstream`。接入可留空或使用重复显示名。已配置的原生接口继承公共默认 Base URL 或显式覆盖，并以版本和 operation 指定端点。省略的接口和端点保留为缺项。

`Store.CreateUpstreamAccessGroup` 原子保存上游及零至多份凭据，并按输入顺序交付稳定编号。管理 API `POST /upstream-access` 进一步返回运行采用与配置资格，`GET /upstreams/{id}/credentials` 按归属列出凭据。`POST /upstream-models/preview` 使用草稿来源列举候选，已保存凭据的完整目录走 `GET /credentials/{id}/catalog-models`。字段与结果见[管理 API](../api/management.md)。

初始化后可调用 `Store.CreateUpstreamCredential` 为已有上游保存凭据和各原生接口的认证方式，调用 `Store.CreateRequestProfile` 保存带明确目标选择声明的请求配置，调用 `Store.CreateGatewayKey` 为已有请求配置产生独立调用方 Key。各对象的 `Get` 入口按编号读取元信息和已保存的配置。普通查询省略上游凭据材料和网关 Key 材料。

`GetRequestProfile` 读回声明后，调用 `profile.TargetSelection.Matcher()` 可一次校验并固定该声明。返回的 `Matches` 方法检查指定上游及其所属凭据是否落在两个维度的允许范围内，并应用排除条件。发布和转发层另行核验模型、接口及授权。

`Store.CreateMinimalAccess` 在一个事务中新建上游、所属凭据、精确允许这两个对象的请求配置，以及绑定该配置的网关 Key。调用者提供上游和凭据配置及可选显示名。至少一个原生接口须同时配置端点和认证方式。提交成功后返回四个对象编号及生成的网关 Key 材料。错误返回零值，无法确认提交时返回 `ErrCommitOutcomeUnknown`。该入口的完成点为配置持久化。

数据库以可回读原文保存上游凭据和网关 Key。新建网关 Key 使用 32 字节密码学随机数，以无填充 base64url 编码，并用 SHA-256 摘要约束唯一性。

数据库持久化约定：上游公共默认 Base URL 保存在 `relay_upstreams.default_base_url`（可空），`relay_upstream_connections.base_url` 为空字符串时继承该默认值；路由配置仅包含 `session_sources`；凭据 `model_access` JSON 不含 `mode` 字段，解码时拒绝未知字段（不兼容数据返回 `ErrIncompatibleSchema`）；预聚合延迟直方图 JSON 采用 `v:1` 自描述毫秒上界格式（34 桶，33 个毫秒上界至 `3600000` 毫秒加 `"inf"` 溢出桶），非 `v:1` 或格式不合法时返回不兼容错误。

## 数据库版本与迁移验收

[`database.CurrentSchemaVersion`](internal/database/schema.go) 定义目标版本，初始化时显式写入 `relay_initialization.schema_version`。当前遇到不兼容的表列或版本时返回 `ErrIncompatibleSchema`，保留原库供核实。开发库可另选空库执行 `admin init`。基线及支持范围见[自动迁移契约](../design/management-operations.md#受支持版本的自动迁移已确认)。

- 首次冻结正式基线时，分别用该发布源码创建 SQLite 和 PostgreSQL 库，保存可复现的结构、合成业务样本和预期结果，记录来源标签与数据库版本。不得带入真实凭据或用户数据，也不能用新版模型反推旧库。
- 冻结后，凡需迁移既有数据的结构、持久化格式或语义变化（含 JSON、枚举和引用关系），递增数据库版本并维护从各受支持版本到目标版本的路径。同步检查 ent 默认值、生成物和版本拒绝测试。同一发布前可合并未发布步骤。
- 已发布的迁移步骤原则上冻结，后续修正优先追加迁移。提高最低支持版本且确认后续路径不再依赖时，才清理对应步骤和样本。业务代码只读写目标格式。
- 新增迁移时，按[迁移前备份](../design/management-operations.md#迁移前备份已确认)和[迁移验收](../design/management-operations.md#迁移实施与验收建议)分别验证两种引擎。对照同引擎全新库检查应用结构，核对转换后的数据与权限，覆盖跨版本升级、重复启动、未知版本拒绝、备份失败、回滚与提交结果未知。日常启动的表列检查不能替代迁移验收。

## 已有配置维护

四类对象的 `Store.Get…ForEdit` 入口返回现有字段和当前内容标记。对应的 `Store.Update…` 只接收本次编辑的 `FieldEdit`，包含原标记和新值。每次进程启动生成一把字段标记密钥，同一进程重新打开数据库可继续使用现有标记。凭据读回包含材料标记。字段保密和内容比较沿 [字段基线](../design/database-maintenance.md#字段内容基线)。

上游、凭据和网关 Key 的管理启停入口须回传详情中的 `marks.enabled`，在同一事务校验当前内容后再安装运行限制。缺失或失效的标记不会触发启停；客户端先重新读取当前状态，见[管理 API](../api/management.md)。

- `UpdateUpstream` 支持显示名、标签、公共默认地址和各原生接口的地址及端点编辑。清除接口覆盖可以恢复继承。移除接口时，在同一请求明确移除其剩余端点。
- `UpdateUpstreamCredential` 支持显示名、标签、认证方式和材料轮换。跨对象维护用 `CreateUpstreamCredentialAndReplace` 原子新建同所属上游的凭据并替换所选显式引用，传入配置编号、条件编号和对象输入标记。
- `UpdateRequestProfile` 可在一次事务编辑显示名、两维允许模式，并新增、编辑或删除 owned 条件。已有条件按编号定位，对象输入和标签输入各有标记。新增条件编号按输入顺序返回。
- `UpdateGatewayKey` 支持编辑显示名和改绑，`DeleteGatewayKey` 删除单个 Key。`DeleteRequestProfile` 遇到仍有 Key 引用的请求配置时返回 `RequestProfileInUseError`，其中包含当前引用 Key 的编号。
- `DeleteUpstreamCredential` 和 `DeleteUpstream` 将对象删除与显式引用清理一起提交。`PreviewLabelRename` 提供所选维度中的影响位置与范围标记，`RenameTargetLabel` / `RenameTargetLabelWithUses` 据此在一笔事务完成纯改名。

以上 Store 入口交付数据库持久结果。收到 `ErrEditBaseline` 后重新读取并提交。`ErrCommitOutcomeUnknown` 时先读当前状态核实。运行层调用方承接自动应用、当前请求许可和管理结果交付，沿 [发布契约](../design/publication.md#阶段出口核验)。

## 生成 ent 代码

修改 ent Schema 后，在本目录运行以下命令并一并维护生成文件。Go 从模块依赖调用锁定版本的 ent 命令。

```powershell
$env:GOTOOLCHAIN = 'local'
go generate ./internal/database/ent
```

建号和业务维护通过生成的客户端执行，由 `internal/database/transaction.go` 统一管理事务。空库建表依据生成的表描述，由 Atlas 规划并在建号事务中执行。现有库的表和列核验也使用生成的表描述。
