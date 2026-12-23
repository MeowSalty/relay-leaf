# RelayLeaf 用户文档目录规则

本目录存放面向**自部署者、使用者与开源贡献者**的 VitePress 用户文档站源码，随主代码仓一并维护，不打包进 Go 服务端二进制。

## 1. 文档边界与分工

| 位置 | 受众 | 职责与内容边界 |
| --- | --- | --- |
| `docs/`（本目录） | 自部署者、网关管理员、策略脚本作者 | 部署、配置、概念说明、Starlark 策略手册、数据面与管理 API 使用参考、本地开发指引 |
| 根 [README.md](../README.md) | 首次打开仓库的读者 | 2 屏左右的开源项目门面：定位、核心能力、快速启动、文档导航与常用开发入口；不堆砌长篇参数细节 |
| `design/`（独立本地设计仓） | 核心设计与实现协作者 | 内部架构契约、未决取舍、阶段停点与验收风险；**禁止**将内部设计草稿或讨论过程直接复制到 `docs/` |
| `api/openapi.json` + `api/management.md` | 前后端与外部集成契约共享方 | `api/openapi.json` 为由后端导出的 OpenAPI 3.1 机器可读 Schema（端点、DTO、`marks`、错误与安全方案）；`api/management.md` 维护行为、安全、并发、运行态与 Starlark 契约；`docs/reference/management-api.md` 只做面向使用者的概览与索引，不逐字段重复维护 |
| `backend/AGENTS.md` / `frontend/AGENTS.md` | 目录内开发者与 AI 代理 | 各自工程的工具链、实现约定与定向测试方式 |

> 本文件（`docs/AGENTS.md`）已在 `.vitepress/config.mts` 中通过 `srcExclude` 排除，不会被编译为线上网页。

## 2. 权威来源与真实性原则

1. **以已实现代码为唯一用户文档事实**：用户文档只写当前代码**已经实现并可运行**的行为、参数、默认值、上限与错误码。规划中或未实现能力不得冒充可用功能写入正文；确需说明边界时，明确标注为“当前不支持”或“不在当前版本范围内”。
2. **禁止口头记忆参数**：涉及 CLI 参数、环境变量、HTTP 端点、错误码、默认 TTL/上限或 Starlark 回调字段时，必须对照 `backend/` 代码、`api/openapi.json` 或 `api/management.md` 核对后再修改。
3. **安全与脱敏示例**：文档中所有密钥、凭据、DSN 密码、代理口令必须使用明显占位符（如 `<gateway-key>`、`<upstream-api-key>`、`replace-me`），严禁写入真实密钥或内网真实地址。

## 3. 代码变更与文档联动更新清单

当主仓库发生以下改动时，应在同一任务或紧随其后的收尾中同步更新对应用户文档：

| 代码改动范围 | 需要核对与更新的文档 |
| --- | --- |
| `backend/cmd/relay-leaf/`（CLI 子命令、Flag、退出码、环境变量） | `docs/guide/quick-start.md`、`docs/guide/deployment.md`、`docs/public/llms.txt`、`docs/public/llms-starlark.txt`、根 `README.md` |
| `backend/internal/database/`（数据库配置、路由字段、超时/重试/代理/观测上限） | `docs/guide/deployment.md`、`docs/guide/concepts.md`、`docs/guide/routing.md`、`docs/guide/observability.md` |
| `backend/internal/gateway/`（数据面端点、认证载体、模型发现、粘性、动态健康、隔离） | `docs/reference/data-plane.md`、`docs/guide/routing.md`、`docs/guide/concepts.md` |
| `backend/internal/policy/`、`backend/internal/recovery/`（Starlark 钩子、`ctx` 字段、返回值、预算、恢复记忆） | `docs/policies/index.md`、`docs/policies/reference.md`、`docs/policies/examples.md`、`docs/public/llms-starlark.txt`、`frontend/src/policy-assist.ts` |
| `backend/internal/management/`、`api/openapi.json`、`api/management.md`（管理接口分组、Schema、错误格式、鉴权、状态语义） | `docs/reference/management-api.md`、`docs/guide/concepts.md` |
| `frontend/`（构建要求、`/admin/` 入口或核心配置流程变化） | `docs/guide/quick-start.md`、`docs/development/contributing.md`、根 `README.md` |
| `Taskfile.yml`（构建/开发任务调整） | `docs/development/contributing.md`、根 `README.md` |
| `docs/` 页面增删或重命名 | `docs/.vitepress/config.mts`、`docs/public/llms.txt`、根 `README.md` |

## 4. 写作风格与视觉规范

1. **语言与术语**：正文使用简体中文，技术专有名词与配置键保留英文原词（如 `Gateway Key`、`Upstream`、`Request Profile`、`Starlark`、`SSE`、`SQLite`、`PostgreSQL`、`TTFB`、`TTFT`），与内嵌管理界面保持一致。产品展示名统一写作 RelayLeaf（正文不加反引号）；仓库目录、源码路径、CLI 二进制与命令、默认文件名保持 `relay-leaf`（代码语境加反引号），环境变量前缀保持 `RELAY_LEAF_*`。
2. **文风克制直接**：先给结论、命令或最小可运行配置，再解释原理与边界；不做营销化措辞。
3. **结构清晰**：
   - 并列参数、环境变量、端点列表与返回字段统一使用 Markdown 表格。
   - 重要边界、破坏性前提或易踩坑行为使用 VitePress 提示块（`::: tip` / `::: warning` / `::: danger` / `::: info`），避免连续堆叠多个提示块。
   - Starlark 代码块统一标记为 `python` 语言以获得完整高亮；需要区分 Windows 与 Linux/macOS 命令时，使用 VitePress `::: code-group` 分组。
4. **视觉一致性**：文档站配色与品牌标（`.vitepress/theme/custom.css`、`public/*.svg`）沿用管理台（`frontend/src/styles.css`）的「暖纸砂岩浅色 / 深炭深色 + 深墨主按钮 + 松绿强调色」体系，调整品牌样式时保持两侧一致。

## 5. 目录、导航与开源发布配置

- 新增或重命名页面时，同步更新 `docs/.vitepress/config.mts` 中的 `sidebar`（必要时更新 `nav`）并检查页内交叉链接。
- 依赖与锁文件：`docs/package.json` 与 `docs/pnpm-lock.yaml` 纳入版本控制；`docs/node_modules/`、`docs/.vitepress/cache/`、`docs/.vitepress/dist/` 由 `docs/.gitignore` 忽略。
- 仓库与发布配置：`docs/.vitepress/config.mts` 已配置 `MeowSalty/relay-leaf` 的 `socialLinks` 与 `editLink`；GitHub Pages 部署由 `.github/workflows/docs.yml` 驱动，项目页默认将 `VITEPRESS_BASE` 设为 `/<repo-name>/`，若后续绑定自定义根域名，在仓库 Settings → Variables 中新增 `DOCS_BASE=/` 即可。

## 6. 本地预览与修改验收

所有文档改动提交前，应在仓库根目录执行以下最小检查（首次运行前先执行 `task docs:deps`）：

```powershell
task docs:build
```

- `task docs:build` 会执行 VitePress 静态构建与**站内死链检查**；任何无效内部链接或语法错误都会导致构建失败。
- 改动主题样式、首页布局或新增大量表格/代码块时，另运行 `task docs:dev`（或 `task docs:preview`）并在浏览器同时检查**浅色与深色模式**下的排版、搜索框与窄屏可读性。
