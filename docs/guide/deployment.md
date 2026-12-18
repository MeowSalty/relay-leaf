# 部署与运维

RelayLeaf 采用**环境变量 + CLI 子命令**的配置方式，不使用启动配置文件。所有运维入口均围绕单个二进制文件执行。

## CLI 子命令一览

```text
relay-leaf serve [--listen ADDRESS] [--log-level LEVEL] [--log-format FORMAT]
relay-leaf admin status
relay-leaf admin init --username NAME
relay-leaf admin recover --username NAME [--enable]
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

- 同时支持 `relay-leaf --version` 与 `relay-leaf -v`；
- 向 `stdout` 输出 `relay-leaf <version> (<commit> <build_date>)`（例如 `relay-leaf v0.1.0 (abc1234 2026-04-01T12:00:00Z)`），退出码为 `0`；
- 传入多余参数时返回用法错误（退出码 `2`）。

## 二进制一键安装与服务管理

对于不使用 Docker 的 Linux / macOS 主机，仓库提供了 POSIX `sh` 脚本 `scripts/install.sh` 与独立服务模板（`deploy/systemd/`、`deploy/openrc/`）：

- **自动识别系统与架构**：支持 `linux` / `darwin` 的 `amd64` 与 `arm64`，自动校验 GitHub Releases 的 `checksums.txt`（SHA-256）；
- **自动适配服务管理器**：检测到 `systemd` 时配置 `systemd` 服务，检测到 `OpenRC`（Alpine）时配置 `/etc/init.d/relay-leaf`，其余环境（如 macOS、容器内）自动退化为仅安装/更新二进制；
- **平滑升级与数据保护**：升级前自动比对 `relay-leaf version` 避免同版本重复下载，升级时**不覆盖**既有环境文件与数据库，服务原本在运行时自动重启。

```sh
# 安装或升级到最新正式版
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sudo sh

# 指定版本或使用自定义镜像前缀
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sudo sh -s -- --version v0.1.0 --mirror https://gh-proxy.com/

# 仅安装/更新二进制（不注册系统服务）
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sh -s -- --binary-only --bin-dir "$HOME/.local/bin"

# 卸载服务与二进制（默认保留 /etc/relay-leaf 与 /var/lib/relay-leaf；加 --purge 一并删除）
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sudo sh -s -- --uninstall
```

常用脚本参数（均可通过 `scripts/install.sh --help` 查看，也支持同名环境变量覆盖）：

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--version <tag>` | 最新正式版 | 指定要安装的 Release 版本号（如 `v0.1.0`） |
| `--mirror <url-prefix>` | 空 | 自定义 GitHub 下载镜像/代理前缀 |
| `--bin-dir <dir>` | `/usr/local/bin` | 二进制安装目录 |
| `--data-dir <dir>` | `/var/lib/relay-leaf` | SQLite 数据库与模型目录缓存所在目录 |
| `--config-dir <dir>` | `/etc/relay-leaf` | 环境文件 `relay-leaf.env` 所在目录 |
| `--service-user <user>` | `relay-leaf` | 系统服务运行用户 |
| `--binary-only` | 关闭 | 仅安装/升级二进制，跳过服务配置 |
| `--force` | 关闭 | 即使与当前版本一致也强制重新下载安装 |
| `--uninstall` / `--purge` | 关闭 | 卸载服务与二进制；附加 `--purge` 同时删除配置与数据目录 |

::: tip 首次安装后的初始化
脚本不会自动设置管理员密码。首次安装完成后，请按脚本末尾提示加载 `/etc/relay-leaf/relay-leaf.env` 执行 `relay-leaf admin init --username admin`，再启动服务（`systemctl enable --now relay-leaf` 或 `rc-update add relay-leaf default && rc-service relay-leaf start`）。
:::

若希望手动配置服务而非执行安装脚本，可直接参考仓库中的模板文件：
- `systemd`：`deploy/systemd/relay-leaf.service` 与 `deploy/systemd/relay-leaf.env.example`
- `OpenRC`（Alpine）：`deploy/openrc/relay-leaf`

## 环境变量全表

以下列出 RelayLeaf 生产二进制识别的全部 `RELAY_LEAF_*` 环境变量：

| 环境变量 | 适用命令 | 合法取值 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `RELAY_LEAF_LISTEN` | `serve` | 合法 `host:port` | `127.0.0.1:8080` | 缺省监听地址，可被 `--listen` 覆盖 |
| `RELAY_LEAF_LOG_LEVEL` | `serve` | `debug` / `info` / `warn` / `error` | `info` | 运维日志最低级别（大小写不敏感）；非法值以退出码 `2` 拒绝启动 |
| `RELAY_LEAF_LOG_FORMAT` | `serve` | `text` / `json` | `text` | 运维日志格式；非法值以退出码 `2` 拒绝启动 |
| `RELAY_LEAF_LOG_SOURCE` | `serve` | `true` / `false` | `false` | 是否在日志中附带 Go 源文件与行号；非法值以退出码 `2` 拒绝启动 |
| `RELAY_LEAF_DB_ENGINE` | 全部 | `sqlite` / `postgres` | `sqlite` | 数据库引擎（区分大小写） |
| `RELAY_LEAF_SQLITE_PATH` | 全部 | 普通文件路径（父目录须存在） | `relay-leaf.db` | SQLite 文件路径；设置 `postgres` 引擎时禁止同时设置此项 |
| `RELAY_LEAF_POSTGRES_DSN` | 全部 | `postgres://` 或 `postgresql://` 单主机 URL | 空（Postgres 必填） | PostgreSQL 连接串；使用 `sqlite` 引擎时禁止同时设置此项 |
| `RELAY_LEAF_CATALOG_CACHE_DIR` | 全部 | 目录路径 | SQLite：`<db>.catalog`<br>Postgres：`relay-leaf.catalog` | 本地存放 `Models.dev` 目录快照文件的持久目录 |
| `RELAY_LEAF_OBSERVATION_TTL` | `serve` | Go duration，`1s`–`8760h` | `168h`（7 天） | 请求观测主记录保留时长（注意 Go duration 不支持 `d` 单位，请用 `h`） |
| `RELAY_LEAF_DIAGNOSTIC_TTL` | `serve` | Go duration，`1s`–`8760h` | `24h` | 可选诊断文本独立保留时长 |
| `RELAY_LEAF_OBSERVATION_MAX_GROUPS` | `serve` | 整数 `1`–`1000000` | `100000` | 最多保留的请求观测记录条数 |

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

### 数据库结构兼容性说明

启动或执行 `admin` 命令时，程序会核验表结构与初始化标记。在当前首发前版本中，若遇到不兼容的旧库结构，程序会**保留原库不做破坏性修改**并报错退出；你可以备份旧库后，指向新的空库重新执行 `admin init`。

## Models.dev 本地缓存目录

RelayLeaf 支持通过 [Models.dev](https://models.dev/) 辅助检索与跟随公开模型目录：
- 快照文件以 `models-dev-<SHA-256>.json` 形式保存在 `RELAY_LEAF_CATALOG_CACHE_DIR`（刷新时自动创建目录，权限 `0700`，最大 `24 MiB`）；
- 后台每 `1` 小时自动刷新一次，也可在管理台手动刷新；
- 若缓存文件缺失或损坏，服务仍可正常启动（输出一条 `warn` 日志），重新触发刷新即可恢复，且数据库中已采纳的模型映射不会丢失；
- 多套数据库部署在同一主机时，请为每套数据库配置独立的 `RELAY_LEAF_CATALOG_CACHE_DIR`。

## 运维日志与脱敏承诺

`serve` 进程使用 Go 标准库 `log/slog` 将结构化日志输出到 `stderr`（`admin` 子命令默认静默）：
- 支持通过 `--log-format json` 对接 Loki、ELK、Vector 等日志采集系统；
- **强制脱敏**：密码、Gateway Key、上游凭据材料、Session Cookie、PostgreSQL DSN 密码、代理口令、请求/响应正文、URL 查询参数（如 `?key=...`）和会话键原文均不会写入运维日志；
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
4. **管理会话生命周期**：管理登录会话保存在内存中，固定有效期 **`12 小时`**（最多 `1024` 个并发会话）；进程重启或修改管理员密码后，所有既有会话自动失效，需要重新登录。
