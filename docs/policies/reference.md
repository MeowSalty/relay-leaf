# 生命周期与 API 参考

本页完整列出 RelayLeaf Starlark 策略宿主支持的钩子函数、`ctx` 只读上下文结构、返回值规范及跨请求恢复记忆接口。

::: tip 面向 AI 助手的精简规范
如果你希望让大模型直接编写或审查 RelayLeaf Starlark 策略，建议直接提供面向 LLM 优化的纯文本规范 [llms-starlark.txt](/llms-starlark.txt)（含完整 `pyi` 类型签名、禁区清单与可编译配方）。
:::

## 1. 支持的 5 个钩子函数

每份策略源码必须至少定义以下 5 个顶层函数之一，且**必须且仅接收 1 个必填位置参数**（`def <hook>(ctx):`，不得有默认值、`*args` 或 `**kwargs`）：

| 钩子名称 | 触发时机 | 典型用途 |
| --- | --- | --- |
| `prepare_request(ctx)` | 入口准备（路由前，`scope == "entry"`）与目标准备（每次出站尝试前，`scope == "target"`） | 清理/补齐请求 JSON、按上游调整字段、改写请求头/查询参数、改写模型名、读取历史修复记忆 |
| `response_headers(ctx)` | 收到上游 HTTP 响应头后（`status != 101`） | 修改非保护响应头、为错误或目标响应申请预提交缓冲（`buffer`）、直接决定故障转移或隔离 |
| `response_body(ctx)` | 非 SSE、非二进制响应且在 `response_headers` 中成功申请预提交缓冲后 | 检查或改写完整响应体、按错误正文生成 `repair` 与 `continue` 计划 |
| `response_frame(ctx)` | SSE 响应的每个完整事件帧（申请 `buffer` 时处于预提交窗口；否则在流式交付期间逐帧触发） | 过滤/改写/丢弃单个 SSE 帧；预提交阶段可基于错误帧触发 `repair` 或 `continue` |
| `attempt_result(ctx)` | 每次尝试结束前（含连接前传输失败、无缓冲响应及缓冲处理后） | 统一处理传输失败、执行最终 `continue` / `isolate` / `confirm_memory` 决策 |

::: warning 重要限制
- **二进制响应**（`audio/*`、`image/*`、`video/*`、`application/octet-stream`）跳过 `response_body`，其余窗口仍正常触发。
- **SSE 提交后**：一旦 SSE 响应头已提交给客户端，在后续 `response_frame` 中返回 `continue` 或 `repair` 属于非法输出，会立即中断流式交付。
- **调试报错**：调用 `fail("说明")` 会中止当前钩子（`prepare_request` 返回 `400 policy_failure`，响应窗口返回 `502 policy_failure`）。常规响应隐藏具体文案，仅在 Request Profile 开启 `save_policy_error_text: true` 时将脱敏截断后的文本写入诊断记录。
:::

## 2. `ctx` 上下文对象与权限矩阵

`ctx` 及其直接挂载的字段（`facts`、`headers`、`query`、`previous_failure`、`continue_plan`、`runtime_health`、`memory` 等）均为**深度冻结只读对象**，原地修改会直接触发运行错误；若需加工列表或字典，请先拷贝（如 `list(ctx.headers.get("x-trace", []))`）。

与之不同，`ctx.json()`、`ctx.replay_json()`、`ctx.final_json()`、`ctx.previous_json()` 按需懒解析并返回**全新可变的字典/列表**，可直接原地增删键后再随 `{"body": {"json": data}}` 返回。

### 各窗口 `ctx` 可用成员

| `ctx` 成员 | 类型 | `prepare_request`（entry） | `prepare_request`（target） | `response_headers` | `response_body` | `response_frame` | `attempt_result` |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `ctx.window` | `str` | `"prepare_request"` | `"prepare_request"` | `"response_headers"` | `"response_body"` | `"response_frame"` | `"attempt_result"` |
| `ctx.facts` | 只读 `dict` | 入口事实 | 入口事实 + 尝试进度 | 响应事实 | 响应事实 | 响应事实 | 响应或传输失败事实 |
| `ctx.headers` | 只读 `dict[str, list[str]]` | 可读 / 返回可改 | 可读 / 返回可改 | 可读 / 返回可改 | 只读 | 只读 | 只读（传输失败为 `{}`） |
| `ctx.query` | 只读 `dict[str, list[str]]` | 可读 / 返回可改 | 可读 / 返回可改 | 不存在 | 不存在 | 不存在 | 不存在 |
| `ctx.text()` / `ctx.json()` | `() -> (val, err)` | 当前请求体 | 当前请求体 | 不存在 | 缓冲后的响应体 | 单条 SSE 帧（`json()` 解析 `data:`） | 缓冲后的响应体（未缓冲时报错） |
| `ctx.replay_text()` / `ctx.replay_json()` | `() -> (val, err)` | 不存在 | 不存在 | 目标准备前的请求体 | 目标准备前的请求体 | 目标准备前的请求体 | 目标准备前的请求体 |
| `ctx.final_text()` / `ctx.final_json()` | `() -> (val, err)` | 不存在 | 不存在 | 本次实际出站请求体 | 本次实际出站请求体 | 本次实际出站请求体 | 本次实际出站请求体 |
| `ctx.previous_text()` / `ctx.previous_json()` | `() -> (val, err)` | `(None, err)` | 第 `>= 2` 次尝试的上次出站体（`<= 2 MiB`） | 同左 | 同左 | 同左 | 同左 |
| `ctx.previous_failure` | 只读 `dict \| None` | `None` | 首次为 `None`，重试为上次失败事实 | 同左 | 同左 | 同左 | 同左 |
| `ctx.continue_plan` | 只读 `dict \| None` | 不存在 | 不存在 | 已累计的续试计划或 `None` | 同左 | 同左 | 同左 |
| `ctx.runtime_health` | 只读 `dict \| None` | `None` | 目标健康视图或 `None` | 同左 | 同左 | 同左 | 同左 |
| `ctx.memory` / `ctx.target_memory` / `ctx.pending_memory` | 只读值或 `None` | 仅开启 `recovery_memory` 可用 | 同左 | 同左 | 同左 | 同左 | 同左 |

### `ctx.facts` 精确字段

- **入口 `prepare_request`（`scope == "entry"`）**：
  - `scope`: `"entry"`
  - `native_interface`: `"openai"` | `"anthropic"` | `"gemini"`
  - `version`: `"v1"` | `"v1beta"`
  - `operation`: 端点操作名（如 `"chat_completions"`、`"responses"`、`"messages"`、`"generate"` 等）
  - `model`: 当前模型名（缺失或不可用时为空串）
  - `original_model`: 客户端最初传入的模型名
  - `original_model_state`: `"available"` | `"missing"` | `"invalid"` | `"ambiguous"` | `"unavailable"`
- **目标 `prepare_request`（`scope == "target"`）**：
  - 包含上述全部键（其中 `scope` 为 `"target"`，`model` 为当前 `wire_model`），并新增 4 个整型进度字段：
  - `attempt`（1-based 当前总尝试序号）、`max_attempts`、`same_target_attempts`（当前目标的尝试次数）、`remaining_candidates`（剩余未尝试且当前可用的候选数量）。
- **响应与尝试窗口（`response_headers` / `response_body` / `response_frame` / `attempt_result`）**：
  - `native_interface`、`version`、`operation`、`original_model`、`original_model_state`
  - `selected_wire_model`（路由最初选中的 `wire_model`）、`wire_model`（目标准备后实际发出的 `wire_model`）
  - `attempt`、`max_attempts`、`same_target_attempts`、`remaining_candidates`（会即时反映同一次尝试内前置策略执行 `isolate` 后的变化）
  - `upstream_id`、`credential_id`（整型）
  - `attempt_state`: `"response_received"` 或 `"transport_failure"`
  - `sending`: `"sent"` | `"not_sent"` | `"unknown"`
  - `status`: HTTP 状态码（**仅在收到响应头时存在**；传输失败时不包含此键，建议统一用 `ctx.facts.get("status", 0)` 读取）
  - `transport_error`: `"connect"` | `"write"` | `"timeout"` | `"response"` | `"other"`（仅在传输失败时存在）

### 常用子视图结构

- **`ctx.headers` 与受保护键**：
  - 所有键统一规范化为**小写**（如 `"retry-after"`），值为 `list[str]`。
  - **自动剥离并禁止读写的保护头**：`authorization`、`proxy-authorization`、`proxy-authenticate`、`www-authenticate`、`cookie`、`set-cookie`、`host`、`connection`、`proxy-connection`、`content-encoding`、`content-length`、`content-type`、`transfer-encoding`、`keep-alive`、`te`、`trailer`、`upgrade`、`x-api-key`、`api-key`、`x-goog-api-key`。
  - **禁止读写的保护查询参数**（`prepare_request`）：`key`、`alt`、`api_key`、`apikey`、`access_token`、`token`。
- **正文按需读取（`ctx.*_text()` / `ctx.*_json()`）**：
  - 无参数调用，固定返回二元组 `(value, err)`；未调用时不加载字节、不计入 `InputBytes` 预算。
  - 精确数值保真：JSON 整数解析为任意精度 Starlark `int`；小数仅在能无损表示为 IEEE-754 `float64`（指数范围 `-1024..1024`、文本 `<= 256` 字符）时解析，否则 `ctx.json()` 返回 `(None, "<错误>")` 而不直接崩溃，脚本可降级调用 `ctx.text()` 处理。
- **`ctx.previous_failure`**：
  - 第 1 次尝试为 `None`；后续尝试为 `{"status": int, "state": str, "sending": str, "upstream_id": int, "credential_id": int, "wire_model": str, "transport_error"?: str}`。
- **`ctx.continue_plan`**：
  - `None` 或 `{"action": "stop" | "retry_same" | "reselect", "delay_ms": int}`。
- **`ctx.runtime_health`**：
  - `None` 或只读字典：
  ```python
  {
      "error_rate": 0.25,        # float，短窗口 60s 失败率
      "smoothed_ttfb_ms": 420,   # int 或 None
      "tokens_per_sec": 68.5,    # float 或 None
      "in_flight": 2,            # int，当前在途并发数
      "tier": "normal",          # "fast" | "normal" | "slow" | "degraded" | "suspended"
      "cooldown": False,         # bool
      "suspended": False,        # bool
      "sample_count": 8,         # int，短窗口样本数
  }
  ```

## 3. 返回值规范

每个钩子函数必须返回 `None`（无操作）或一个 `dict`（最多 `12` 个键，每个键长度 `<= 24` 字节；空字典 `{}` 等同无操作）。单个钩子的返回值按**原子方式**校验：任何非法键、超界值或越权字段都会丢弃该钩子的全部修改并触发 `ErrOutput`。

| 返回键 | 允许窗口 | 值格式 | 语义与约束 |
| --- | --- | --- | --- |
| `"headers"` | `prepare_request`、`response_headers` | `dict[str, list[str] \| tuple[str, ...] \| None]` | 替换对应头部的全部值（非空列表/元组），值为 `None` 时删除该头；禁止写空列表 `[]`、受保护头或含控制字符的值 |
| `"query"` | `prepare_request` | `dict[str, list[str] \| tuple[str, ...] \| None]` | 替换对应查询参数（非空列表/元组），值为 `None` 时删除；禁止修改受保护查询键 |
| `"model"` | `prepare_request` | 非空 `str` | 改写路由模型（`entry`）或合法候选范围内的 `wire_model`（`target`：未登记直通下，`any` 模式允许改写为非空原始模型，`credential_models` 模式改写结果仍须存在于所选凭据对应接口族已采纳名单中，否则以 `400 policy_failure` 拒绝）；**同一钩子返回中不可与 `"body"` 同时出现** |
| `"body"` | `prepare_request`、`response_body`、`response_frame` | `None` 或单键字典：<br>`{"text": str}`<br>`{"json": <val>}`<br>`{"drop": True}`（仅 `response_frame`） | 替换正文并清除 `Content-Length`/`Content-Encoding`。<br>在 `response_frame` 中：`{"text": ...}` 必须是以 `\n\n` 结尾的单条完整 SSE 帧；`{"json": ...}` 仅替换 `data:` 行并保留 `event:` / `id:` / `retry:` 与注释；`{"drop": True}` 丢弃该帧并跳过本帧后续策略。<br>开启 `track_responses` 时不得篡改 OpenAI Responses 的 `id`。 |
| `"buffer"` | `response_headers` | `{"max_bytes": int, "allow_passthrough": bool}` | 申请预提交缓冲以进入 `response_body`（非 SSE/非二进制）或预提交 `response_frame`（SSE）；`max_bytes` 范围 `1`–`262144`（256 KiB），最长等待 `5 s` |
| `"continue"` | `response_headers`、`response_body`、`response_frame`（仅预提交）、`attempt_result` | `{"action": "stop" \| "retry_same" \| "reselect", "delay_ms"?: int}` | 提议续试动作：`"stop"` 禁止非零 `delay_ms`；`"retry_same"` / `"reselect"` 的 `delay_ms` 范围 `0`–`30000`。最终受 `allow_retries`、`max_attempts`、`allow_possible_duplicate` 及 `60s` 累计等待上限约束 |
| `"repair"` | `response_headers`、`response_body`、`response_frame`（仅预提交）、`attempt_result` | `None`、`{"text": str}` 或 `{"json": <val>}` | 替换**下一次**重试/切换尝试的请求体（禁止 `drop`）；不得改变已固定的路由模型或 OpenAI Responses 续写引用与 `background` 标记 |
| `"isolate"` | `response_headers`、`response_body`、`response_frame`、`attempt_result` | `None` 或 `{"scope": "target" \| "credential" \| "upstream", "mode": "cooldown" \| "suspend", "duration_ms"?: int, "reason": str}` | 安装进程内运行态隔离（不改数据库配置）：`reason` 须 `1`–`64` 字节；`cooldown` 须提供正整数 `duration_ms`（上限钳位 `3600000` ms = 1h）；`suspend` 不传或传 `0`；绝不会把已有 `suspend` 降级为 `cooldown` |
| `"memory"` | 全部 5 个窗口（须开启 `recovery_memory: true`） | 写入：`{"action": "write", "scope": "independent" \| "target", "evidence": "original" \| "written", "require_delivery"?: bool, "data": <val>}`<br>遗忘：`{"action": "forget", "scope": "independent" \| "target"}` | 提议写入或清除会话级进程内恢复记忆（见下文） |
| `"use_target_memory"` | `prepare_request`（须开启 `recovery_memory: true` 且 `ctx.target_memory != None`） | `bool` | 声明本次目标准备依赖了 `ctx.target_memory`，网关将在发送前核验目标兼容性 |
| `"confirm_memory"` | 4 个响应/尝试窗口（须开启 `recovery_memory: true` 且 `ctx.pending_memory != None`） | `bool` | 显式确认或拒绝本次尝试的 `pending_memory` 写入提议 |

## 4. 恢复记忆（`recovery_memory`）

恢复记忆允许同一份策略在**同一调用方 + 同一会话**的后续请求中记住已验证有效的修复结论（例如“该会话需要移除某个上游不支持的扩展参数”），避免每次请求都重复试错一次。

- **启用与隔离**：需在策略挂接项中显式开启 `recovery_memory: true`；不同策略挂接位置互不可见；策略源码内容或挂接变更时自动失效；会话键使用 SHA-256 哈希索引，不落明文。
- **两类作用域**：
  - `"independent"`：仅按调用方 + 会话隔离，可在 `request_profile`、`upstream`、`credential` 任一层级使用，后续通过 `ctx.memory` 读取；
  - `"target"`：进一步绑定到具体 `(upstream, credential, native, version, wire_model)`，仅限 `upstream` / `credential` 挂接层使用，后续通过 `ctx.target_memory` 读取。
- **两阶段确认写入**：在准备或响应阶段通过 `"memory": {"action": "write", ...}` 提出写入后，会进入 `ctx.pending_memory`；需在响应/尝试窗口返回 `"confirm_memory": True` 且满足采纳证据（`evidence` 与可选 `require_delivery`）后才会真正写入内存存储（单条上限 `4 KiB` JSON，默认 TTL `30 分钟`，可在系统设置热调 `60`–`86400` 秒；全局上限 `2048` 条 / `4 MiB`）。完整闭环写法参见 [常见策略示例 — 示例 4：会话恢复记忆](/policies/examples#示例-4-会话恢复记忆-recovery-memory-两阶段确认闭环)。
