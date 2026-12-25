# 核心概念与配置

RelayLeaf 的所有转发与管理行为都围绕几类职责清晰的对象展开。理解它们之间的关系后，无论是单 Key 自用还是多渠道分流都会非常顺手。

## 对象关系全景

```text
客户端请求 (携带 Gateway Key)
  └─▶ Gateway Key（调用方身份 caller_id）
        └─▶ Request Profile（请求配置：目标筛选、三态模型直通、路由/并发等待/重试/超时/粘性、入口策略）
              ├─▶ Public Model（公开模型名 ──规则/目录──▶ 上游 wire model）
              └─▶ 匹配到的目标组合 (Upstream + Credential)
                    ├─▶ Upstream（公共地址、按原生接口的端点与默认认证、出站代理、冷却/并发、上游策略）
                    │     └─▶ Outbound Proxy（可选独立 HTTP/HTTPS/SOCKS5 代理）
                    └─▶ Credential（API 密钥材料、接口绑定与认证继承/覆盖、可用模型名单、凭据策略）
```

## 1. 上游（Upstream）与按接口配置

一个 **Upstream** 代表一家供应商或一个中转服务实例，可同时提供 OpenAI、Anthropic、Gemini 中的一个或多个原生接口：

- **公共默认地址（`default_base_url`）**：可选的 `http://` 或 `https://` 基地址（可带路径前缀，如 `https://gateway.example.com/ai`）。
- **按原生接口连接（`connections`）**：针对 `openai`、`anthropic`、`gemini` 分别声明：
  - **接口地址（`base_url`）**：留空时继承 `default_base_url`，也可以显式覆盖为该接口的独立地址（非法覆盖会直接拒绝保存，不会静默回退）。
  - **默认认证方式（`default_authentication`）**：可选的接口级默认认证（`bearer` 或自定义 `header` 名与前缀），供旗下凭据一键继承。
  - **已启用端点（`endpoints`）**：显式声明允许转发的 `version/operation` 及对应出站路径（Gemini 路径必须包含 `{model}` 占位符）。最终出站 URL 直接由 `有效 Base URL + "/" + 端点路径` 拼接，保留 Base URL 自带路径前缀。
- **运行设置（`runtime_settings`）**：支持设置上游级 `concurrency_limit`（`0`–`100000`，`0` 不限）、默认 `weight`（`1`–`1000000`）、默认 `priority`（`>= 0`，越大越优先）及被动冷却参数（`cooldown_ms`、`cooldown_statuses`、`cooldown_transport_failure`）。
- **标签（`labels`）**：用于被请求配置按标签批量匹配或排除；支持通过管理界面/API 预览并原子改名。

## 2. 上游凭据（Credential）

一个 **Credential** 归属于某个固定 Upstream，承载实际的 API Key 材料、接口绑定与模型名单：

### 三态接口认证（未绑定 / 继承 / 覆盖）
每份凭据针对每个原生接口（`openai` / `anthropic` / `gemini`）有三种清晰状态：
1. **未绑定**：该凭据不参与该接口的路由候选（即使保留了休眠的模型名单也不会生效）。
2. **绑定并继承（`mode: "inherit"`）**：直接继承所属上游该接口的 `default_authentication`。如果上游暂缺对应接口连接或默认认证，管理界面会标示认证缺口并在运行态自动跳过，不会发出无认证请求。
3. **绑定并单独覆盖（`mode: "bearer"` 或 `"header"`）**：使用该凭据自己的认证方式与自定义头名/前缀。

### 模型名单与自动目录同步（`model_access`）
每份凭据按原生接口（`model_access.<family>`）独立声明手工模型名单与上游目录同步规则，最终生效的 `wire_model` 集合遵循确定公式：

```text
有效模型集合 = M ∪ (filter(D) − X)
```

- **`M`（`models`）**：手工录入的模型名单，始终保留，不受目录排除影响；
- **`D`（上游目录快照）**：从上游模型列表端点抓取的目录（默认路径 OpenAI/Anthropic 为 `/v1/models`，Gemini 为 `/v1beta/models`，可自定义 `catalog_path`）；
- **`filter(D)`（`catalog_filter`）**：支持 `all`（全部采纳）、`selected`（仅勾选指定模型）和 `regex`（Go 正则 `include` / `exclude`）；
- **`X`（`catalog_exclude`）**：从目录采纳结果中额外排除个别模型；
- **自动更新（`auto_update`）**：开启后在首次启用时立即拉取一次，之后按周期自动同步上游目录（默认每 `3600` 秒 / `1` 小时，可在「系统管理 → 系统设置 → 目录与路由」热调，范围 `300`–`604800` 秒）；单次拉取失败时保留上一次有效快照，不影响现有服务。

::: tip 秘密材料查看、脱敏辨识与原子轮换
普通列表与详情接口只返回 `material_set: true`、只读截断指纹 `material_fingerprint`（`sha256:` 前缀 16 位十六进制，便于脚本/外部同步工具无明文查重）及可选安全首尾掩码 `material_hint`（短密钥省略掩码防反推），绝不直接下发明文 API Key；密码会话管理员可在「认证密钥材料」字段原位点击「查看」按需读取并复制明文，或点击「更换」输入新密钥，也可使用「新建并替换」功能在单个事务内创建新凭据并同步替换所选请求配置中的显式引用。
:::

### 上游模型列表请求参数

如果上游要求在列举模型时指定项目、工作区或接口版本，打开「上游接入 → 凭据与模型」，选择凭据和接口，在「模型目录 → 高级设置」中添加参数。两组都可以留空，每组最多 32 项。

| 设置 | 示例名称 | 示例值 | 填写规则 |
| --- | --- | --- | --- |
| 额外请求头（`catalog_headers`） | `OpenAI-Project` | `proj_example` | 同名忽略大小写。认证头、`Host`、`Cookie`、`Accept`、`Anthropic-Version` 等由系统管理 |
| 查询参数（`catalog_query`） | `api-version` | `2024-10-21` | 同名区分大小写。直接填写原值，系统负责 URL 编码。不要把参数拼进列表路径，或填写 `key`、`after_id`、`pageToken` 等认证或分页参数 |

新建凭据时点击「获取目录预览」可验证草稿。对已有凭据，沿用已保存的密钥时，在线预览、手动刷新和自动更新都使用已保存的参数。请先保存修改，再点击「预览最新目录」检查返回的模型。已启用目录采纳时，点击「刷新目录」可更新已保存的名单。刷新失败会保留上次完整的目录。

::: warning 只填写非秘密信息
这些参数会明文保存在凭据配置中，有配置读取权限的人可以查看。请将 API 密钥填在专用的密钥栏。每一页上游目录请求都携带这些参数，普通模型调用、客户端查询 `/v1/models` 和 Models.dev 同步都不会附加它们。如果指定了项目或工作区，请核对实际调用使用的项目或工作区是否一致。
:::

## 3. 出站代理（Outbound Proxy）

出站代理是独立管理的一等对象，按上游粒度绑定（`upstream.proxy_id`）：

- **支持协议**：`http://`、`https://`、`socks5://`（仅允许 `scheme://host[:port]`，禁止在 URL 内嵌账号密码、路径或查询串）；认证信息通过独立的 `username` / `password` 字段维护。
- **默认强制直连**：上游未绑定代理时，网关**显式忽略**宿主机的 `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` 环境变量，确保网络出口完全受配置控制（独立拉取 `Models.dev` 公共目录时除外，该请求遵循进程环境代理）。
- **无静默回退**：已绑定代理的上游，其数据面转发、保存前模型预览、手动与周期目录拉取统一经由该代理出站；代理握手失败或遇到 `407 Proxy Authentication Required` 绝不会静默退回直连。
- **引用保护与热切换**：修改代理配置后，新请求立即切换到新传输池，在途流式连接保持至自然结束；仍被任何上游引用的代理无法删除（返回 `409 conflict`）。

## 4. 公开模型（Public Model）与 Models.dev 目录

公开模型用于将客户端请求的对外模型名（`request_name`）解耦并映射到各上游凭据的实际 `wire_model`：

- **手工映射规则（`rules`）**：支持 `exact`（精确匹配）、`contains`（包含匹配）、`regex`（正则匹配），可选 `ignore_case` 和单条启停。
- **Models.dev 目录辅助（`catalog_id` + `follow_catalog`）**：可直接检索本地 `Models.dev` 索引并绑定规范模型 ID；开启跟随后，后台定期刷新时自动同步对应供应商模型成员（默认每 `3600` 秒 / `1` 小时，可在「系统管理 → 系统设置 → 目录与路由」热调，范围 `300`–`604800` 秒；离线部署时可关闭自动更新，仍支持手动触发刷新）。

::: warning 公开模型优先于直通
如果客户端请求的模型名已经登记为公开模型，网关**只会**走该公开模型的映射规则；即使映射结果在当前请求配置下命中为 0，也直接返回 `503 no_target`，无论 `native_passthrough_mode` 取何值都**绝不会**绕过映射回退到未登记模型直通。
:::

## 5. 请求配置（Request Profile）

**Request Profile** 定义了一类调用方可用的全部业务规则：
- **目标筛选（`target_selection`）**：同时在 `upstream` 和 `credential` 两个维度设置 `allow`（`all` 或 `matching`）与 `exclude` 条件（支持按对象 ID、按所属上游、按标签 `all` / `any` 筛选），**排除优先**。
- **模型策略**：
  - `native_passthrough_mode`（三态未登记模型直通模式，默认 `disabled`，详见下表）；
  - `routing.allow_model_independent`（允许缺失/无效模型请求按独立原生分支透传，不适用于 Gemini，与 `native_passthrough_mode` 解耦）；
  - `routing.model_list_mode`（控制 `/v1/models` 等本地模型发现端点的暴露范围）。

| `native_passthrough_mode` | 未登记模型路由行为 | 适用场景 |
| --- | --- | --- |
| `disabled`（默认） | 关闭未登记模型直通，仅允许已登记公开模型 | 严格通过公开模型名对外暴露、隔离上游原始模型名 |
| `credential_models` | 仅按协议解码后原字符串区分大小写完整精确匹配各合法目标凭据在对应原生接口族的已采纳名单（`M ∪ (filter(D) − X)`），仅命中的目标参与统一选路；无人包含返回 `503 no_target` | 多异构上游共存、无需建立公开模型即可精准路由，且与 `/v1/models` 列表严格对齐 |
| `any` | 不检查凭据模型名单，直接将当前请求配置下所有满足目标筛选、原生接口/端点与认证准入的合法目标纳入候选 | 单上游、同构上游池、无 `/models` 接口或带动态后缀的模型 |
- **路由与韧性策略**：选择策略（`weighted` / `priority`）、权重与优先级覆盖、并发满额有界等待（`capacity_wait_*`）、粘性会话、Responses 追踪、超时、SSE 保活、重试规则、动态健康分层与诊断文本开关（详见 [路由、粘性与故障转移](/guide/routing)）。
- **入口策略挂接**：按序挂接最多 `8` 份 Starlark 策略脚本。

## 6. Gateway Key 与调用方隔离

- 每把 **Gateway Key** 绑定到一个 `Request Profile`，生成 32 字节密码学随机密钥（43 字符无填充 base64url），数据库以 SHA-256 摘要约束唯一性。
- **独立调用方命名空间**：即使多把 Gateway Key 绑定到同一个 `Request Profile`，它们的 `caller_id` 仍然相互隔离——软粘性绑定、OpenAI Responses 严格引用、Starlark 恢复记忆都不会跨 Key 串扰。

## 7. 保存、生效与立即限制机制

RelayLeaf 将“写入数据库”和“应用到数据面运行快照”清晰分开：

1. **保存前强校验**：输入格式、并发编辑标记（`edit_baseline`）及 Starlark 语法编译全部在提交事务前完成，非法配置直接拒绝。
2. **分别报告保存与运行状态**：每次变更都会返回 `persistence: "saved"` 以及 `application` 状态：
   - `applied`：已编译为最新运行计划并切换生效；
   - `pending`：数据库已保存，等待后台 `3s` 轮询完成运行刷新；
   - `failed`：依赖的某项配置存在问题导致准备失败，此时**继续保留上一份有效运行快照**，不影响在途和现有可用路由（同批次共享该变更依赖的请求配置同步保持旧快照，无关配置不受牵连）。
3. **整请求快照固定**：每个数据面请求在认证通过时固定当前配置快照，跨重试保持一致。
4. **停用与强中止立即生效**：停用或删除 Gateway Key、Upstream、Credential 时，会立刻安装进程内限制拦截新请求与后续重试；停用时还可勾选**强中止在途请求**（`abort: true`），主动取消当前正在进行的对应上游调用。
