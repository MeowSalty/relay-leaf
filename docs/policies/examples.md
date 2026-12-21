# 常见策略示例

以下示例均与 RelayLeaf 当前 Starlark 宿主约束严格对齐（无外部模块、遵守只读冻结视图与返回结构校验），可直接粘贴到管理台「策略」编辑器中按需裁剪。

## 示例 1：请求 JSON 清理与无损文本兜底

在 `prepare_request` 阶段移除某些客户端自带但上游不支持的参数；遇到非 JSON 或无法无损转为 IEEE-754 浮点数的请求体时安全退回原文本；同时在目标准备阶段按当前健康档位附带自定义追踪头。

```python
def prepare_request(ctx):
    headers = {}
    if ctx.facts["scope"] == "target" and ctx.runtime_health != None:
        headers["X-Relay-Health-Tier"] = [ctx.runtime_health["tier"]]

    data, err = ctx.json()
    if err != None:
        # 无法无损解析为 JSON 时，不强行改写正文
        if len(headers) > 0:
            return {"headers": headers}
        return None

    changed = False
    for key in ["unsupported_vendor_flag", "client_debug_tag"]:
        if key in data:
            data.pop(key)
            changed = True

    if not changed:
        return {"headers": headers} if len(headers) > 0 else None

    result = {"body": {"json": data}}
    if len(headers) > 0:
        result["headers"] = headers
    return result
```

## 示例 2：预提交读取错误正文、修复参数与按 `Retry-After` 退避重试

在 `response_headers` 中对 `400`、`429`、`503` 申请有界缓冲（最大 `16 KiB`，超限时透传回客户端）；进入 `response_body` 后：
- 遇到 `429` 时读取上游 `retry-after` 响应头，计算受 `30s` 上限约束的等待时间，有备选目标优先切换，否则同目标退避重试；
- 遇到 `400` 且原始请求包含特定不兼容字段（如 `reasoning_effort`）时，基于 `ctx.replay_json()` 构造修复后的请求体并触发下一次尝试。

::: tip 生效前提
策略返回 `continue` 时，所属 Request Profile 必须开启 `allow_retries: true` 且当前 `attempt < max_attempts`。
:::

```python
def response_headers(ctx):
    status = ctx.facts.get("status", 0)
    if status == 400 or status == 429 or status == 503:
        return {
            "buffer": {
                "max_bytes": 16384,
                "allow_passthrough": True,
            }
        }
    return None

def response_body(ctx):
    status = ctx.facts.get("status", 0)

    # 1. 处理限流：优先切候选，无候选时按 Retry-After 同目标退避
    if status == 429:
        retry_after = ctx.headers.get("retry-after", [])
        delay_ms = 2000
        if len(retry_after) > 0 and retry_after[0].isdigit():
            delay_ms = min(int(retry_after[0]) * 1000, 30000)

        action = "reselect" if ctx.facts["remaining_candidates"] > 0 else "retry_same"
        return {
            "continue": {
                "action": action,
                "delay_ms": delay_ms,
            }
        }

    # 2. 处理 400 参数不兼容：移除字段并修复重放请求体
    if status == 400 and ctx.facts["attempt"] < ctx.facts["max_attempts"]:
        err_body, err = ctx.json()
        replay, replay_err = ctx.replay_json()
        if err == None and replay_err == None and "reasoning_effort" in replay:
            replay.pop("reasoning_effort")
            return {
                "repair": {"json": replay},
                "continue": {
                    "action": "retry_same",
                    "delay_ms": 100,
                },
            }

    return None
```

## 示例 3：结合运行态健康动态隔离与 SSE 帧过滤

展示三个高阶用法的组合：
1. 在 `response_headers` 中读取 `ctx.runtime_health`，当某份凭据在短窗口内连续高错误率且再次返回 `5xx` 时，主动对该凭据施加 `60s` 冷却并在有备选时切换；
2. 在 `response_frame` 中过滤上游多余的调试 SSE 帧（返回 `{"body": {"drop": True}}`）；
3. 在 `attempt_result` 中捕获连接/超时等传输层失败，将异常上游短暂冷却 `30s` 并切换到其余候选。

```python
def response_headers(ctx):
    status = ctx.facts.get("status", 0)
    health = ctx.runtime_health

    if status >= 500 and health != None:
        if health["sample_count"] >= 4 and health["error_rate"] >= 0.5:
            result = {
                "isolate": {
                    "scope": "credential",
                    "mode": "cooldown",
                    "duration_ms": 60000,
                    "reason": "high_5xx_error_rate",
                }
            }
            if ctx.facts["remaining_candidates"] > 0:
                result["continue"] = {"action": "reselect"}
            return result

    return None

def response_frame(ctx):
    data, err = ctx.json()
    if err != None:
        return None

    # 丢弃自定义调试心跳事件，避免干扰客户端解析
    if data.get("type") == "debug_ping":
        return {"body": {"drop": True}}

    return None

def attempt_result(ctx):
    if ctx.facts.get("attempt_state") == "transport_failure":
        if ctx.facts["remaining_candidates"] > 0:
            err_kind = ctx.facts.get("transport_error", "other")
            return {
                "isolate": {
                    "scope": "upstream",
                    "mode": "cooldown",
                    "duration_ms": 30000,
                    "reason": "transport_" + err_kind,
                },
                "continue": {"action": "reselect"},
            }
    return None
```

## 示例 4：会话恢复记忆（`recovery_memory`）两阶段确认闭环

当某个特定上游拒绝某扩展参数（例如 `reasoning_effort` 返回 `400`）时，结合 `recovery_memory` 可以在首次失败修复后记住该结论，避免同一会话后续每次请求都重复试错：

1. **首次失败并提议记忆**：`response_headers` 对 `400` 申请预提交缓冲；`response_body` 确认错误与 `reasoning_effort` 相关后，移除该字段生成 `repair` 与 `continue`，同时通过 `"memory": {"action": "write", "scope": "target", ...}` 提出待确认记忆；
2. **两阶段确认或遗忘**：在重试成功返回 `2xx` 后，`attempt_result` 返回 `{"confirm_memory": True}` 正式提交记忆；若重试仍返回 `4xx/5xx` 则返回 `{"confirm_memory": False}` 拒绝；若已生效的旧记忆仍触发 `400`，主动通过 `action: "forget"` 清除；
3. **后续请求直接复用**：`prepare_request`（`scope == "target"`）读取 `ctx.target_memory`，提前剔除 `reasoning_effort` 并声明 `"use_target_memory": True`。

::: tip 生效前提
本示例使用 `scope: "target"` 恢复记忆，须挂接在 `Upstream` 或 `Credential` 层并开启 `recovery_memory: true`；所属 Request Profile 须开启 `allow_retries: true` 且 `max_attempts >= 2`。脚本通过 `hasattr(ctx, ...)` 守卫记忆属性，未开启记忆时会自动退化为普通重试修复。
:::

```python
def prepare_request(ctx):
    if ctx.facts["scope"] != "target" or not hasattr(ctx, "target_memory"):
        return None

    mem = ctx.target_memory
    if type(mem) != "dict" or not mem.get("drop_reasoning_effort", False):
        return None

    data, err = ctx.json()
    if err != None or type(data) != "dict" or "reasoning_effort" not in data:
        return None

    data.pop("reasoning_effort")
    return {
        "body": {"json": data},
        "use_target_memory": True,
    }

def response_headers(ctx):
    if ctx.facts.get("status", 0) == 400:
        return {
            "buffer": {
                "max_bytes": 16384,
                "allow_passthrough": True,
            }
        }
    return None

def response_body(ctx):
    if ctx.facts.get("status", 0) != 400:
        return None
    if ctx.facts["attempt"] >= ctx.facts["max_attempts"]:
        return None

    err_text, text_err = ctx.text()
    replay, replay_err = ctx.replay_json()
    if text_err != None or replay_err != None or type(replay) != "dict":
        return None
    if "reasoning_effort" not in replay or "reasoning_effort" not in err_text:
        return None

    replay.pop("reasoning_effort")
    result = {
        "repair": {"json": replay},
        "continue": {
            "action": "retry_same",
            "delay_ms": 50,
        },
    }
    if hasattr(ctx, "memory"):
        result["memory"] = {
            "action": "write",
            "scope": "target",
            "evidence": "written",
            "require_delivery": True,
            "data": {"drop_reasoning_effort": True},
        }
    return result

def attempt_result(ctx):
    if not hasattr(ctx, "pending_memory"):
        return None

    state = ctx.facts.get("attempt_state", "")
    status = ctx.facts.get("status", 0)

    if ctx.pending_memory != None:
        if state == "response_received" and status >= 200 and status < 300:
            return {"confirm_memory": True}
        if state == "response_received" and status >= 400:
            return {"confirm_memory": False}
        return None

    # 若已有目标记忆生效后依然返回 400，主动遗忘陈旧记忆
    if ctx.target_memory != None and state == "response_received" and status == 400:
        return {
            "memory": {
                "action": "forget",
                "scope": "target",
            }
        }
    return None
```

::: tip 本地离线校验与模拟
修改示例后，可在不启动数据库与网关服务的情况下直接用 `relay-leaf policy check ./policy.star` 检查编译与钩子签名，并用 `relay-leaf policy test ./policy.star --window response_body --memory-enabled --input ./fixture.json` 模拟单窗口真实执行与预算消耗。详细用法见 [部署与运维 — `policy check / policy test`](/guide/deployment#policy-check-policy-test-—-离线策略校验与模拟)。
:::
