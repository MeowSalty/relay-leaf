# Starlark 策略入门与执行边界

RelayLeaf 内置基于 Go `starlark-go` 的进程内策略宿主。当你遇到特定上游的字段兼容问题、需要自定义请求清洗、按上游错误正文修复参数重试，或者结合实时健康指标动态隔离异常节点时，可以直接在管理台编写 Starlark 脚本，无需修改和重新编译网关源码。

::: tip 什么是 Starlark？
Starlark 是源自 Bazel 的类 Python 确定性配置与脚本语言。语法与 Python 高度相似，但天生移除了文件 I/O、网络访问、无限循环与不可控副作用，非常适合作为网关内嵌的安全规则引擎。
:::

## 1. 职责边界：程序掌控流程，脚本提供计算

在 RelayLeaf 中，策略脚本**不接管**网络发送、真实休眠等待或重试循环：
- **脚本负责**：按需读取只读上下文 `ctx`，计算并返回结构化修改建议或控制意图（如修改请求头/请求体、申请预提交缓冲、建议重试或切换候选、安装隔离、读写恢复记忆）；
- **网关程序负责**：严格校验返回值的结构、范围、安全与许可（如 `allow_retries`、`max_attempts`、60s 累计等待上限、保护头白名单等），再执行真实的出站发送、等待或切换。

如果某份策略没有定义当前窗口的钩子函数，或返回 `None` / `{}`，网关直接按默认路径继续。

## 2. 挂接位置与有序多策略执行

同一份策略源码可以被复用挂接到三个对象层级，每个对象通过有序数组 `policy_bindings` 最多挂接 **`8` 份策略**（单条请求路径最多 `8 + 8 + 8 = 24` 份，同一对象内不可重复绑定同一 `policy_id`）：

```json
[
  { "policy_id": "1", "enabled": true, "recovery_memory": false },
  { "policy_id": "2", "enabled": true, "recovery_memory": true }
]
```

各阶段严格按**正向挂接顺序**依次执行（响应阶段不逆序）：

| 阶段 | 触发钩子 | 执行顺序 |
| --- | --- | --- |
| **入口请求准备**（每请求一次，路由选目标之前） | `prepare_request`（`scope == "entry"`） | `Request Profile` 策略（`E1 → E2 → ...`） |
| **目标请求准备**（每次出站尝试前，选定目标之后） | `prepare_request`（`scope == "target"`） | `Upstream` 策略 → `Credential` 策略（`U1 → ... → C1 → ...`） |
| **响应头 / 响应体 / SSE 帧 / 尝试结果** | `response_headers`、`response_body`、`response_frame`、`attempt_result` | `Request Profile` → `Upstream` → `Credential`（`E1 → ... → U1 → ... → C1 → ...`） |

**多策略串联与冲突规则**：
- **串联生效**：前一份策略修改的 `headers`、`query`、`body` 或 `model`，会作为下一份策略的输入；在 `response_frame` 中返回 `{"body": {"drop": True}}` 会丢弃该帧并跳过本帧后续策略；
- **保守合并**：多份策略在 `response_headers` 中同时申请 `buffer` 时，取 `min(max_bytes)` 且所有策略都为 `allow_passthrough: True` 才允许回退透传；
- **冲突即停**：同一尝试内多份策略（或跨窗口）同时提出 `continue` 或 `repair` 时，提案必须完全一致；出现冲突立即中止并报 `502 policy_failure`。

## 3. 沙箱隔离与语言限制

为保证数据面稳定与安全，策略宿主施加以下确定性限制：

- **零外部模块**：不注入任何外部库（无 `json`、`re`、`time`、`http`、`open` 等模块）；JSON 解析与编码直接通过 `ctx.*_json()` 与 `{"json": ...}` 返回值完成；
- **可用内置能力**：仅提供标准 Starlark Universe 常量与内置函数（`None`、`True`、`False`、`abs`、`all`、`any`、`bool`、`bytes`、`chr`、`dict`、`dir`、`enumerate`、`fail`、`float`、`getattr`、`hasattr`、`hash`、`int`、`len`、`list`、`max`、`min`、`ord`、`range`、`repr`、`reversed`、`sorted`、`str`、`tuple`、`type`、`zip` 及字符串/列表/字典标准方法）；`print(...)` 为静默空操作；
- **禁止语法**：禁止 `load(...)`、禁止 `while` 循环（请用有界 `for ... in range(...)`）、禁止递归、禁止顶层 `if`/`for` 与全局变量重赋值；
- **单次调用完全无状态**：每次钩子调用都会重新初始化模块级全局变量，不能用顶层列表/字典在请求间传值；跨请求记忆必须使用显式开启的 [`recovery_memory`](/policies/reference#_4-恢复记忆-recovery-memory)；
- **管理台行级校验**：保存策略源码时服务端立即编译校验，语法错误或钩子签名不合法会拒绝保存并返回 1-based `line` / `column`，管理台内嵌代码编辑器会直接定位高亮。

## 4. 资源预算与硬上限

| 资源项 | 单次钩子调用上限 | 单执行单元累计上限（同阶段多策略共享） | 说明 |
| --- | --- | --- | --- |
| 策略源码体积 | `128 KiB`（UTF-8） | — | 保存编译时检查 |
| 执行步数（Steps） | `100,000` 步 | `400,000` 步 | 编译初始化同样受 `100,000` 步限制 |
| 输入读取字节（`InputBytes`） | `256 KiB` | `1 MiB` | 包含 `ctx` 结构与按需调用的正文视图 |
| 输出返回字节（`OutputBytes`） | `256 KiB` | `1 MiB` | 包含返回的头、查询串、正文、修复、隔离与记忆 |
| 墙钟超时（`WallTime`） | `250 ms` | `500 ms` | 编译初始化同样受 `250 ms` 限制 |
| JSON/值最大嵌套深度 | `48` 层 | — | 适用于 `ctx.*_json()` 与返回值编码 |
| 预提交 `buffer.max_bytes` | `1 B`–`256 KiB` | — | 预提交等待总时长上限 `5 s` |
| 单条 SSE 帧大小 | `1 MiB` | — | 超出限制时失败 |
| `continue.delay_ms` | `0`–`30,000 ms` | `60,000 ms`（单请求总计） | 与内置同目标重试共享 `60 s` 纯等待预算 |
| `isolate.duration_ms` | `1`–`3,600,000 ms`（1h） | — | `reason` 长度 `1`–`64` 字节 |
| 恢复记忆单条 / 进程总量 | `4 KiB` / 条 | `2048` 条 / `4 MiB` / 默认 `30 min` TTL | 仅进程内有效；TTL 可在「系统设置 → 目录与路由」热调（`60`–`86400` 秒） |

::: info 关于执行单元预算归因
入口 `prepare_request`、每次尝试的目标 `prepare_request`、以及每个响应/帧/尝试窗口各自拥有一份共享的 `UnitBudget`（`400,000` 步 / `1 MiB` 输入 / `1 MiB` 输出 / `500 ms`）。超出累计预算时，观测诊断会归因到对应阶段作用域，而非简单怪罪链条上最后一份策略。
:::

## 5. 本地离线校验与 AI 辅助编写

除了在管理台直接编辑并触发服务端行级编译校验外，RelayLeaf 还提供两类辅助工具：

### 本地 CLI 离线检查与模拟

无需启动数据库或网关服务，可直接通过二进制在本地完成编译检查和单窗口真实宿主模拟：

```bash
# 检查语法、钩子签名与编译期预算（支持 --json 或用 "-" 从 stdin 读取）
relay-leaf policy check ./my_policy.star

# 使用 JSON 夹具在真实宿主中模拟单个窗口执行，输出结构化返回值与预算消耗
relay-leaf policy test ./my_policy.star --window prepare_request --input ./fixture.json
```

完整参数、夹具字段与退出码约定见 [部署与运维 — `policy check / policy test`](/guide/deployment#policy-check-policy-test-—-离线策略校验与模拟)。

### 让 AI 准确编写 RelayLeaf Starlark 策略

Starlark 虽与 Python 高度相似，但缺少 `import`/`while`/`set`/`is`/f-string 且对 `ctx` 只读视图和返回值有严格原子校验。为了让大模型一次性写出可直接编译运行的策略，文档站随静态资源发布了面向 LLM 的高密度规范文件：

- **[llms-starlark.txt](/llms-starlark.txt)**：专为 AI 编写 Starlark 策略整理的权威规范，包含硬性禁区清单、5 窗口完整 `pyi` 类型签名、受保护字段、硬上限、5 个可直接编译的实战配方与输出前自检清单；
- **[llms.txt](/llms.txt)**：RelayLeaf 文档站全局索引，便于外部 AI 工具快速发现策略规范与运维参考。

在向任意 AI 助手提问时，可将 `llms-starlark.txt` 的内容或线上链接连同你的上游报错样本一并提供，并在生成后用 `relay-leaf policy check` / `policy test` 验收。

## 下一步

- 查阅完整的钩子签名、`ctx` 属性权限矩阵、返回值结构与恢复记忆机制：[生命周期与 API 参考](/policies/reference)
- 直接参考可直接复用的 Starlark 编写范例：[常见策略示例](/policies/examples)
