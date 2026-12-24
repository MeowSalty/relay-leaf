# 本地开发与文档协作

本页面向希望参与 RelayLeaf 二次开发、源码调试或完善用户文档的开发者。

## 1. 仓库结构

```text
relay-leaf/
├── .github/      # CI、文档发布、二进制与容器镜像 Release 工作流
├── api/          # 管理 API OpenAPI 3.1 规范（openapi.json）与行为契约（management.md）
├── backend/      # Go 服务端模块（数据面、管理 API、ent Schema、Starlark 宿主、内嵌前端打包）
├── deploy/       # systemd 与 OpenRC 手动部署服务模板
├── docs/         # VitePress 用户文档站源码（本站点）
├── frontend/     # React 19 + TypeScript + Vite 7 + Tailwind CSS v4 管理台源码（含生成类型 src/api.generated.ts）
├── scripts/      # Linux / macOS 二进制一键安装与服务管理脚本（install.sh）
├── Dockerfile    # 多阶段多架构容器镜像构建定义
├── LICENSE       # Apache License 2.0 许可证
├── README.md     # 项目门面说明
└── Taskfile.yml  # 统一构建、开发、测试、API 生成与文档任务入口
```

各子目录均附有对应的工程约定文件（`backend/AGENTS.md`、`frontend/AGENTS.md`、`docs/AGENTS.md`），修改对应目录前建议先快速阅读。

## 2. 环境与依赖恢复

本地开发需已安装：
- **Go `1.26`**（项目 Task 命令固定 `GOTOOLCHAIN=local`）
- **Node.js `20.19+` 或 `22.12+`** 与 **`pnpm 10`**
- **[Task v3](https://taskfile.dev/)** 与 **PowerShell 7（`pwsh`）**

在仓库根目录恢复依赖：

```powershell
# 恢复后端 Go 模块与前端管理台依赖
task deps

# 如需本地预览或构建文档站，另行恢复文档依赖
task docs:deps
```

## 3. 常用开发与验证命令

执行 `task` 或 `task --list` 可列出全部任务。

::: tip 关于 PowerShell 下的 `'--'` 参数分隔符
在 PowerShell 中，若 `task` 是经 npm/pnpm 包装的 `task.ps1`，未加引号的 `--` 会被 PowerShell 解析消耗，因此示例统一写作 `'--'`；原生二进制 `task` 可直接使用 `--`。
:::

| 命令 | 说明 |
| --- | --- |
| `task backend:dev` | 从源码运行后端服务，缺省监听 `127.0.0.1:8080` |
| `task frontend:dev` | 在另一终端启动 Vite 开发服务器，访问 `/admin/`（可通过 `RELAY_LEAF_DEV_BACKEND` 指定后端地址） |
| `task build` | 构建前端并嵌入生成 `backend/relay-leaf`（Windows 为 `.exe`）；已有构建产物可加 `'--' -UseExistingAssets` |
| `task admin '--' init --username admin` | 从源码初始化开发库与首位管理员 |
| `task test` | 执行后端测试（`'--'` 后可指定定向包和用例，如 `task test '--' ./internal/gateway -count=1`） |
| `task vet` / `task frontend:check` | 后端 `go vet` / 前端 TypeScript 类型检查 |
| `task check` | 依次运行后端测试、`go vet` 与前端类型检查 |
| `task generate` | 修改 `backend/internal/database/ent/schema` 后重新生成 ent 代码 |
| `task api:gen` | 从后端导出 `api/openapi.json` 并生成前端类型 `frontend/src/api.generated.ts` |
| `task api:check` | 重新生成并校验 `api/openapi.json` 与 `frontend/src/api.generated.ts` 零漂移（与 CI `OpenAPI & TS Sync` 作业一致） |
| `task docs:dev` | 启动 VitePress 文档站热重载本地预览 |
| `task docs:build` | 构建文档站静态产物到 `docs/.vitepress/dist` 并执行死链检查 |
| `task docs:preview` | 本地预览 `docs/.vitepress/dist` 生产产物 |
| `sh scripts/install_test.sh` | 在 Linux 上验证安装脚本的状态提示，无需下载二进制或安装服务 |

### 定向运行 PostgreSQL 测试

默认 `go test` 仅运行 SQLite 用例；设置 `RELAY_LEAF_TEST_POSTGRES_DSN`（连接角色须具备 `CREATEDB` 权限，测试自动建库并回收）即可运行 PostgreSQL 定向测试：

```powershell
$env:RELAY_LEAF_TEST_POSTGRES_DSN = "postgres://postgres:replace-me@127.0.0.1:5432/postgres?sslmode=disable"
task test '--' ./internal/database -run '^TestMinimalAccess$/^postgres$' -count=1
```

## 4. 文档编写与同步更新规范

为了避免文档与代码逐渐脱节，修改代码或文档时请遵循 `docs/AGENTS.md` 中的约定：

1. **只写代码已实现的事实**：CLI 参数、环境变量、数据面端点、默认值与 Starlark 回调字段须对照 `backend/` 源码、`api/openapi.json` 与 `api/management.md` 核实；未实现能力不写入可用功能说明。
2. **代码与文档联动更新**：
   - 改动 `backend/cmd/relay-leaf/`（CLI / 环境变量 / 日志）→ 同步更新 [快速开始](/guide/quick-start)、[部署与运维](/guide/deployment) 与根目录 `README.md`；
   - 改动 `backend/internal/gateway/` 或 `database/`（端点 / 路由 / 超时 / 健康 / 观测）→ 同步更新 [数据面原生接口](/reference/data-plane)、[核心概念与配置](/guide/concepts)、[路由、粘性与故障转移](/guide/routing) 或 [用量与观测诊断](/guide/observability)；
   - 改动 `backend/internal/policy/` 或 `recovery/` → 同步更新 [Starlark 策略脚本](/policies/) 章节；
   - 改动 `backend/internal/management/` 路由或 Schema 后运行 `task api:gen` 同步 `api/openapi.json` 与 `frontend/src/api.generated.ts`（提交前用 `task api:check` 校验零漂移）；若涉及接口分组、错误语义或行为契约，同步更新 `api/management.md` 与 [管理 API 概览](/reference/management-api)。
3. **脱敏与构建验收**：示例严禁包含真实密钥或生产内网地址；提交前运行 `task docs:build` 确认零死链与编译通过。

## 5. GitHub Pages 自动部署

仓库已内置 `.github/workflows/docs.yml`，在 `docs/**` 推送到 `main` 分支（或手动触发 `workflow_dispatch`）时自动构建并发布到 GitHub Pages：

- **默认项目页模式**：自动将站点路径 `VITEPRESS_BASE` 设为 `/<仓库名>/`；
- **自定义根域名模式**：在 GitHub 仓库的 **Settings → Secrets and variables → Actions → Variables** 中新增变量 `DOCS_BASE`，值为 `/` 即可。

## 6. 发布前检查

发布工作流从 `vX.Y.Z` 或带预发布后缀的 Git 标签取得程序版本并生成 Release 草稿。发布前请逐项核实以下内容。

1. **清理临时兼容代码。** 在仓库根运行 `git grep -n -F 'COMPAT(' -- ':!*.md'`，逐项核对退出条件。到期后连同专用测试、说明一起清理，保留对当前行为的验证。没有匹配时 Git 返回 `1`。
2. **核对数据库支持范围。** 以目标提交的 `database.CurrentSchemaVersion` 为准。冻结首个正式基线时，保存该版本 SQLite 和 PostgreSQL 的结构与合成测试样本。涉及升级时，分别对照同引擎新库检查升级结果，验证失败后的恢复路径。
3. **复核发布说明。** 写明数据库版本、可直接升级的起始版本、备份责任和回退步骤。若有废弃字段、数据清理或兼容入口移除，列出影响和升级前需要完成的操作。

临时兼容分支的注释应交代引入时间、适用范围、原因及退出条件。例如，旧客户端仍在支持期内时可这样标注。

```go
// COMPAT(since=YYYY-MM-DD, remove_when=停止支持只发送旧字段的客户端): 接受旧字段名，供这些客户端完成升级。
```

有确定的移除版本时可以用 `remove_after=<发布标签>` 替代 `remove_when`。长期的供应商协议适配和受支持数据库版本所需的迁移路径各自按支持范围维护。
