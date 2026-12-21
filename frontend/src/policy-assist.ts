import rawStarlarkLlmSpec from "../../docs/public/llms-starlark.txt?raw";
import type { Problem } from "./api";

export const STARLARK_LLM_SPEC = rawStarlarkLlmSpec.trim();

export interface PolicyTemplate {
  id: string;
  label: string;
  summary: string;
  hooks: string[];
  source: string;
}

export function buildPolicyFixPrompt(source: string, problem: Problem): string {
  const errorLines: string[] = [
    `- code: ${problem.code || "unknown"}`,
  ];
  if (problem.field) {
    errorLines.push(`- field: ${problem.field}`);
  }
  if (problem.line != null) {
    errorLines.push(`- line: ${problem.line}`);
  }
  if (problem.column != null) {
    errorLines.push(`- column: ${problem.column}`);
  }
  errorLines.push(`- message: ${problem.message || "unknown error"}`);

  return [
    "请修复下方 RelayLeaf Starlark 策略脚本中的错误。请严格遵守分隔线之后的唯一权威编程规范（所有禁区清单、类型签名、受保护字段与返回值约束），并仅返回修正后的完整 Starlark 代码。",
    "",
    "## 报错详情",
    ...errorLines,
    "",
    "## 当前 Starlark 源码",
    "```python",
    source.trimEnd(),
    "```",
    "",
    "---",
    "",
    STARLARK_LLM_SPEC,
  ].join("\n");
}

export const POLICY_TEMPLATES: readonly PolicyTemplate[] = [
  {
    id: "json-cleanup",
    label: "请求 JSON 清理与无损兜底",
    summary: "在目标尝试阶段按健康档位附加请求头，并安全移除上游不支持的请求体字段。",
    hooks: ["prepare_request"],
    source: `DROP_KEYS = ("unsupported_vendor_flag", "client_debug_tag")

def prepare_request(ctx):
    headers = {}
    if ctx.facts["scope"] == "target" and ctx.runtime_health != None:
        headers["X-Relay-Health-Tier"] = [ctx.runtime_health["tier"]]

    data, err = ctx.json()
    if err != None or type(data) != "dict":
        if len(headers) > 0:
            return {"headers": headers}
        return None

    changed = False
    for key in DROP_KEYS:
        if key in data:
            data.pop(key)
            changed = True

    if not changed:
        return {"headers": headers} if len(headers) > 0 else None

    result = {"body": {"json": data}}
    if len(headers) > 0:
        result["headers"] = headers
    return result`,
  },
  {
    id: "error-repair-retry",
    label: "429 / 400 缓冲修复与退避重试",
    summary: "预提交缓冲 400/429/503 响应，按 Retry-After 退避重试或移除非法参数后重试。",
    hooks: ["response_headers", "response_body"],
    source: `def response_headers(ctx):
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

    if status == 400 and ctx.facts["attempt"] < ctx.facts["max_attempts"]:
        err_body, err = ctx.json()
        replay, replay_err = ctx.replay_json()
        if err == None and replay_err == None and type(replay) == "dict":
            if "reasoning_effort" in replay:
                replay.pop("reasoning_effort")
                return {
                    "repair": {"json": replay},
                    "continue": {
                        "action": "retry_same",
                        "delay_ms": 100,
                    },
                }

    return None`,
  },
  {
    id: "sse-frame-filter",
    label: "SSE 流式帧过滤与改写",
    summary: "丢弃上游多余的调试心跳 SSE 帧，并剥离响应块中的私有调试字段。",
    hooks: ["response_frame"],
    source: `def response_frame(ctx):
    data, err = ctx.json()
    if err != None or type(data) != "dict":
        return None

    # 1. 丢弃上游多余的调试心跳事件
    if data.get("type") == "debug_ping":
        return {"body": {"drop": True}}

    # 2. 清理流式块中不希望暴露给客户端的私有字段
    if "internal_debug" in data:
        data.pop("internal_debug")
        return {"body": {"json": data}}

    return None`,
  },
  {
    id: "health-isolate",
    label: "动态健康隔离与传输失败转移",
    summary: "高 5xx 失败率时对凭据短期冷却隔离，遇到传输层失败时冷却上游并切换候选。",
    hooks: ["response_headers", "attempt_result"],
    source: `def response_headers(ctx):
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
    return None`,
  },
  {
    id: "recovery-memory",
    label: "会话恢复记忆两阶段确认",
    summary: "遇 400 修复参数并写入待确认目标记忆，后续 2xx 确认提交、失效时主动遗忘。",
    hooks: ["prepare_request", "response_headers", "response_body", "attempt_result"],
    source: `def prepare_request(ctx):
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
    return None`,
  },
];
