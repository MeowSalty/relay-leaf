# 快速开始

本指南带你从源码构建 RelayLeaf，初始化首个管理员账号、启动服务，并在管理台完成第一个上游接入与 API 调用测试。

::: tip 使用 Docker 或预编译二进制直接部署
首次发布前请按下文从源码构建。目标版本发布后，也可以使用[官方 Docker 镜像](./deployment.md#docker-部署)，或在 Linux / macOS 上使用[一键安装脚本](./deployment.md#二进制一键安装与服务管理)。
:::

## 环境要求

从源码构建内嵌管理界面的单文件二进制，需要本机具备：

| 工具 | 要求版本 | 说明 |
| --- | --- | --- |
| **Go** | `1.26` | 构建后端服务（`GOTOOLCHAIN=local`） |
| **Node.js** | `20.19+` 或 `22.12+` | 仅用于构建管理界面静态资源，运行时不需要 |
| **pnpm** | `10.x` | 安装与构建前端依赖 |
| **Task**（可选） | `v3` | 仓库提供 [Taskfile.yml](https://taskfile.dev/) 简化常用命令 |
| **PowerShell 7（`pwsh`）** | `7.x` | 仓库内嵌构建脚本 `backend/build-admin.ps1` 使用 PowerShell |

::: tip 运行时零 Node 依赖
编译完成后，部署到目标机器时只需要单个 `relay-leaf` 可执行文件；SQLite 驱动为纯 Go 实现（`modernc.org/sqlite`），无需额外安装 CGO 或系统级 SQLite 库。
:::

## 第一步：构建单文件二进制

::: code-group

```powershell [Windows / Task（推荐）]
# 1. 恢复前后端锁定依赖
task deps

# 2. 构建前端并打包为带 /admin/ 管理台的单文件二进制
task build
```

```bash [Linux / macOS（手动构建）]
# 1. 构建前端静态资源到 frontend/dist
cd frontend
pnpm install --frozen-lockfile
pnpm run build

# 2. 复制静态资源到后端嵌入目录并编译（带上 -tags adminweb）
cd ../backend
rm -rf internal/adminweb/dist
cp -r ../frontend/dist internal/adminweb/dist
GOTOOLCHAIN=local go build -tags adminweb -o ./relay-leaf ./cmd/relay-leaf
```

:::

构建成功后，会在 `backend/` 目录生成带内嵌管理界面的可执行文件（Windows 为 `backend/relay-leaf.exe`，Linux/macOS 为 `backend/relay-leaf`）。

::: info 提示
若未传入 `-tags adminweb` 编译，服务仍会正常运行数据面与 `/api/admin/v1/` 接口，但访问 `/admin/` 页面时会返回 `503`（提示管理台静态资源未嵌入）。
:::

## 第二步：初始化首个管理员

首次启动前，需要通过本地 CLI 创建数据库结构与首位管理员账号。密码从终端安全读取（不回显）：

::: code-group

```powershell [使用 Task]
task admin '--' init --username admin
```

```bash [直接运行二进制]
./backend/relay-leaf admin init --username admin
```

:::

按提示输入管理员密码（1–1024 字节单行 UTF-8 字符串）后，终端输出 `initialized` 即表示初始化完成。

- 使用 `task admin` 时，默认在 `backend/` 目录下创建 `backend/relay-leaf.db`；
- 直接运行二进制时，默认在**当前工作目录**创建 `relay-leaf.db`（可通过环境变量 `RELAY_LEAF_SQLITE_PATH` 自定义路径）。

## 第三步：启动服务

::: code-group

```powershell [使用 Task]
task run '--' --listen 127.0.0.1:8080
```

```bash [直接运行二进制]
./backend/relay-leaf serve --listen 127.0.0.1:8080
```

:::

看到标准输出打印：

```text
Listening on 127.0.0.1:8080
```

服务即已就绪。此时在浏览器打开 `http://127.0.0.1:8080/admin/`，使用刚创建的管理员账号登录。

## 第四步：在管理台完成首次接入

登录后，推荐按以下最短路径配通一条可用链路：

1. **新建上游与凭据**：
   - 填写上游的公共默认地址（例如 `https://api.openai.com`、`https://api.anthropic.com` 或 `https://generativelanguage.googleapis.com`）；
   - 按需启用原生接口（`openai` / `anthropic` / `gemini`），确认默认认证方式和各接口端点路径；
   - 在同一页面添加至少一份上游凭据，粘贴你的上游 API Key，勾选适用接口（默认继承上游该接口的认证方式），并为其配置可用模型。
   - 如果上游要求指定项目、工作区或接口版本，在该接口的「模型目录 → 高级设置」中填写[额外请求头或查询参数](/guide/concepts#上游模型列表请求参数)。通常可以留空。
   - 点击「刷新预览」检查上游返回的模型。选择「全部目录」或按需勾选、排除、设置正则。看到「待随凭据保存」后，点击「创建上游接入」即可一并保存预览目录和筛选规则。「自动更新」可按需开启。
   - 只想维护手工名单时，保留「不使用目录」，手动录入模型或在预览中点击「手动保留」。获取失败也可以继续创建。
2. **建立请求配置（Request Profile）**：
   - 配置目标选择范围（允许刚才创建的上游与凭据）；
   - 若希望直接透传上游原生模型名，设置**原生模型直通模式**（`native_passthrough_mode`）：多异构上游推荐使用 `credential_models`（仅按各凭据已采纳模型名单精准路由，与 `/v1/models` 严格对齐），单上游、同构上游池或动态后缀模型可使用 `any`（不查名单直接透传）；若希望严格统一对外模型名，保持默认 `disabled` 并在「公开模型」中登记公开模型与映射规则。
3. **发放 Gateway Key**：
   - 为该请求配置创建一把 Gateway Key，复制生成的密钥材料（`<gateway-key>`）。

::: tip 一步到位（管理 API 最小接入）
如果通过自动化脚本初始化，管理 API 也提供了原子接口 `POST /api/admin/v1/minimal-access`，可在单个事务内同时创建上游、凭据、请求配置与 Gateway Key。
:::

## 第五步：发起首次测试请求

将客户端或 SDK 的 Base URL 指向 `http://127.0.0.1:8080`，认证密钥替换为刚才生成的 `<gateway-key>`：

::: code-group

```bash [OpenAI Chat Completions]
curl http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer <gateway-key>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o-mini",
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

```bash [Anthropic Messages]
curl http://127.0.0.1:8080/v1/messages \
  -H "X-Api-Key: <gateway-key>" \
  -H "Anthropic-Version: 2023-06-01" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "claude-3-5-sonnet-latest",
    "max_tokens": 128,
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

```bash [Gemini generateContent]
curl "http://127.0.0.1:8080/v1beta/models/gemini-2.5-flash:generateContent" \
  -H "X-Goog-Api-Key: <gateway-key>" \
  -H "Content-Type: application/json" \
  -d '{
    "contents": [{"parts": [{"text": "Hello"}]}]
  }'
```

```bash [查询可用模型列表]
curl http://127.0.0.1:8080/v1/models \
  -H "Authorization: Bearer <gateway-key>"
```

:::

请求完成后，回到 `/admin/` 的**明细观测**页面，即可查看本次请求的模型、目标上游、耗时、Token 用量与尝试明细（实时渠道健康与冷却/隔离位于**运行概览**，多周期趋势与排行位于**统计分析**）。如需在线调整留存周期、目录刷新、动态健康门槛或临时切换日志级别，可前往侧栏**系统管理 → 系统设置**。

## 下一步

- 准备投入长期运行或使用 PostgreSQL？阅读 [部署与运维](/guide/deployment)。
- 想深入掌握上游/凭据/模型/请求配置的组合方式？阅读 [核心概念与配置](/guide/concepts)。
- 需要配置故障转移、粘性会话或动态健康分层？阅读 [路由、粘性与故障转移](/guide/routing)。
