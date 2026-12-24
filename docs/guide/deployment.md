# 部署与运维

RelayLeaf 采用**环境变量 + CLI 子命令**的配置方式，不使用启动配置文件。所有运维入口均围绕单个二进制文件执行。

## CLI 子命令一览

```text
relay-leaf serve [--listen ADDRESS] [--log-level LEVEL] [--log-format FORMAT]
relay-leaf admin status
relay-leaf admin init --username NAME
relay-leaf admin recover --username NAME [--enable]
relay-leaf policy check [--json] <FILE|->
relay-leaf policy test <FILE|-> --window WINDOW [--input FILE|-] [--memory-enabled]
relay-leaf version
```

### `serve` — 启动网关服务

同时提供原生数据面、管理 API（`/api/admin/v1/`）和内嵌管理台（`/admin/`，需使用 `-tags adminweb` 编译）。

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--listen ADDRESS` | `$RELAY_LEAF_LISTEN` 或 `127.0.0.1:8080` | HTTP 监听地址，优先级高于环境变量 |
| `--log-level LEVEL` | `$RELAY_LEAF_LOG_LEVEL` 或 `info` | 运维日志级别：`debug`、`info`、`warn`（或 `warning`）、`error` |
| `--log-format FORMAT` | `$RELAY_LEAF_LOG_FORMAT` 或 `text` | 运维日志格式：`text`、`json` |

- 启动绑定成功后向 `stdout` 输出一行 `Listening on <addr>`，其余结构化运维日志全部输出到 `stderr`。
- 收到 `SIGINT` / `SIGTERM` 后执行优雅关闭（HTTP 关闭宽限期 `5s`，后台协程停止等待 `5s`）。
- HTTP 服务端默认配置：`ReadHeaderTimeout = 10s`，`IdleTimeout = 90s`。

### `admin status` — 核实数据库初始化状态

以**只读模式**检查数据库，不会创建缺失的 SQLite 文件，也不输出结构化日志：
- 成功时向 `stdout` 输出 `initialized` 或 `uninitialized`，退出码为 `0`；
- 缺少 SQLite 文件、连接失败、表结构不兼容或无法核实状态时输出错误到 `stderr`，退出码为 `1`。

### `admin init` — 首次初始化与创建首个管理员

```bash
relay-leaf admin init --username admin
```

- 在空数据库中创建所有表结构、首个启用状态管理员账号与初始化标记；
- 若数据库已完成初始化，会在询问密码前直接报错退出（退出码 `1`）；
- 成功时向 `stdout` 输出 `initialized`。

### `admin recover` — 本地重置管理员密码

```bash
relay-leaf admin recover --username admin [--enable]
```

- 重置指定已有管理员的密码，并递增其认证代数（立即吊销该账号所有既有登录会话，在线服务同样生效）；
- 若目标账号已被停用，可附加 `--enable` 显式重新启用；
- 成功时向 `stdout` 输出 `recovered`。

### 用户名、密码与非交互输入规则

- **用户名**：`1`–`128` UTF-8 字节，不允许首尾空白或 Unicode 控制字符。
- **密码**：`1`–`1024` UTF-8 字节单行字符串（禁止 `\x00`、`\r`、`\n`），使用 Argon2id（`m=65536 KiB, t=3, p=4`）哈希存储。
- **交互终端**：在 TTY 中会向 `stderr` 提示 `Administrator password: ` 并隐藏输入；按 `Ctrl+C` 取消时退出码为 `130`。
- **自动化管道**：当 `stdin` 非终端时，读取单行密码（自动去除末尾 `\n` 或 `\r\n`，超过 `1024` 字节报错）：

```bash
printf '%s\n' "$ADMIN_PASSWORD" | relay-leaf admin init --username admin
```

### `policy check` / `policy test` — 离线策略校验与模拟

无需连接数据库或启动网关服务，直接调用内嵌的真实 Starlark 策略宿主进行离线编译校验与单窗口执行模拟（参数支持放在脚本路径之前或之后；传入 `-` 可从 `stdin` 读取，但 `policy test` 不可同时对脚本与 `--input` 均传入 `-`）：

```bash
# 离线编译检查：校验语法、128 KiB 源码上限、钩子签名与编译期预算
relay-leaf policy check ./my_policy.star
relay-leaf policy check --json ./my_policy.star

# 单窗口真实宿主模拟：输出结构化返回值与步数/字节/耗时预算占用
relay-leaf policy test ./my_policy.star --window response_body --input ./fixture.json
relay-leaf policy test ./my_policy.star --window prepare_request --memory-enabled --input ./fixture.json
```

| 子命令与参数 | 说明 |
| --- | --- |
| `policy check [--json] <FILE\|->` | 编译并校验 Starlark 源码与钩子签名；加 `--json` 输出结构化结果（含已定义钩子列表与错误定位） |
| `policy test <FILE\|-> --window WINDOW` | 必填 `--window`：`prepare_request`、`response_headers`、`response_body`、`response_frame`、`attempt_result` |
| `--input FILE\|-` | 可选 JSON 测试夹具文件（或 `-` 从 `stdin` 读取）；支持 `facts`、`headers`、`query`、`body` / `body_text`、`replay_body` / `replay_body_text`、`final_body` / `final_body_text`、`previous_failure`、`previous_body` / `previous_body_text`、`continue_plan`、`runtime_health`、`memory_enabled`、`memory`、`target_memory`、`pending_memory` |
| `--memory-enabled` | 显式开启恢复记忆上下文（等价于夹具中 `"memory_enabled": true`） |

- 退出码：`0` 表示编译/执行通过；`1` 表示文件读写失败、夹具 JSON 非法、策略语法、钩子签名、运行时错误、预算耗尽或返回值非法；`2` 表示 CLI 用法错误、未知窗口名或缺少必填参数。

### 退出码约定

| 退出码 | 含义 |
| --- | --- |
| `0` | 命令正常完成 |
| `1` | 运行时错误、参数内容校验失败、数据库不可达/缺失/结构不兼容、端口占用或环境变量非法 |
| `2` | CLI 用法错误、未知参数、缺少必填参数，或日志参数（`--log-level` / `--log-format` / `RELAY_LEAF_LOG_*`）非法 |
| `130` | 交互模式下按 `Ctrl+C` 取消密码输入 |

### `version` — 查看构建版本信息

```bash
relay-leaf version
```

- 同时支持 `relay-leaf --version` 与 `relay-leaf -v`。
- 向 `stdout` 输出 `relay-leaf <version> (<commit> <build_date>)`，退出码为 `0`。发布构建使用 Git 标签作为程序版本，默认源码构建显示 `relay-leaf dev (none unknown)`。
- 传入多余参数时返回用法错误（退出码 `2`）。

## Docker 部署

版本发布后，官方多架构容器镜像（`linux/amd64`、`linux/arm64`）可从 GitHub Container Registry 的 `ghcr.io/meowsalty/relay-leaf` 拉取。`latest` 指向正式版，固定版本请使用已发布的镜像标签。

镜像内默认配置：
- 以非 root 用户（`appuser`）运行，默认工作目录与数据卷均为 `/app/data`；
- 预设 `RELAY_LEAF_LISTEN=0.0.0.0:8080` 与 `RELAY_LEAF_CATALOG_CACHE_DIR=/app/data/catalog`；
- **未预设** `RELAY_LEAF_SQLITE_PATH`：默认 SQLite 模式下自动读写工作目录 `/app/data/relay-leaf.db`，切换 PostgreSQL 时可直接传入 `RELAY_LEAF_DB_ENGINE=postgres` 与 `RELAY_LEAF_POSTGRES_DSN`，无需额外清理环境变量。

### 使用 SQLite（默认）

```bash
# 1. 拉取镜像
docker pull ghcr.io/meowsalty/relay-leaf:latest

# 2. 首次初始化数据库与首个管理员（终端交互输入密码，不回显）
docker run --rm -it \
  -v ./data:/app/data \
  ghcr.io/meowsalty/relay-leaf admin init --username admin

# 3. 启动网关服务（挂载同一数据目录并映射端口）
docker run -d --name relay-leaf --restart unless-stopped \
  -p 8080:8080 \
  -v ./data:/app/data \
  ghcr.io/meowsalty/relay-leaf
```

::: tip 数据目录权限与端口暴露
容器以非 root 用户（`appuser`）运行，使用主机绑定目录（`./data`）时请确保该目录可写，或改用 Docker 命名卷（如 `-v relay-leaf-data:/app/data`）。生产环境前置反向代理时，建议将端口映射收窄为 `-p 127.0.0.1:8080:8080`。
:::

### 连接 PostgreSQL

直接传入 PostgreSQL 环境变量即可开箱使用（仍建议挂载 `/app/data` 持久化 `Models.dev` 目录缓存）：

```bash
# 1. 初始化 PostgreSQL 空库与首个管理员
docker run --rm -it \
  -e RELAY_LEAF_DB_ENGINE=postgres \
  -e RELAY_LEAF_POSTGRES_DSN="postgres://relay_user:replace-me@postgres:5432/relay_leaf?sslmode=disable" \
  ghcr.io/meowsalty/relay-leaf admin init --username admin

# 2. 启动网关服务
docker run -d --name relay-leaf --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -v ./data:/app/data \
  -e RELAY_LEAF_DB_ENGINE=postgres \
  -e RELAY_LEAF_POSTGRES_DSN="postgres://relay_user:replace-me@postgres:5432/relay_leaf?sslmode=disable" \
  ghcr.io/meowsalty/relay-leaf
```

## 二进制一键安装与服务管理

对于不使用 Docker 的 Linux / macOS 主机，仓库提供了 POSIX `sh` 脚本 `scripts/install.sh` 与独立服务模板（`deploy/systemd/`、`deploy/openrc/`）：

- **自动识别系统与架构**：支持 `linux` / `darwin` 的 `amd64` 与 `arm64`，自动校验 GitHub Releases 的 `checksums.txt`（SHA-256）；
- **自动适配服务管理器**：检测到 `systemd` 时配置 `systemd` 服务，检测到 `OpenRC`（Alpine）时配置 `/etc/init.d/relay-leaf`，其余环境（如 macOS、容器内）自动退化为仅安装/更新二进制；
- **升级**时脚本比对 `relay-leaf version`，默认跳过同版本下载。脚本保留既有环境文件，原本运行的服务会自动重启。请在运行脚本前[核对兼容性并备份数据库](#数据库结构基线与兼容性)。

```sh
# 安装或升级到最新正式版
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sudo sh

# 指定已发布的 Git 标签并使用自定义镜像前缀
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sudo sh -s -- --version '<release-tag>' --mirror https://gh-proxy.com/

# 仅安装/更新二进制（不注册系统服务）
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sh -s -- --binary-only --bin-dir "$HOME/.local/bin"

# 卸载服务与二进制（默认保留 /etc/relay-leaf 与 /var/lib/relay-leaf；加 --purge 一并删除）
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sudo sh -s -- --uninstall
```

常用脚本参数（均可通过 `scripts/install.sh --help` 查看；除 `--uninstall` 与 `--purge` 仅支持命令行参数外，其余安装参数均支持对应的 `RELAY_LEAF_*` 环境变量覆盖，命令行参数优先级更高）：

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--version <tag>` | 最新正式版 | 指定已有 Release 的 Git 标签，数字开头时自动补 `v` |
| `--mirror <url-prefix>` | 空 | 自定义 GitHub 下载镜像/代理前缀（仅代理压缩包与 `checksums.txt` 下载，不代理 GitHub API 最新版本查询；若无法直连 GitHub API，请搭配 `--version` 使用） |
| `--bin-dir <dir>` | `/usr/local/bin` | 二进制安装目录 |
| `--data-dir <dir>` | `/var/lib/relay-leaf` | SQLite 数据库与模型目录缓存所在目录 |
| `--config-dir <dir>` | `/etc/relay-leaf` | 环境文件 `relay-leaf.env` 所在目录 |
| `--service-user <user>` | `relay-leaf` | 系统服务运行用户 |
| `--binary-only` | 关闭 | 仅安装/升级二进制，跳过服务配置 |
| `--force` | 关闭 | 即使与当前版本一致也强制重新下载安装 |
| `--uninstall` / `--purge` | 关闭 | 仅命令行参数（无对应 `RELAY_LEAF_*` 环境变量）；卸载服务与二进制，附加 `--purge` 同时删除配置与数据目录 |

脚本不会自动设置管理员密码。仅在确认是全新部署或已核实的空库时，按提示加载服务环境文件（默认 `/etc/relay-leaf/relay-leaf.env`），执行 `relay-leaf admin init --username admin` 并设置数据目录属主，再启动服务。仅安装二进制时，脚本不检查数据库，请自行使用部署配置核实。

::: warning 已有部署无法核实状态
安装完成只表示安装步骤结束。若服务模式下出现 `Could not verify database status`，先用脚本给出的 `admin status` 命令复查原部署的数据库路径、连接和版本。缺少 SQLite 文件也会导致检查失败，请先核对挂载和数据目录，切勿用重新建号来探测旧库。
:::

若希望手动配置服务而非执行安装脚本，可直接参考仓库中的模板文件：
- `systemd`：`deploy/systemd/relay-leaf.service` 与 `deploy/systemd/relay-leaf.env.example`
- `OpenRC`（Alpine）：`deploy/openrc/relay-leaf`

## 环境变量全表

以下列出 RelayLeaf 生产二进制识别的全部 `RELAY_LEAF_*` 环境变量：

| 环境变量 | 适用命令 | 合法取值 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `RELAY_LEAF_LISTEN` | `serve` | 合法 `host:port` | `127.0.0.1:8080` | 缺省监听地址，可被 `--listen` 覆盖 |
| `RELAY_LEAF_LOG_LEVEL` | `serve` | `debug` / `info` / `warn`（或 `warning`） / `error` | `info` | 运维日志最低级别（大小写不敏感）；非法值以退出码 `2` 拒绝启动 |
| `RELAY_LEAF_LOG_FORMAT` | `serve` | `text` / `json` | `text` | 运维日志格式；非法值以退出码 `2` 拒绝启动 |
| `RELAY_LEAF_LOG_SOURCE` | `serve` | `true` / `false` | `false` | 是否在日志中附带 Go 源文件与行号；非法值以退出码 `2` 拒绝启动 |
| `RELAY_LEAF_DB_ENGINE` | `serve` / `admin` | `sqlite` / `postgres` | `sqlite` | 数据库引擎（区分大小写） |
| `RELAY_LEAF_SQLITE_PATH` | `serve` / `admin` | 普通文件路径（父目录须存在） | `relay-leaf.db` | SQLite 文件路径；设置 `postgres` 引擎时禁止同时设置此项 |
| `RELAY_LEAF_POSTGRES_DSN` | `serve` / `admin` | `postgres://` 或 `postgresql://` 单主机 URL | 空（Postgres 必填） | PostgreSQL 连接串；使用 `sqlite` 引擎时禁止同时设置此项 |
| `RELAY_LEAF_CATALOG_CACHE_DIR` | `serve` / `admin` | 目录路径 | SQLite：`<db>.catalog`<br>Postgres：`relay-leaf.catalog` | 本地存放 `Models.dev` 目录快照文件的持久目录 |
| `RELAY_LEAF_OBSERVATION_TTL` | `serve` | Go duration，`1s`–`8760h` | `168h`（7 天） | 请求观测主记录保留时长（Go duration 不支持 `d` 单位，请用 `h`）。未设置时由数据库「系统设置」权威管理并跨重启保留；显式传入时启动期应用并锁定该字段为只读 |
| `RELAY_LEAF_DIAGNOSTIC_TTL` | `serve` | Go duration，`1s`–`8760h` | `24h` | 可选诊断文本独立保留时长。未设置时由数据库「系统设置」权威管理；显式传入时启动期应用并锁定该字段为只读 |
| `RELAY_LEAF_OBSERVATION_MAX_GROUPS` | `serve` | 整数 `1`–`1000000` | `100000` | 最多保留的请求观测记录条数。未设置时由数据库「系统设置」权威管理；显式传入时启动期应用并锁定该字段为只读 |
| `RELAY_LEAF_ROLLUP_5M_TTL` | `serve` | Go duration，`1h`–`720h` | `48h` | 5 分钟 UTC 预聚合桶保留时长（独立于主明细留存与 `max_groups`）。未设置时由数据库「系统设置」权威管理；显式传入时启动期应用并锁定该字段为只读 |
| `RELAY_LEAF_ROLLUP_1H_TTL` | `serve` | Go duration，`24h`–`8760h` | `2160h`（90 天） | 1 小时 UTC 预聚合桶保留时长（独立于主明细留存与 `max_groups`）。未设置时由数据库「系统设置」权威管理；显式传入时启动期应用并锁定该字段为只读 |

以上五项观测留存环境变量支持**按字段独立锁定**：仅当启动时显式传入非空环境变量时，服务才会在启动期将该值写入数据库并锁定对应字段（管理台「系统管理 → 系统设置 → 留存与清理」会展示「环境变量锁定」标识，在线修改会被拒绝，须移除或调整环境变量并重启进程后生效）；未设置的其余字段继续由数据库「系统设置」权威管理，在线修改后热生效且跨重启保留。

::: warning 环境变量互斥规则
使用 SQLite 时不可设置 `RELAY_LEAF_POSTGRES_DSN`；使用 PostgreSQL（`RELAY_LEAF_DB_ENGINE=postgres`）时不可设置 `RELAY_LEAF_SQLITE_PATH`，否则程序直接以退出码 `1` 报错。
:::

## 数据库部署

### SQLite（默认）

- 使用纯 Go 驱动 `modernc.org/sqlite`，连接参数固定开启 `busy_timeout(10000)`、`foreign_keys(ON)`、`synchronous(FULL)` 与 `_txlock=immediate`。
- 新建数据库文件权限为 `0600`。程序**不会**自动创建父目录，请先确保 `RELAY_LEAF_SQLITE_PATH` 所在目录存在且可写。
- 推荐将数据库文件放在独立持久目录（例如 `/var/lib/relay-leaf/relay-leaf.db`），避免随工作目录变化而错开库文件。

### PostgreSQL

适合需要接入外部运维数据库、备份体系或更高写入并发的场景：

```bash
export RELAY_LEAF_DB_ENGINE=postgres
export RELAY_LEAF_POSTGRES_DSN="postgres://relay_user:replace-me@127.0.0.1:5432/relay_leaf?sslmode=disable"

./relay-leaf admin init --username admin
./relay-leaf serve --listen 127.0.0.1:8080
```

**PostgreSQL 连接要求**：
- 必须使用**专用空数据库**进行 `admin init`（要求 `public` schema 下无现有表/类型/过程，且无额外非系统 schema 或扩展，除默认 `plpgsql`）；
- 连接 URL 仅允许**单一主机**与明确的数据库名（不允许逗号分隔多主机或查询参数覆写主机/库名）；
- 数据库角色须在 `public` schema 具备建表（初始化阶段）和读写权限。

### 数据库结构基线与兼容性

程序版本和数据库版本独立。当前新建库写入 `relay_initialization.schema_version = 1`。首发前的开发库可能使用相同的版本号却有不同的结构，不能仅凭数字判断兼容性。

`serve` 和 `admin` 会核验已知业务表的列名及初始化标记。发现不兼容的表列或版本时，程序报错退出并保留原库。旧开发库请用匹配的程序核实，另建环境时应使用独立空库。

**升级前请先自行做好一致备份。** 当前程序没有跨版本迁移、自动备份或自动降级功能。替换二进制或容器镜像前，请查阅目标版本的发布说明，确认数据库支持范围与恢复步骤。

### 后台自动维护与 SQLite 空间整理

`serve` 运行期间会在后台持续维护数据库与进程内存，相关开关与周期均可在管理台「系统管理 → 系统设置 → 留存与清理」（或 `PATCH /api/admin/v1/system/settings`）热调：

| 后台任务 | 默认状态与周期 | 说明与可调范围 |
| --- | --- | --- |
| **观测过期回收** | 默认开启，每 `60` 秒 | 按批（每批 `256` 行）物理回收已过期或超出条数上限的观测记录；周期范围 `10`–`86400` 秒 |
| **Responses 过期续接清理** | 默认开启，每 `3600` 秒 | 物理删除已过期的 OpenAI `response_id` 续接绑定记录；支持开关，周期范围 `60`–`86400` 秒 |
| **已失效管理令牌清理** | 默认关闭（`0` 天） | 设为 `1`–`3650` 天后，后台按小时检查并物理删除已过期或已吊销超过设定天数的管理 API 令牌记录（不影响有效令牌） |
| **Models.dev 孤立缓存清扫** | 默认开启（每小时检查） | 自动删除本地缓存目录中超过 `10` 分钟的孤立临时文件与非当前版本的旧快照文件 |
| **进程内存运行态清扫** | 固定每 `5` 分钟 | 自动清理内存中已过期的冷却、软粘性、Responses 验证缓存与恢复记忆条目 |

除自动维护外，管理员可在「系统设置 → 留存与清理」的「存储概览与手动维护」面板查看各数据表行数、缓存占用与数据库体积，或通过密码会话调用 `POST /api/admin/v1/system/maintenance/cleanup` 手动触发单项清理（观测立即回收、过期 Responses 绑定、已失效管理令牌、孤立目录缓存）以及 **SQLite 空间整理**：
- **SQLite 空间整理（`sqlite_compact`）**：串行执行 `VACUUM` 重建并压缩数据库文件体积，返回整理前后体积与释放字节数；
- 执行 `VACUUM` 期间会**短暂锁定数据库写入**，建议在业务低峰期操作；若已有整理任务执行中会返回 `409 conflict`，PostgreSQL 实例调用返回 `400 invalid_input`。

## Models.dev 本地缓存目录

RelayLeaf 支持通过 [Models.dev](https://models.dev/) 辅助检索与跟随公开模型目录：
- 快照文件以 `models-dev-<SHA-256>.json` 形式保存在 `RELAY_LEAF_CATALOG_CACHE_DIR`（刷新时自动创建目录，权限 `0700`，最大 `24 MiB`）；
- 默认开启后台自动更新（每 `1` 小时），可在「系统管理 → 系统设置 → 目录与路由」中关闭 **Models.dev 自动更新**以进入离线静默模式（关闭后仍可在「公开模型」页面手动触发更新），并独立热调 **Models.dev 刷新间隔**与**上游凭据目录自动刷新间隔**（默认均为 `3600` 秒，合法范围 `300`–`604800` 秒，即 5 分钟–7 天）；
- 若缓存文件缺失或损坏，服务仍可正常启动（输出一条 `warn` 日志），重新触发刷新即可恢复，且数据库中已采纳的模型映射不会丢失；
- 多套数据库部署在同一主机时，请为每套数据库配置独立的 `RELAY_LEAF_CATALOG_CACHE_DIR`。

## 运维日志与脱敏承诺

`serve` 进程使用 Go 标准库 `log/slog` 将结构化日志输出到 `stderr`（`admin` 子命令默认静默）：
- 支持通过 `--log-format json` 对接 Loki、ELK、Vector 等日志采集系统；
- **运行期日志级别热切**：可在管理台「系统管理 → 系统设置 → 运行与日志」或以密码会话调用 `POST /api/admin/v1/runtime/log-level` 实时调整当前日志级别（`debug` / `info` / `warn` / `error`），便于线上排障而无需重启服务。热切**仅在进程内存中生效**（不持久化至数据库），支持可选 `60`–`86400` 秒自动回退至启动默认级别（`duration_sec` 省略或 `0` 表示保持至下次修改或重启），进程重启后恢复启动参数/环境变量确定的默认级别；
- **强制脱敏**：密码、Gateway Key、上游凭据材料、管理 API 令牌、Session Cookie、PostgreSQL DSN 密码、代理口令、请求/响应正文、URL 查询参数（如 `?key=...`）和会话键原文均不会写入运维日志；
- HTTP 中间件仅记录请求路径（`URL.Path`），不记录 `RawQuery`；
- 非数据面且非管理面的未知路径（如 `/`、`/robots.txt` 等不匹配 `/v<数字>.../` 的探测请求）直接返回 `404`，不进入网关观测或错误日志噪音。

## 反向代理与生产安全建议

建议在生产环境中将 RelayLeaf 监听在回环地址（`127.0.0.1:8080`），前置 Nginx / Caddy / Traefik 终止 HTTPS：

1. **HTTPS 与 Cookie 安全**：管理台登录 Cookie（`relay_leaf_admin`）为 `HttpOnly; SameSite=Strict`，在非回环地址或 HTTPS 下自动启用 `Secure`；非 `GET`/`HEAD` 管理请求还会校验 `Origin` 与 `Sec-Fetch-Site`。通过反向代理暴露时，请正确转发 `Host` 头并优先全站启用 HTTPS。
2. **关闭流式响应缓冲**：为了确保 SSE 流式回复低延迟输出（以及 SSE 保活生效），在 Nginx 中务必对数据面关闭代理缓冲，并适当放宽上游读超时：

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;

    # 流式 SSE 关键配置
    proxy_buffering off;
    proxy_cache off;
    proxy_read_timeout 600s;
    chunked_transfer_encoding on;
}
```

3. **请求体上限对齐**：RelayLeaf 数据面需要检查的请求体缓冲上限为 **`16 MiB`**（读取等待上限 `30s`），管理 API JSON 请求体上限为 **`2 MiB`**。请确保反向代理的 `client_max_body_size` 不小于你的业务预期（例如 `20m`）。
4. **管理会话生命周期**：管理登录会话保存在内存中（最多 `1024` 个并发会话），固定有效期默认 **`12 小时`**（`43200` 秒），可在「系统管理 → 系统设置 → 目录与路由」调整（`lifetimes.admin_session_ttl_sec`，范围 `300`–`2592000` 秒，即 5 分钟–30 天，仅对新登录会话生效）；进程重启或修改管理员密码后，所有既有会话仍自动失效，需要重新登录。
