# relay-leaf

单实例 AI API 网关。Go 服务承载管理 API、原生协议转发和内嵌中文管理界面；默认使用 SQLite，也支持 PostgreSQL。可用入口及运行参数见[后端工作说明](backend/AGENTS.md)。

## 本地构建与启动

需要已安装的 Go 1.26、Node.js 22.12 以上兼容版本、pnpm 10.34.5、[Task 3](https://taskfile.dev/) 和 PowerShell 7（`pwsh`）。Task 入口已在 Windows 原生环境验证；内嵌构建沿用 PowerShell 脚本。Node 仅用于构建管理界面，部署运行只需要编译后的 Go 程序。

在仓库根的 PowerShell 中运行：

```powershell
task deps
task build
task admin '--' init --username admin
task run '--' --listen 127.0.0.1:8080
```

初始化从终端读取密码，不回显。后端 Task 任务统一在 `backend/` 执行，默认数据库为 `backend/relay-leaf.db`，从仓库子目录调用 Task 也使用同一位置。直接运行二进制时，默认数据库仍取决于当前工作目录。初始化完成后在浏览器打开 [管理界面](http://127.0.0.1:8080/admin/)，登录并建立接入。

`task build` 调用 `backend/build-admin.ps1` 构建前端并将静态资源嵌入 `backend/relay-leaf.exe`（Windows）或 `backend/relay-leaf`。已完成前端构建时可执行 `task build '--' -UseExistingAssets`。`task build '--' -OutputPath "C:/output/relay-leaf.exe"` 可指定输出文件，父目录须存在，相对路径以 `backend/` 为基准；自定义产物需按实际路径运行，`task run` 使用默认产物。未嵌入网页的开发构建仍提供 API，管理网页入口会明确返回不可用。

## 数据库与配置

通过 `RELAY_LEAF_SQLITE_PATH` 指定 SQLite 文件，父目录须存在。PostgreSQL 使用 `RELAY_LEAF_DB_ENGINE=postgres` 以及 `RELAY_LEAF_POSTGRES_DSN`，连接参数和测试约定见[后端说明](backend/AGENTS.md)。已有开发库与当前结构不兼容时程序保留原库并报错，可显式选择新的空库初始化。

`serve` 进程默认以 `info` 级别、`text` 格式向 `stderr` 输出 `log/slog` 结构化日志，可通过 `RELAY_LEAF_LOG_LEVEL`/`--log-level`（`debug`/`info`/`warn`/`error`）、`RELAY_LEAF_LOG_FORMAT`/`--log-format`（`text`/`json`）与 `RELAY_LEAF_LOG_SOURCE`（`true`/`false`）调整；`admin` 子命令不输出结构化日志。

接入需分别声明原生接口地址与端点、上游认证方式、凭据可用模型及请求配置的目标选择。未登记模型直通需显式启用；空模型范围不会自动授予模型访问。

管理客户端与服务端遵循同一份[管理 API 约定](api/management.md)。保存结果与运行应用结果分别报告；提交未知时先查询核实，客户端不自动重发创建操作。

## 开发入口

执行 `task` 或 `task --list` 查看任务，`task --dry build` 预览命令。Task 的 Go 命令固定 `GOTOOLCHAIN=local`，依赖恢复只下载项目依赖；`task build` 和检查任务要求已执行 `task deps`。

示例将参数分隔符写为 `'--'`，兼容 PowerShell 中经 pnpm/npm 安装的 `task.ps1` 包装；未加引号的 `--` 会被 PowerShell 消耗。直接调用原生 Task 可用普通 `--`。

| 命令 | 用途 |
| --- | --- |
| `task backend:dev` | 从源码运行后端 API，缺省监听 `127.0.0.1:8080` |
| `task frontend:dev` | 在另一个终端启动 Vite，访问其输出地址下的 `/admin/` |
| `task frontend:build` | 类型检查并生成 `frontend/dist/` |
| `task test` | 执行整个后端模块测试 |
| `task vet` / `task frontend:check` | 后端静态检查 / 前端类型检查 |
| `task check` | 依次运行后端测试、go vet、前端类型检查 |
| `task generate` | 修改 ent Schema 后更新生成代码 |
| `task admin '--' status` | 核实当前数据库初始化状态 |
| `task admin '--' recover --username admin` | 显式重置指定已有管理账号密码 |

`test` 和 `vet` 在 `'--'` 后接收完整参数，取代默认的 `./...`，例如定向验证 SQLite 最小接入：

```powershell
task test '--' ./internal/database -run '^TestMinimalAccess$/^sqlite$' -count=1
```

PostgreSQL 测试须显式设置 `RELAY_LEAF_TEST_POSTGRES_DSN`，再将上述子测试选择改为 `postgres`；未设置时相应测试跳过。连接角色及独立测试库回收约定见后端说明。`task check` 用于需要整项目检查的场景，日常修改按影响范围选择定向任务。

- [后端命令、生成与数据库验证](backend/AGENTS.md)
- [前端开发、构建与组件约定](frontend/AGENTS.md)
- [管理 API 的端点、字段与错误](api/management.md)

前端开发服务器通过 `RELAY_LEAF_DEV_BACKEND` 指定后端地址，默认转发到 `http://127.0.0.1:8080`。依赖、构建与测试均使用项目内的锁定版本。
