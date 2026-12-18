# RelayLeaf

轻量、可控的单实例原生 AI API 网关。由 Go 编写，单二进制即可承载原生协议数据面、管理 API 与内嵌中文网页管理台（`/admin/`），默认使用纯 Go SQLite，也支持 PostgreSQL。

## 核心特性

- **原生协议轻量透明转发**：直接支持 OpenAI、Anthropic、Gemini 三大原生协议族的 20 条无状态 `POST` 操作与 4 条本地合成模型发现 `GET` 端点，支持 SSE 流式响应与音频/图片二进制透传，默认不做隐式跨协议改写。
- **单文件交付与双数据库**：内嵌 React 中文管理台，部署运行零 Node 依赖；默认内置纯 Go SQLite（无 CGO），支持切换至 PostgreSQL。
- **灵活上游与模型治理**：支持同一上游按原生接口独立配置地址、端点与默认认证；凭据支持认证继承/覆盖、上游目录自动同步筛选、手工模型名单、Models.dev 目录辅助、公开模型映射与三态原生模型直通，以及独立 HTTP/HTTPS/SOCKS5 出站代理与强制直连。
- **粘性会话与受控韧性**：提供客户会话软粘性与 OpenAI Responses 严格引用追踪、单次尝试超时、SSE 保活、分错误重试规则、动态健康速度分层（`fast` / `normal` / `slow` / `degraded`）及分级自动隔离。
- **Starlark 进程内策略脚本**：无需修改网关源码即可编写受沙箱和预算约束的 Starlark 脚本，支持有序多策略挂接、请求清理、预提交响应修复、退避重试、运行态隔离与会话级恢复记忆。
- **客观观测与安全脱敏**：异步记录请求/尝试时间线、Token 用量、TTFB / TTFT / 总耗时 P50/P95 与多维统计，提供实时运行态与在途诊断视图；日志与可选诊断文本全程自动脱敏。

## 快速开始

从源码构建内嵌管理台的单文件二进制需要已安装 **Go 1.26**、**Node.js 20.19+ / 22.12+**、**pnpm 10.34.5**、**[Task v3](https://taskfile.dev/)** 和 **PowerShell 7（`pwsh`）**（Node 仅用于前端打包，部署运行只需编译产物）。

在仓库根目录执行：

```powershell
# 1. 恢复后端与前端依赖
task deps

# 2. 构建前端并打包为带 /admin/ 管理台的单文件二进制
task build

# 3. 通过本地 CLI 初始化数据库与首位管理员（终端交互输入密码，不回显）
task admin '--' init --username admin

# 4. 启动服务（缺省监听 127.0.0.1:8080）
task run '--' --listen 127.0.0.1:8080
```

服务启动后在浏览器访问 `http://127.0.0.1:8080/admin/` 登录，按指引完成首个上游、凭据、请求配置与 Gateway Key 的接入，即可将客户端 Base URL 指向 `http://127.0.0.1:8080` 发起原生请求。

> 提示：使用 `task admin` / `task run` 时默认数据库为 `backend/relay-leaf.db`；直接运行二进制时默认为当前工作目录下的 `relay-leaf.db`，可通过 `RELAY_LEAF_SQLITE_PATH` 或 `RELAY_LEAF_DB_ENGINE=postgres` + `RELAY_LEAF_POSTGRES_DSN` 切换。

## 文档导航

完整使用手册由 `docs/` 目录下的 VitePress 文档站维护（本地执行 `task docs:deps && task docs:dev` 即可预览）：

- [介绍与定位](docs/guide/introduction.md) — 设计理念、适用场景与当前边界
- [快速开始](docs/guide/quick-start.md) — 从构建到发出首次请求的完整步骤
- [部署与运维](docs/guide/deployment.md) — CLI 命令、PostgreSQL 接入、全部 `RELAY_LEAF_*` 环境变量、日志与反向代理建议
- [核心概念与配置](docs/guide/concepts.md) — 上游、凭据认证继承、出站代理、模型名单、请求配置与发布生效机制
- [路由、粘性与故障转移](docs/guide/routing.md) — 模型解析、软粘性、Responses 追踪、超时、重试规则与动态健康分层
- [用量与观测诊断](docs/guide/observability.md) — 统计视图、实时运行态、诊断文本开关与保留清理
- [Starlark 策略脚本](docs/policies/index.md) — 沙箱边界、执行预算、[API 参考](docs/policies/reference.md) 与 [常见示例](docs/policies/examples.md)
- [数据面原生接口](docs/reference/data-plane.md) & [管理 API 概览](docs/reference/management-api.md)

## 本地开发与维护命令

执行 `task --list` 查看全部任务，常用开发入口如下：

| 命令 | 用途 |
| --- | --- |
| `task backend:dev` | 从源码运行后端 API（缺省 `127.0.0.1:8080`） |
| `task frontend:dev` | 启动 Vite 前端开发服务（通过 `RELAY_LEAF_DEV_BACKEND` 指定后端） |
| `task build '--' -UseExistingAssets` | 复用已有 `frontend/dist` 重新打包 Go 二进制 |
| `task test` / `task vet` / `task frontend:check` | 后端测试 / 静态检查 / 前端类型检查（`task check` 顺序全跑） |
| `task generate` | 修改 ent Schema 后更新后端生成代码 |
| `task docs:deps` / `task docs:dev` / `task docs:build` | 恢复文档站依赖 / 本地预览 / 静态构建与死链检查 |

目录级工程与协作规则：

- [后端开发、CLI 与数据库验证](backend/AGENTS.md)
- [前端开发、组件与交互约定](frontend/AGENTS.md)
- [用户文档编写与联动更新规则](docs/AGENTS.md)
- [管理 API 完整字段契约](api/management.md)
