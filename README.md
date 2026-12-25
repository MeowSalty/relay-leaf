<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/public/logo-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/public/logo-light.svg" />
  <img alt="RelayLeaf" src="docs/public/logo-light.svg" width="84" />
</picture>

# RelayLeaf

**单文件 Go 原生 AI API 网关**

<p>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white" alt="Go 1.26" /></a>
  <a href="https://meowsalty.github.io/relay-leaf/"><img src="https://img.shields.io/badge/Docs-VitePress-2E6F56?logo=vitepress&logoColor=white" alt="Docs" /></a>
  <a href="https://github.com/MeowSalty/relay-leaf/issues"><img src="https://img.shields.io/github/issues/MeowSalty/relay-leaf" alt="Issues" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-blue" alt="License: Apache-2.0" /></a>
</p>

直接透传 OpenAI、Anthropic、Gemini 原生协议，不做隐式跨协议魔改。<br />
内置中文管理台、纯 Go SQLite / PostgreSQL 存储与 Starlark 策略脚本。

[在线文档](https://meowsalty.github.io/relay-leaf/) · [快速开始](#快速开始) · [数据面接口](docs/reference/data-plane.md) · [Starlark 策略](docs/policies/index.md)

</div>

---

## 为什么做 RelayLeaf

很多 AI 网关习惯把所有上游统一转换成 OpenAI 格式，但在各家模型快速迭代的今天，隐式协议改写很容易丢掉新参数（如思考配置、工具调用细节、原生语音/图像流）。

RelayLeaf 选择另一条路：**默认轻量透传原生协议**，只做路由调度、鉴权隔离、粘性追踪和客观观测；真的需要清理字段、修补上游怪异报错或定制重试退避时，再通过沙箱化的 Starlark 脚本显式介入。

```mermaid
flowchart LR
  C["客户端 / SDK<br/>(OpenAI · Anthropic · Gemini)"] --> G["Gateway Key 鉴权<br/>与请求配置"]
  G --> R["路由 · 粘性 · 动态健康"]
  R --> P["Starlark 策略脚本<br/>(可选：清理 / 修复 / 重试)"]
  P --> U["多上游凭据池<br/>(支持独立代理 / 直连)"]
```

## 主要能力

- **原生协议透传**：支持 OpenAI、Anthropic、Gemini 的原生接口、SSE 流式响应与音频/图片二进制透传，并本地合成各协议的模型发现端点。
- **单二进制部署**：Go 单进程内嵌 React 中文管理台（`/admin/`），运行时零 Node 依赖；默认纯 Go SQLite（无 CGO），也支持 PostgreSQL。
- **多上游与模型治理** 支持按协议配置地址、端点与认证，按上游选择 HTTP/HTTPS/SOCKS5 代理或直连。每份凭据可按接口刷新目录、查看同步进度，也可先用[草稿参数预览模型](docs/guide/concepts.md#上游模型列表请求参数)，确认范围后随凭据保存。支持手工名单、公开模型映射和原生模型直通。
- **粘性与故障转移**：支持会话软粘性、OpenAI Responses 引用追踪、单次尝试超时、SSE 保活、分错误重试，以及基于实时表现的动态健康分层与自动隔离。
- **Starlark 策略扩展**：不改网关源码即可在进程内安全运行策略脚本，支持多策略有序挂接、请求清理、响应预提交修复、退避重试、会话级恢复记忆，以及本地离线 CLI 校验与模拟（`relay-leaf policy check` / `policy test`）。
- **[用量观测与脱敏](docs/guide/observability.md)** 从 JSON、长 SSE 流和 gzip 响应中增量提取上游报告的模型与 Token 用量。管理台提供请求时间线、上游流式终态、在途状态、TTFB / TTFT 分位数和多维统计。日志与诊断文本自动脱敏，默认不存请求正文。
- **在线运维与数据维护**：提供系统设置面板，支持热调留存期限、目录刷新、动态健康门槛与会话时限，内置自动/手动数据清理、SQLite 空间整理与运行态日志级别热切。

## 快速开始

安装脚本和容器镜像需要对应的发布产物。首次正式发布前，请先[从源码构建](#从源码构建)。升级已有部署前请备份数据库并核对[数据库兼容性](docs/guide/deployment.md#数据库结构基线与兼容性)。

### 一键二进制安装（Linux / macOS）

支持主流 Linux（自动配置 `systemd`）、Alpine（自动配置 `OpenRC`）以及 macOS / 无服务管理器环境（自动降级为仅安装二进制）：

```sh
curl -fsSL https://raw.githubusercontent.com/MeowSalty/relay-leaf/main/scripts/install.sh | sudo sh
```

脚本支持 `--version`、`--mirror`、`--binary-only` 和 `--uninstall` 等参数。若无法核实数据库状态，请先用原部署配置运行 `admin status`，切勿重新建号。完整参数与服务模板见[部署与运维](docs/guide/deployment.md#二进制一键安装与服务管理)。

### Docker 部署

正式发布后可从 GHCR 拉取多架构镜像（`linux/amd64`、`linux/arm64`），默认工作目录与数据卷为 `/app/data`。

```bash
# 1. 首次初始化数据库与首个管理员（终端交互输入密码，不回显）
docker run --rm -it -v ./data:/app/data ghcr.io/meowsalty/relay-leaf admin init --username admin

# 2. 启动容器（默认监听 0.0.0.0:8080，SQLite 写入 /app/data/relay-leaf.db）
docker run -d --name relay-leaf -p 8080:8080 -v ./data:/app/data ghcr.io/meowsalty/relay-leaf
```

PostgreSQL 容器配置与镜像标签说明见 [部署与运维 — Docker 部署](docs/guide/deployment.md#docker-部署)。

### 从源码构建

构建带内嵌管理台的单文件二进制需要 **Go 1.26**、**Node.js 20.19+ / 22.12+**、**pnpm 10**、**[Task v3](https://taskfile.dev/)** 和 **PowerShell 7（`pwsh`）**（Node 仅用于前端打包，部署运行只需最终二进制）。

```powershell
# 1. 安装前后端依赖
task deps

# 2. 构建前端并打包为单文件二进制（产物在 backend/relay-leaf）
task build

# 3. 通过本地 CLI 初始化数据库与首个管理员（密码终端交互输入，不回显）
task admin '--' init --username admin

# 4. 启动服务（默认监听 127.0.0.1:8080）
task run '--' --listen 127.0.0.1:8080
```

启动后访问 `http://127.0.0.1:8080/admin/` 登录管理台，添加上游、凭据、请求配置和 Gateway Key，即可将客户端 Base URL 指向 `http://127.0.0.1:8080` 发起调用。

> **数据库说明**：通过 `task admin` / `task run` 运行时默认使用 `backend/relay-leaf.db`；直接运行二进制时默认使用当前目录下的 `relay-leaf.db`。可通过 `RELAY_LEAF_SQLITE_PATH` 修改路径，或设置 `RELAY_LEAF_DB_ENGINE=postgres` 与 `RELAY_LEAF_POSTGRES_DSN` 切换至 PostgreSQL。

## 文档导航

完整手册位于 `docs/`（本地执行 `task docs:deps && task docs:dev` 可预览 VitePress 文档站）：

- [介绍与定位](docs/guide/introduction.md) — 设计取舍、适用场景与当前边界
- [快速开始](docs/guide/quick-start.md) — 完整构建、初始化与首次调用步骤
- [部署与运维](docs/guide/deployment.md) — Docker、一键安装、CLI 命令、PostgreSQL、环境变量与反向代理
- [核心概念与配置](docs/guide/concepts.md) — 上游、凭据继承、代理、模型名单与发布机制
- [路由、粘性与故障转移](docs/guide/routing.md) — 模型解析、粘性追踪、超时、重试与动态健康
- [用量与观测诊断](docs/guide/observability.md) — 统计视图、实时运行态与数据保留
- [Starlark 策略脚本](docs/policies/index.md) — 执行边界、[API 参考](docs/policies/reference.md)、[常见示例](docs/policies/examples.md) 与面向 AI 编写的 [`llms-starlark.txt`](docs/public/llms-starlark.txt)（站点索引见 [`llms.txt`](docs/public/llms.txt)）
- [数据面原生接口](docs/reference/data-plane.md) · [管理 API 概览](docs/reference/management-api.md)

## 本地开发

执行 `task --list` 查看全部任务，常用命令：

| 命令 | 用途 |
| --- | --- |
| `task backend:dev` | 从源码运行后端服务（默认 `127.0.0.1:8080`） |
| `task frontend:dev` | 启动前端 Vite 开发服务（通过 `RELAY_LEAF_DEV_BACKEND` 指定后端） |
| `task build '--' -UseExistingAssets` | 复用已有 `frontend/dist` 重新打包 Go 二进制 |
| `task check` | 依次运行后端测试、静态检查与前端类型检查 |
| `task generate` | 修改 ent Schema 后重新生成后端代码 |
| `task api:gen` / `task api:check` | 导出 OpenAPI 3.1 规范并生成前端类型 / 校验零漂移 |
| `task docs:dev` / `task docs:build` | 本地预览文档站 / 构建并检查站内死链 |

更多开发约定与接口契约见 [本地开发与文档协作](docs/development/contributing.md)、[OpenAPI 3.1 规范](api/openapi.json) 与 [管理 API 行为契约](api/management.md)。

## 许可证

本项目基于 [Apache License 2.0](LICENSE) 开源。
