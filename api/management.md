# 管理 API

共享实现约定。服务正在实现。管理界面与命令行 HTTP 客户端使用同一会话；浏览器从同源 `/admin/` 调用 `/api/admin/v1`。本文路径都相对于 API 前缀。

## HTTP、会话与管理 API 令牌

- 请求与响应采用 UTF-8 JSON。对象及独立成员编号为十进制字符串，管理账号编号为不透明字符串。资源的普通读取均需有效管理认证（Cookie 会话或管理 API 令牌），返回 `Cache-Control: no-store`。
- **浏览器/密码会话**：`POST /session` 接受 `{username,password}`，返回 `{account:{id,username,enabled},expires_at}` 并设置 HttpOnly、SameSite=Strict 会话 Cookie。API 客户端可保留同一 Cookie。会话采用固定期限（默认 12 小时，可通过系统设置 `lifetimes.admin_session_ttl_sec` 调整，新登录生效），重启后须重新登录。`GET /session` 返回相同结构，`DELETE /session` 注销当前会话，成功返回 204。Cookie 鉴权与登录/登出修改请求须通过同源 Origin / `Sec-Fetch-Site` 校验（浏览器自动发送）。
- **受控管理 API 令牌**：自动化脚本或外部集成可在请求头传递 `Authorization: Bearer rlm_<token>`（`rlm_` 前缀加 32 字节密码学随机无填充 base64url）。只要请求携带 `Authorization` 头即走令牌鉴权路径，绝不回退到 Cookie；令牌鉴权不依赖 Cookie，故免除浏览器 CSRF 同源 Origin 校验。令牌持久化存储 SHA-256 摘要，服务重启后保持有效，直至到期、显式吊销/删除或所属管理账号被停用。
- **令牌作用域与红线**：令牌创建时显式选择作用域子集（正交枚举：`read`、`config:write`，至少选一项）。有效令牌访问未获授权或禁止接口返回 `403 forbidden`；无效、过期或已吊销令牌返回 `401 authentication_required`：
  - `GET /status` 与 `GET /admin-tokens/current`：任意有效令牌均可调用（用于连通性与作用域自检）。
  - `read`：允许读取配置列表/详情（`/upstreams`、`/credentials`、`/request-profiles`、`/gateway-keys`、`/proxies`、`/models`、`/policies`、`/catalog`、资格/目录状态查询）、发布与运行态（`/publication`、`/runtime/health`、`/runtime/in-flight*`）、系统只读视图（`GET /system/settings`、`GET /system/overview`）、观测与诊断（`GET /observations*`）以及只读无出网预览（`POST /upstream-models/filter-preview`、`POST /labels/rename-preview`）。
  - `config:write`：允许维护业务配置与运行态运维（`/upstreams*`、`/credentials*` 除 `/secret`、`/upstream-access`、`/minimal-access`、`/request-profiles*`、`/gateway-keys*` 除 `/secret`、`/proxies*` 除 `/secret`、`/models*`、`/labels/rename`、`/catalog/refresh`、`/upstream-models/preview`、`/runtime/cooldowns/clear`）。
  - **永久禁止（仅密码会话）**：`GET /credentials/{id}/secret`、`GET /gateway-keys/{id}/secret`、`GET /proxies/{id}/secret`；`/policies` 写操作（`POST`/`PATCH`/`DELETE`）；`/accounts*`；`/session*`；`/admin-tokens` 列表/创建/吊销/删除；`POST /observations/clear`；`PATCH /system/settings`、`POST /system/maintenance/cleanup`、`POST /runtime/log-level`。
- `GET /status` 返回 `{initialization:"initialized"|"uninitialized",publication:"not_configured"|"ready"|"pending"|"unavailable"}`。未认证时只返回可核实的初始化状态。`not_configured` 表示已初始化的数据库中没有保存的请求配置。存在请求配置时，有活动配置返回 `ready`，已有发布记录但无活动配置返回 `pending`，无发布记录返回 `unavailable`。`ready` 和 `pending` 表示本地发布状态，上游可达性需要独立核实。数据库状态无法核实时返回服务错误。
- HTTP 错误统一为 `{error:{code,message,field?,line?,column?,details?}}`。`line` 和 `column` 是从 1 起计的策略源码位置，附在校验失败返回上。`details` 可携带 `gateway_key_ids` 等当前冲突证据。常用错误码为 `invalid_input`（400）、`authentication_required`（401）、`forbidden`（403）、`not_found`（404）、`conflict`/`edit_baseline`/`commit_unknown`（409）、`unavailable`（503）。`commit_unknown` 表示不能判断持久结果，客户端读取当前状态供人工核实，避免自动重发创建。
- 创建/更新返回 `{result:{persistence:"saved",application:"applied"|"pending"|"failed"|"not_applicable"}, ...}`。创建另含 `id`，多对象创建各自返回编号。删除采用同一结果回报格式。明确未保存与提交未知采用不同错误。`application` 指本次已知应用状态，列表/详情和发布查询显示当前状态。`failed` 可随后在自动准备恢复后转为 `applied`。
- 列表返回 `{items:[...]}`。详情与编辑读取使用 `GET /资源/{id}`，返回 `{item,marks}`。`marks` 是按逻辑字段组织的不透明内容标记。`PATCH /资源/{id}` 仅提交本次变动字段，每项为 `{baseline,value}`，用 `null` 清除可选值。缺省省略该字段。对需维护的数组成员有独立编号的资源，PATCH 附带显式增加、修改与删除操作。`edit_baseline` 需要重新读取。

## 配置维护

| 资源 | 字段与操作 |
| --- | --- |
| `/upstreams` | `id`, `display_name`, `labels`, `default_base_url`, `proxy_id`, `connections`, `runtime_settings`, `policy_bindings`。连接以接口族为键，内容为 `{base_url,default_authentication?,endpoints}`，`default_authentication` 为可选接口级默认认证（`{mode:"bearer"}` 或 `{mode:"header",header_name,prefix}`，省略或 `null` 表示未设），`endpoints` 以 `版本/operation` 为键并使用路径值。`proxy_id` 为可选出站代理编号字符串，`null` 或省略表示直连。POST 创建，GET 列表或详情，PATCH 逐字段，DELETE 删除。 |
| `/proxies` | `id`, `display_name`, `url`, `username`, `password_set`。列表项另含 `upstream_count`；详情返回 `{item,marks,references:[{upstream_id,display_name?,enabled}]}`。POST 及 PATCH 可提交 `password`（`null` 表示清除），普通 GET 仅返回 `password_set` 不回显密码。`GET /proxies/{id}/secret` 返回 `{password}`。DELETE 遇到仍有上游引用（含停用项）时返回 `409 conflict`，`details` 包含 `upstream_ids`。 |
| `/credentials` | `id`, `upstream_id`, `display_name`, `labels`, `authentication`, `effective_authentication`, `model_access`, `policy_bindings`, `enabled`, `material_set`, `material_hint?`, `material_fingerprint`。`authentication` 以接口族为键，键存在表示显式绑定该接口，值为 `{mode:"inherit"}`（继承所属上游该接口默认认证）、`{mode:"bearer"}` 或 `{mode:"header",header_name,prefix}`（单独覆盖）；键缺省或 PATCH 提交 `null` 表示未绑定。`effective_authentication` 为只读回读视图，按已绑定接口返回 `{inherited,resolved,mode?,header_name?,prefix?,issue?}`。POST 及替换材料可提交 `material`。普通 GET 列表或详情永不回显原文，返回 `material_set:true`、只读截断指纹 `material_fingerprint`（`sha256:<原材料 UTF-8 SHA-256 前 8 字节 16 位小写十六进制>`，供外部脚本/插件无明文精确查重）及可选安全首尾掩码 `material_hint`（Unicode 字符数 `<12` 省略；`12–19` 留首 2 尾 2；`20–27` 留首 4 尾 4；`>=28` 留首 6 尾 4，中间以 `...` 连接）。`GET /credentials/{id}/secret`（仅密码会话）返回 `{material}`。POST、PATCH、DELETE、GET 沿资源操作。 |
| `/request-profiles` | `id`, `display_name`, `target_selection`, `native_passthrough_mode`, `routing`, `policy_bindings`。POST、GET、PATCH、DELETE 沿资源操作。目标声明及成员编辑见下文。 |
| `/gateway-keys` | `id`, `display_name`, `request_profile_id`, `enabled`, `material_hint?`。POST 生成材料，在成功响应另附 `material`。普通 GET 列表或详情省略明文材料，返回按同一掩码规则计算的可选 `material_hint`。`GET /gateway-keys/{id}/secret`（仅密码会话）返回 `{material}`。支持绑定和显示名编辑及删除。 |
| `/minimal-access` | POST `{upstream,credential,request_profile_display_name?,gateway_key_display_name?,native_passthrough_mode?}`。`native_passthrough_mode` 省略时默认 `"disabled"`。凭据按新建凭据输入，归属由组合操作赋予。提交后返回 `{upstream_id,credential_id,request_profile_id,gateway_key_id,material,result}`。 |
| `/upstream-access` | POST `{upstream,credentials:[...]}` 在同一事务创建上游与零至多份凭据。归属由组合操作赋予。提交后返回 `{upstream_id,credential_ids,result,qualifications}`，凭据编号按输入顺序返回。 |
| `/upstreams/{id}/credentials` | GET 返回此上游所属凭据的普通列表 `{items:[...]}`。 |
| `/credentials/{id}/qualification` | GET 查询已保存目标对的配置资格，返回 `{state,request_profiles,gaps}`。 |

接口族取值为 `openai`、`anthropic`、`gemini`（共 3 族、15 类操作、20 条固定 `POST` 入口；不纳入 `multipart/form-data` 上传端点与清单外操作）。端点 key 使用 `版本/operation`：

- `openai`（`v1`）：`v1/responses`（`POST /v1/responses`）、`v1/responses_compact`（`POST /v1/responses/compact`）、`v1/responses_input_tokens`（`POST /v1/responses/input_tokens`）、`v1/chat_completions`（`POST /v1/chat/completions`）、`v1/embeddings`（`POST /v1/embeddings`）、`v1/images_generations`（`POST /v1/images/generations`）、`v1/audio_speech`（`POST /v1/audio/speech`）、`v1/moderations`（`POST /v1/moderations`）。同一上游下 `openai` 共享接口连接 Base URL、凭据认证方式与凭据模型名单，各操作按需勾选启用。
- `anthropic`（`v1`）：`v1/messages`（`POST /v1/messages`）、`v1/count_tokens`（`POST /v1/messages/count_tokens`）。
- `gemini`（`v1` 与 `v1beta` 独立匹配，互不回退）：`v1/generate`、`v1/stream_generate_content`、`v1/count_tokens`、`v1/embed_content`、`v1/batch_embed_contents`，以及对应 `v1beta/*` 端点（分别对应 `POST /v1[beta]/models/{model}:generateContent`、`:streamGenerateContent?alt=sse`、`:countTokens`、`:embedContent`、`:batchEmbedContents`）。

`default_base_url` 是可选的公共默认地址。创建时在 `connections` 中列出的接口为已配置接口，`base_url` 非空表示显式覆盖，空字符串或省略表示继承默认地址。已保存的连接回读用空字符串表示继承。不存在连接项的接口保持未配置。上游结果中的 `effective_connections` 按接口返回 `{base_url,inherited,urls}`，`urls` 按端点键给出最终出站地址。Gemini 路径保留 `{model}` 占位。

`PATCH` 的连接变更以接口为键，`base_url`、`default_authentication` 与各端点各自提交标记及新值。端点空路径表示未配置。`default_authentication.value` 为 `{mode:"bearer"}` 或 `{mode:"header",header_name,prefix}` 设置默认认证，`null` 清除默认认证。将 `base_url.value` 设为空字符串恢复继承，设为 `null` 移除连接并须同时清除其 `default_authentication` 及剩余端点。将 `default_base_url.value` 设为 `null` 清空默认地址，同次保存须为仍配置的继承接口补齐覆盖或移除连接。默认地址、出站代理与运行设置各有独立标记。

凭据的 `authentication[interface]` 支持 `{mode:"inherit"}` 与上游、凭据独立保存：上游未配置该接口/默认认证，或后续清空/移除默认认证或改为 `bearer` 导致含空格材料不兼容时，均不阻断保存；此时 `effective_authentication[interface]` 返回 `resolved:false` 与对应 `issue`（`missing_upstream_connection`、`missing_upstream_default` 或 `invalid_bearer_material`），运行时排除该接口且绝不降级无认证。`POST /minimal-access` 仍要求至少一个接口同时具备非空端点与有效可解析认证。

出站代理 `url` 仅支持 `http`、`https` 与 `socks5` 协议（`socks5` 由代理端解析目标域名），须包含非空主机名与合法端口（`1–65535`，`http`/`https`/`socks5` 省略端口时沿用协议默认端口），禁止内嵌 `userinfo`、路径、查询串与片段。可选认证通过独立的 `username` 与 `password` 字段维护（`null` 清除，不可传空字符串）；`socks5` 认证须在有效 `username` 下配置 `password` 且字节长度均不超过 `255`；`http`/`https` 用户名不可含 `:`。上游新建（含 `/upstream-access` 与 `/minimal-access`）及编辑提交非空 `proxy_id` 时在同事务校验代理存在，不存在或格式错误返回 `400 invalid_input`；上游直连模式（`proxy_id: null`）显式忽略部署环境变量 `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`，代理故障绝不回退直连。

`/upstream-access` 创建后按整组实际相关的请求配置报告采用结果。无相关请求配置时为 `not_applicable`。任一对象失败时整组不写入，组合校验错误的 `error.field` 为 `upstream`、零起始的 `credentials.N`，或带子路径的字段（如 `upstream.policy_bindings.0.policy_id`、`credentials.1.policy_bindings`）。`/minimal-access` 与 `POST /credentials/{id}/replace` 的挂接校验错误分别使用 `upstream.` / `credential.` 前缀。

组合创建的 `qualifications` 以凭据编号为键，无凭据时为空对象。每项资格与单份资格查询同形，`state` 为 `known` 或 `unknown`，`request_profiles` 为已核实的两维条件匹配项 `[{id,display_name}]`，`gaps` 为已核实缺项 `[{native_interface,kind,reason?}]`，`kind` 为 `endpoint` 或 `authentication`；`kind:"authentication"` 时可选返回 `reason`（`unbound`、`missing_upstream_default` 或 `invalid_bearer_material`）。资格未知时，创建仍交付已核实的保存和采用结果。

请求配置的 `target_selection` 含 `upstream` 与 `credential` 两维，各为 `{allow_mode,allow:[],exclude:[]}`。`allow_mode` 为 `all` 或 `matching`。

条件为 `{id?,object_mode,object_ids:[],labels}`。`object_mode` 取 `none`、`ids` 或仅适用于凭据的 `by_upstream`。`labels` 为 `null` 或 `{mode,values:[]}`，`mode` 取 `all` 或 `any`。

请求配置 PATCH 可提交 `display_name`、`upstream_allow_mode`、`credential_allow_mode`、`native_passthrough_mode`、`routing`、`policy_bindings`，以及 `add_conditions:[{dimension,effect,input}]`、`edit_conditions:{[id]:{objects?,labels?}}`、`delete_conditions:[id]`。`objects` 的值形如 `{mode,ids}`。

`marks` 的字段如下，`m` 表示实际不透明字符串。接口返回尚未配置的连接或认证字段标记。

| 资源 | 标记结构 |
| --- | --- |
| 上游 | `{enabled:m,display_name:m,labels:m,default_base_url:m,proxy_id:m,runtime_settings:m,policy_bindings:m,connections:{openai:{base_url:m,default_authentication:m,endpoints:{"v1/responses":m,"v1/chat_completions":m,...}},...}}` |
| 出站代理 | `{display_name:m,url:m,username:m,password:m}` |
| 凭据 | `{enabled:m,display_name:m,labels:m,material:m,concurrency_limit:m,weight:m,priority:m,policy_bindings:m,authentication:{openai:m,anthropic:m,gemini:m},model_access:m}`。认证 PATCH 按接口提交各自标记，标记仅覆盖凭据自身声明源值（不含上游默认认证解析结果）。`model_access` 与 `policy_bindings` 各自作为整体编辑字段。 |
| 请求配置 | `{display_name:m,upstream_allow_mode:m,credential_allow_mode:m,native_passthrough_mode:m,routing:m,policy_bindings:m,conditions:{[id]:{objects:m,labels:m}}}` |
| 网关 Key | `{enabled:m,display_name:m,request_profile_id:m}` |

`native_passthrough_mode` 控制未登记模型的原生直通模式（创建时省略默认 `"disabled"`；非法取值返回 `400 invalid_input`，`error.field` 为 `"native_passthrough_mode"`）：
- `"disabled"`（默认）：关闭未登记模型直通，仅允许已登记公开模型。
- `"credential_models"`：仅凭据已采纳名单直通——未登记模型按协议解码后原字符串区分大小写完整精确匹配各合法目标凭据在对应原生接口族的已采纳名单（手工 M ∪ 筛选后的 D），仅命中的目标参与统一选路，无人包含返回 `503 no_target`；目标准备策略改写 `wire_model` 后仍须存在于所选凭据对应接口族的已采纳名单中，否则返回 `400 policy_failure`。
- `"any"`：任意模型直通——不检查凭据模型名单（名单为空或未配置均不限制），直接将当前请求配置下所有满足目标筛选、原生接口/端点与认证准入的合法目标纳入候选并按统一选路策略选择；目标准备策略允许改写为非空原始模型。

已登记公开模型始终优先且仅走公开模型映射规则，零命中返回 `503 no_target`，无论 `native_passthrough_mode` 为何值均不回退直通。`routing.allow_model_independent`（不适用于 Gemini）为独立原生分支，与 `native_passthrough_mode` 解耦。

`POST /credentials/{id}/replace` 接受 `{credential,references:[{request_profile_id,condition_id,objects_baseline}]}`，原子新建同上游凭据并替换明确选择的引用。引用由 `GET /request-profiles` 的目标声明定位，选定后用请求配置详情的 `marks.conditions[id].objects` 提交。

`POST /labels/rename-preview` 接受 `{dimension,from,to}`，返回 `{locations:[{dimension,id,condition,request_profile_id?}],scope_baseline}`。位置的 `dimension` 取 `upstream` 或 `credential`，`condition` 为布尔值；`condition:true` 时返回所属请求配置的 `request_profile_id`。请求可以用 `dimension:"both"` 同时选择两维。`POST /labels/rename` 另外接收 `scope_baseline`，据预览范围原子改名。

`POST /gateway-keys/{id}/state`、`POST /credentials/{id}/state` 与 `POST /upstreams/{id}/state` 接受 `{enabled,baseline,abort?}`，`baseline` 是详情 `marks.enabled` 的字段内容标记；省略标记拒绝请求，内容不匹配或运行期失效返回 `edit_baseline`。

只有停用可设置 `abort`。成功响应形如 `{result,restriction:{enabled,installed,abort_issued?,local_stop_confirmed?}}`，`installed` 表示当前限制状态已有本地证据。

## 账号、发布、模型、策略与观测

| 接口 | 请求和响应 |
| --- | --- |
| `GET /accounts`、`POST /accounts` | 列表显示 `{id,username,enabled}`。创建接受 `{username,password}`，返回编号。 |
| `POST /accounts/{id}/state` | `{enabled}`。停用失败可回 `conflict`；停用成功在同一事务内同步吊销目标账号名下全部有效管理 API 令牌（后续重新启用不复活旧令牌）。 |
| `POST /session/password` | `{current_password,new_password,revoke_tokens?}`，成功后当前及其他旧密码会话全部失效；`revoke_tokens` 默认 `false`，显式传 `true` 时同事务吊销当前账号名下全部有效管理 API 令牌。 |
| `GET /admin-tokens`、`POST /admin-tokens` | 仅密码会话。列表返回 `{items:[{id,account_id,account_username,display_name,token_prefix,scopes,created_at,expires_at?,last_used_at?,revoked_at?}]}`（按创建时间倒序、编号倒序）。POST 接受 `{display_name,scopes,expires_at?}`（`display_name` 去除首尾空白后 1–128 UTF-8 字节；`scopes` 为 `read` / `config:write` 非空去重子集；`expires_at` 可选 RFC3339 未来时刻或 `null` 表示永不过期），返回 201 `{id,item,token,result}`，其中完整 `token`（`rlm_...`）仅此一次交付且不可回读。 |
| `POST /admin-tokens/{id}/revoke`、`DELETE /admin-tokens/{id}` | 仅密码会话。`revoke` 不可逆地设置 `revoked_at`（已吊销时幂等成功）并返回 `{item,result}`；`DELETE` 永久删除记录（若仍有效同步立即失效）并返回 `{result}`。目标不存在返回 `404 not_found`。 |
| `GET /admin-tokens/current` | 仅有效管理 API 令牌（任意合法作用域均可调用，密码会话调用返回 `403 forbidden`）。返回 `{account:{id,username,enabled},token:{id,account_id,account_username,display_name,token_prefix,scopes,created_at,expires_at?,last_used_at?}}`，供外部脚本或插件做连通性与权限自检。 |
| `GET /publication` | 返回 `{items:[{request_profile_id,application,active,message?}]}`。`application` 取通用结果的应用状态，`active` 表示已有可用的活动输入。 |
| `/models` | 列表及详情返回 `{id,request_name,display_name,catalog_id,follow_catalog,rules}`，每条规则为 `{id,mode,pattern,ignore_case,enabled}`。POST 创建时可同时提供无编号的 `rules`。PATCH 改名及维护显示名走各自字段标记。`DELETE /models/{id}` 在同一事务删除指定公开模型及其所属规则并触发重发布。`POST /models/{id}/rules` 新规则，`PATCH /models/{id}/rules/{rule_id}` 编辑 `match:{baseline,value:{mode,pattern,ignore_case}}` 和/或 `enabled`，`DELETE` 删除指定规则。详情的 `marks.rules[rule_id]` 返回两个字段标记。 |
| `/policies` | 列表返回 `{id,display_name,line_count,upstream_count,credential_count,request_profile_count}`（引用数计入停用项）。详情返回 `{item:{id,display_name,source},marks:{display_name,source},references:[{owner_kind,owner_id,display_name?,position,enabled,recovery_memory,runtime_active}]}`。POST 接受 `{display_name,source}`，PATCH 用两个字段自己的 `{baseline,value}`。源码校验错误使用统一位置格式。 |
| `/observations` | `GET` 返回 `{items,next_cursor?,coverage}`，可按 `since`、`until`（RFC3339 request 开始时间）、`caller_id`、精确 `model`、`reasoning_effort`、`outcome`（`ok` \| `failed` \| `canceled`）与不透明分页游标 `cursor` 筛选，`limit` 为 1–200。查询、聚合分析及清理详见下文。 |

`DELETE /policies/{id}` 删除未引用的源码。仍有引用（含停用项）时返回 `conflict`，`details` 包含 `upstream_ids`、`credential_ids`、`request_profile_ids`。

请求配置、上游与凭据统一使用有序数组 `policy_bindings` 维护策略挂接（最多 8 项，无挂接时回读为空数组 `[]`），每项为 `{policy_id,enabled,recovery_memory}`。创建省略取空，PATCH 省略不修改，提交空数组 `[]` 清空，提交 `null` 返回 `400 invalid_input`。列表作为单一字段按完整顺序与各项字段计算 `marks.policy_bindings` 基线。校验失败返回 `400 invalid_input` 并附 `error.field`：超限为 `policy_bindings`，单项 `policy_id` 格式错误、不存在、不可编译（附 `line`/`column`）或同列表重复（含停用项）为 `policy_bindings.<i>.policy_id`。`GET /policies/{id}` 的 `references` 列出全部已保存引用（按 `owner_kind`、`owner_id`、`position` 排序，`owner_kind` 取 `request_profile`、`upstream` 或 `credential`，`position` 从 1 起计，`runtime_active` 表示该引用当前是否已进入运行采用）。

请求配置的 `routing` 建立和编辑使用 `{soft_affinity?,selection?,upstream_weights?,upstream_priorities?,credential_weights?,credential_priorities?,track_responses?,session_sources?,session_header?,allow_model_independent?,capacity_wait_mode?,capacity_wait_timeout_ms?,capacity_wait_max_queue?,allow_retries?,max_attempts?,allow_possible_duplicate?,failover_statuses?,failover_transport_errors?,failover_duplicate_transport_errors?,retry_mode?,same_target_max_attempts?,same_target_retry_delay_ms?,retry_rules?,sse_keepalive_interval_sec?,sse_keepalive_precommit?,sse_keepalive_precommit_delay_sec?,stream_first_byte_timeout_sec?,stream_idle_timeout_sec?,non_stream_timeout_sec?,save_policy_error_text?,save_upstream_error_text?,dynamic_tiering?,model_list_mode?}`。

`routing.soft_affinity` 显式启用客户会话软粘性，默认关闭。设置 `session_sources` 或 `session_header` 只声明来源，不开启软粘性，也不改变独立的 `track_responses`。

`selection` 取 `weighted` 或 `priority`，省略时缺少内置多目标选择声明。`upstream_weights`、`upstream_priorities`、`credential_weights` 与 `credential_priorities` 的键为编号字符串，语义为**请求配置按需覆盖**：仅当对象 ID 显式出现在映射中时覆写该对象的默认权重或优先级（包含显式覆写优先级为 `0`），未出现的对象自动继承其自身默认值；权重取值 `1–1,000,000`，优先级为非负整数（高值优先）。PATCH 的 `routing` 带独立字段标记。

上游 `runtime_settings` 为 `{concurrency_limit?,weight?,priority?,cooldown_ms?,cooldown_statuses?,cooldown_transport_failure?}`，凭据有独立的 `concurrency_limit`、`weight` 与 `priority`。其中 `concurrency_limit` 与 `cooldown_ms` 为 0 或省略代表关闭相应限制；`weight` 合法范围为 `0`（省略/未设，运行时按 `1` 处理）或 `1–1,000,000`；`priority` 为非负整数（默认 `0`，高值优先）。非法值返回 `400 invalid_input`。上游随 `runtime_settings` 标记编辑，凭据 `concurrency_limit`、`weight`、`priority` 各自以同名标记编辑。

请求配置的并发满额有界等待由 `routing.capacity_wait_mode`、`routing.capacity_wait_timeout_ms` 与 `routing.capacity_wait_max_queue` 声明，并受进程内保守全局排队上限（`4096`）兜底保护：
- `routing.capacity_wait_mode`：
  - `"reject"`（默认；规范化回读 JSON 中省略，同时清空并省略 `capacity_wait_timeout_ms` 与 `capacity_wait_max_queue`）：不排队；高优先级满额时立即溢流至同层或较低优先级的可用候选，全部不可用时返回 `503 no_target`。
  - `"wait_when_exhausted"`：优先立即路由至任意当前可用的合法候选（含较低优先级）；仅当固定候选集全部不可用且至少存在一个仅因 `concurrency_limit` 满额受阻的非故障合法候选时，进入单配置 FIFO 有界队列等待任一合法目标释放槽位。
  - `"wait_highest_priority"`：在 `selection: "priority"` 下，当排除停用、撤销、被动冷却与运行态自动隔离后的当前最高生效优先层全员并发满额时，先进入 FIFO 有界队列仅等待该最高优先层释放槽位，最长等待 `capacity_wait_timeout_ms`；超时仍无高优空槽时立即执行单次非等待溢流尝试发往当前可用的较低优先层，仍无可用目标则以 `429 capacity_wait_timeout` 失败（绝不叠加二次等待）。在非 `priority` 政策或不存在较低优先层时等效于全满单次等待。
- `routing.capacity_wait_timeout_ms`（整数 `1–300000` 毫秒）与 `routing.capacity_wait_max_queue`（整数 `1–1000`）：当 `capacity_wait_mode` 为 `"wait_when_exhausted"` 或 `"wait_highest_priority"` 时必填；当 `capacity_wait_mode` 为 `"reject"` 或省略时规范化清空并在回读中省略。非法模式、数值越界或启用等待时缺少有效正整数均返回 `400 invalid_input`，`error.field` 对应 `routing.capacity_wait_mode`、`routing.capacity_wait_timeout_ms` 或 `routing.capacity_wait_max_queue`。
- 运行态与数据面行为：仅作用于**首次发送准入**（后续故障转移/重试 attempt 与 Starlark 策略显式延迟均不排队，也不与单请求 60 秒累计纯退避等待上限叠乘）；仅等待并发满额（`concurrency_limit`），绝不等待停用、撤销、被动冷却或自动隔离目标，若排队期间所等候集合全部转为非满额阻挡则立即唤醒退出（返回 `503 no_target`，或在 `wait_highest_priority` 下存在可用健康低优先层时立即溢流）；采用基于槽位释放的事件驱动 FIFO 唤醒（无轮询），唤醒后在整请求固定快照内重核认证、限制、冷却/隔离、容量、软粘性与 Responses 硬引用再原子占槽（最后槽位争抢未得时自动重核剩余可用候选）；客户端取消与请求总截止时间优先于等待超时（立即退队、不记 attempt、不触发冷却）；`sse_keepalive_precommit` 仅在首次并发准入通过后启动，保持 `429` 拒绝语义干净。触发单配置队列上限或进程全局上限（`4096`）时数据面返回 `429 Too Many Requests`（`code: "capacity_queue_full"`），等待超时返回 `429 Too Many Requests`（`code: "capacity_wait_timeout"`），与 `503 no_target` 区分。

请求配置的 `routing.max_attempts` 是单次请求总尝试数，含首次调用，可设为 1 到 32，缺省为 3。后续尝试需开启 `allow_retries`。内置故障转移/重试与脚本显式继续动作默认允许原样重放当前未修改的业务正文；单次请求累计纯等待硬上限为 60 秒（不含上游通信与响应耗时）。

默认兜底策略的触发条件由 `failover_statuses`（触发并同时授权重复发送的 HTTP 错误码，范围 `400–599`）与 `failover_transport_errors`（触发的传输失败类别：`connect`、`write`、`timeout`、`response`、`other`）组成。

已发送或发送事实未知的传输失败须命中全局 `failover_duplicate_transport_errors` 才允许重发（同时约束默认兜底策略与 `retry_rules`）；确认未发送的传输失败（如 `connect` 及建连前 `timeout`）无需命中重复发送列表。脚本主动申请继续且请求可能已送达上游时，仍受独立的 `allow_possible_duplicate` 约束。重复执行许可缺省关闭。

默认兜底策略使用统一的四态调度模式 `retry_mode`（默认 `failover_only`，省略时生效）：`failover_only`（仅 0ms 切换其他未尝试可用候选）、`failover_first`（先 0ms 切换其他候选，无可用候选再同渠道延迟重试）、`same_target_first`（先同渠道延迟重试至单候选上限，再 0ms 切换其他候选）或 `same_target_only`（仅同渠道延迟重试，绝不切换其他候选）。当 `retry_mode` 允许同渠道重试时，`same_target_max_attempts` 为单候选尝试次数上限（含首次，范围 `1–32`，0 或省略表示跟随 `max_attempts`），`same_target_retry_delay_ms` 为同渠道重试固定间隔（范围 `0–30000` 毫秒，默认 `0`）。当 `retry_mode` 为 `failover_only` 或省略时，落库省略 `retry_mode`、`same_target_max_attempts` 与 `same_target_retry_delay_ms`，但越界或非法取值仍返回 `400 invalid_input`。

内置同渠道延迟重试在安排等待前，先检查目标、凭据与上游三粒度的运行态自动隔离（挂起）状态及剩余有效冷却时长：若目标已挂起或剩余冷却时长严格大于生效的 `same_target_retry_delay_ms`，则直接跳过本次内置同渠道重试而不等待（`same_target_first` 立即切换其余可用候选；否则停止并透传未提交的上游响应，不空等返回 `503 continuation_unavailable`）。

请求配置支持可选有序列表 `routing.retry_rules`（最多 16 条，按顺序首条命中生效），在 `allow_retries: true` 时优先于默认兜底策略独立生效。每条规则形如 `{statuses?,transport_errors?,mode,same_target_max_attempts?,same_target_retry_delay_ms?}`：
- `statuses`（可选，每项 `400–599`）与 `transport_errors`（可选，`connect`/`write`/`timeout`/`response`/`other`）至少一项非空；`mode` 必填，取 `failover_only`（仅 0ms 切换其他候选）、`same_target_only`（仅同渠道延迟重试，绝不换源）、`same_target_first`（先同渠道重试至单候选上限再 0ms 换源）或 `failover_first`（先 0ms 换源，无其他可用候选再同渠道重试）。
- `same_target_max_attempts`（可选，`1–32`；省略继承顶层 `same_target_max_attempts` 或 `max_attempts`）与 `same_target_retry_delay_ms`（可选，`0–30000`；省略继承顶层 `same_target_retry_delay_ms` 或 `0`，显式传 `0` 表示 0ms 且不继承顶层）在 `mode:"failover_only"` 时禁止填写，越界、缺必填项或非法组合均返回 `400 invalid_input`。
- 自触发并集与回退语义：规则命中 `statuses` 直接触发并隐式授予对应 HTTP 状态的可能重复执行许可（同 `failover_statuses`）；命中 `transport_errors` 直接触发，但已发送或发送事实未知的传输失败仍须命中顶层 `failover_duplicate_transport_errors`，未获许可时直接停止而不穿透至后续规则或默认兜底策略。未命中任何规则的失败回退至默认兜底策略（`failover_statuses`、`failover_transport_errors` 与 `retry_mode`/`same_target_max_attempts`/`same_target_retry_delay_ms`）。单次请求内每次 attempt 均按当次失败事实独立匹配 `retry_rules`，共享 `max_attempts` 与 60 秒累计纯等待上限。

`routing.sse_keepalive_interval_sec` 配置已提交 SSE 流的空闲保活间隔（范围 `0–300` 秒，0 或省略表示关闭）。启用后，当上游已返回未压缩（无 `Content-Encoding` 或 `identity`）的 `text/event-stream` 且响应已向客户端提交时，若在 SSE 帧边界空闲达到设定间隔，网关向客户端写入标准注释帧 `: keep-alive\n\n` 并立即刷新；不影响重试边界、观测报告与 TTFT 统计。

`routing.sse_keepalive_precommit`（默认 `false`，仅在 `sse_keepalive_interval_sec > 0` 时保留，否则落库省略）为显式慢 TTFB 兼容开关，可搭配 `routing.sse_keepalive_precommit_delay_sec`（范围 `0–600` 秒，0 或省略表示沿用 `sse_keepalive_interval_sec`；仅在 `sse_keepalive_interval_sec > 0` 且 `sse_keepalive_precommit` 为 `true` 时保留，否则落库省略，非法取值仍返回 `400 invalid_input`）：仅对确认的流式请求（Gemini `streamGenerateContent?alt=sse`、`openai/responses` / `openai/chat_completions` / `openai/images_generations` / `anthropic/messages` 请求体顶层 `"stream": true`，以及 `openai/audio_speech` 请求体顶层 `"stream_format": "sse"`）生效，且仅在首次并发容量准入通过后才启动计时与预提交（确保并发排队的 `429` 拒绝响应干净交付）；若按整请求累计等待上游响应头（跨换源/重试不重置）达到有效预提交阈值仍未提交，网关提前向客户端写入 `200 text/event-stream` 并立即发送首帧 `: keep-alive\n\n`，此后按 `sse_keepalive_interval_sec` 周期继续保活，且出站请求将 `Accept-Encoding` 设为 `identity`（若上游仍返回 `gzip` 则解压续接）。在写出首个上游业务事件前仍允许按既有规则换源/重试；但一旦触发预提交，将放弃上游响应头透传，全部尝试失败或最终上游返回非 `2xx`/非 SSE 时，改为输出对应协议的 SSE 错误帧并关闭流（不伪造成功尾标，观测不记为正常 `committed`）。

请求配置支持三项可选的上游单次 attempt 超时保护（单位秒，范围 `0–3600`，`0` 或省略表示关闭/不限，非法取值返回 `400 invalid_input`）：
- `routing.stream_first_byte_timeout_sec`：仅对确认的流式请求（Gemini `streamGenerateContent?alt=sse`、`openai/responses` / `openai/chat_completions` / `openai/images_generations` / `anthropic/messages` 请求体顶层 `"stream": true`，以及 `openai/audio_speech` 请求体顶层 `"stream_format": "sse"`）生效，限制单次 attempt 从发起到收到上游响应头的等待时间；若上游返回 `2xx` SSE，则延至收到首个非空响应体原始字节。超时按 `timeout` 传输失败处理（触发上游 `cooldown_transport_failure`，并可经 `failover_transport_errors`/`failover_duplicate_transport_errors` 或策略 `AttemptResult` 换源/重试）；若不再重试，返回 `504`（`code: "upstream_timeout"`；预提交模式改发对应协议的 SSE 错误帧）。
- `routing.stream_idle_timeout_sec`：仅对进入读取阶段的 SSE 响应生效，限制两次从上游读取响应体数据的最大静默间隔（仅计阻塞读上游耗时，不被网关发送的 `: keep-alive` 重置，也不因慢客户端写背压误触发）。超时立即中断上游释放并发占用、不透明重试、记录 `incomplete`/`partial` 与 `transport_error: "timeout"`，并触发上游 `cooldown_transport_failure`。
- `routing.non_stream_timeout_sec`：对非流式请求（含其余全部非流式操作及返回二进制音频流的 `openai/audio_speech`）生效，限制单次 attempt 从发起到响应读取完成的总时间。响应头前超时按 `timeout` 参与冷却与获准重试（无重试时返回 `504 upstream_timeout`）；响应头到达后读正文超时则中断传输、释放并发占用、记录 `incomplete`/`timeout` 并触发 `cooldown_transport_failure`（未向客户端提交时返回 `504 upstream_timeout`）。客户端取消与管理强中止优先级高于网关配置超时，绝不归类为 `timeout`。

`routing.model_list_mode` 控制数据面本地合成标准模型列表与单模型查询（`GET /v1/models`、`GET /v1/models/{model}`、`GET /v1beta/models`、`GET /v1beta/models/{model}`）的暴露策略，合法枚举为 `disabled`（认证并取得活动配置后返回 `404`）、`public_only`（仅返回当前接口族与版本下至少存在 1 个合法目标候选的已登记公开模型）与 `public_and_passthrough_models`（默认值，省略或未设置时生效；包含上述可访问公开模型，当 `native_passthrough_mode` 为 `credential_models` 或 `any` 时，再合并当前接口族与版本下合法目标凭据已采纳名单中的原始模型 ID 并去重，且与任一已登记公开模型重名的原始 ID 不得补入；在 `credential_models` 下列表展示的直通集合与实际可调用直通集合严格一致，在 `any` 下列表仅表达可发现名单，不限制调用未列出的原始模型 ID）。非法取值返回 `400 invalid_input`。

`GET /catalog?q=...&limit=...` 查询 Models.dev 本地目录索引，返回 `{items:[{id,name}],fetched_at?,unavailable?}`。首次拉取前返回空列表。数据库已记录版本但缺少可用索引且对应文件无法读取或核验时，返回空列表和 `unavailable:true`，省略 `fetched_at`。此时无法核查基准，已采纳的跟随范围保留。

`POST /catalog/refresh` 接收 `{}` 并显式刷新。下载失败使用下述 `catalog_fetch_failed` 格式。成功刷新可恢复本地目录索引。

`GET /catalog?base_id=完整基准ID` 额外返回 `base_found` 与 `candidates:[{wire_id,matches:[{credential_id,upstream_id,native_interface}]}]`。候选保留目录原始完整调用 ID，matches 按各凭据当前有效名单精确对照；无匹配不等于禁止手工采纳。该对照不表示全部运行资格或供应商实时可调用。

基准暂缺时 `base_found:false`，已保存关联与规则保持。采纳通过现有新增规则入口保存 `mode:"exact",pattern:wire_id,ignore_case:false`，仍需管理员明确提交。

凭据 `model_access` 以接口族为键。当前声明为 `{mode:"discovery",models:[...],catalog_path?,catalog_filter?,catalog_exclude?,auto_update?,response_scope?}`。这些字段随 `model_access` 的字段标记编辑。目录筛选支持以下声明。

| 声明 | 目录贡献 |
| --- | --- |
| 省略 | 没有目录贡献。 |
| `{mode:"all"}` | 完整快照中的所有 ID。 |
| `{mode:"selected",selected:[...]}` | 已选择的完整 ID 与完整快照的交集。空选择产生空结果，暂缺 ID 保留在声明中。 |
| `{mode:"regex",include?,exclude?}` | 先保留 `include` 命中的 ID，再删除 `exclude` 命中的 ID。两个条件分别可空。Go 正则默认对原始 ID 进行区分大小写的局部搜索，`(?i)` 可忽略大小写。无效表达式返回 `400 invalid_input`。 |

先从筛选结果扣除 `catalog_exclude`，再与手工 `models` 取并集。手工填写的同一 ID 仍保留在已采纳名单中（参与公开映射与 `credential_models` 直通匹配）。开启 `auto_update` 须保存明确的 `catalog_filter`，关闭时保留最近完整目录及其贡献。

有效凭据启用自动更新后，后台安排首次获取，随后每小时更新。服务启动时也安排已启用凭据的首轮获取。保存回复独立于后台获取结果。

`POST /credentials/{id}/refresh-models` 接收 `{native_interface,adopt_catalog?}`。缺省返回完整 `{models}` 供勾选手工采纳。显式传入 `adopt_catalog:true` 时要求已有保存的目录筛选，完整成功后替换快照并返回 `{models,result}`。获取失败或结果不完整时保留最近完整快照。

`POST /upstream-models/preview` 接收 `{native_interface,base_url,catalog_path?,proxy_id?,authentication,material}`，其中地址为客户端按本次草稿解析的有效 Base URL，`proxy_id` 为可选已保存出站代理编号（省略或 `null` 表示直连且忽略进程代理环境变量；传入已保存代理编号时服务端直接按保存代理及其认证材料发起预览，不向浏览器回显代理密码）。完整成功返回 `{models:[...]}`，空名单返回空数组。此读操作只返回预览候选。客户端在结果到达及采纳时检查获取顺序和当前来源，明确选中的 ID 作为手工输入随配置提交。

以上两个入口的目录获取失败返回 `catalog_fetch_failed`。`error.details.kind` 的取值如下。

| `kind` | HTTP | 含义 |
| --- | --- | --- |
| `upstream_http_status` | 502 | 上游返回非 200，`details.upstream_status` 保存其数字状态。上游 401、403 或 404 也使用此格式 |
| `upstream_unreachable` | 502 | 请求上游失败，例如连接失败 |
| `timeout` | 504 | 目录请求或正文读取超时。出站分页共享同一截止时间，并受更早的请求截止时间约束 |
| `invalid_response` | 502 | 响应格式无效或目录不完整 |
| `response_too_large` | 502 | 达到响应字节数、模型数、分页或游标上限 |
| `canceled` | 408 | 出站获取被取消且仍可交付错误响应 |

错误只携带可公开的失败类别和状态码，管理会话鉴权沿通用错误约定。取消只读获取后可以重新发起。采纳操作的回复丢失时，通过已保存目录和发布状态核实当前结果。

本地验证失败返回 `400 invalid_input`。下表列出的校验随错误返回 `field` 和 `details.reason`，其中 `<interface>` 取所选原生接口。

| `details.reason` | `field` |
| --- | --- |
| `invalid_native_interface` | `native_interface` |
| `invalid_base_url` | `base_url`、`default_base_url` 或 `connections.<interface>.base_url` |
| `invalid_catalog_path` | `catalog_path` 或 `model_access.<interface>.catalog_path` |
| `invalid_proxy_id`、`proxy_not_found` | `proxy_id` |
| `invalid_authentication`、`invalid_material` | `authentication`、`material` |
| `missing_connection`、`missing_authentication` | `connections.<interface>`、`authentication.<interface>` 或 `connections.<interface>.default_authentication` |
| `upstream_disabled`、`credential_disabled` | `upstream.enabled`、`enabled` |
| `missing_catalog_filter` | `model_access.<interface>.catalog_filter` |

`GET /credentials/{id}/catalog-models?native_interface=...` 返回 `{state:"absent"|"available",models:[...],total?,snapshot_id?,refresh}`。`models` 包含未筛选的完整快照，可用于本地搜索和分批显示。

完整空名单的状态为 `available`，同时有 `total:0` 和 `snapshot_id`。`absent` 时省略 `total` 和 `snapshot_id`。`refresh` 同下述刷新状态，独立于已存的快照。

`POST /upstream-models/filter-preview` 接收 `{native_interface,model_access,credential_id?,snapshot_id?,models?,include_models?}`。已有凭据可用 `credential_id` 指定保存的来源快照。附带列表查询的 `snapshot_id` 可固定浏览时的名单，快照内容已变时返回 `409 conflict`。

草稿可使用保存前获取成功的完整 `models`，`[]` 表示完整空名单。`models` 与 `credential_id` 只能提供其一。草稿输入沿用管理 JSON 请求体的 2 MiB 上限。

此接口使用同一个完整快照计算 `{state:"available",matched_total,effective_total}`。`include_models:true` 时同时返回 `matched_models` 与 `effective_models`。来源尚无完整快照时仅返回 `{state:"absent"}`。成功预览只交付本次计算结果。

`GET /credentials/{id}/catalog-status?native_interface=...` 返回当前运行期 `{state:"unknown"|"current"|"refresh_failed",last_attempt_at?,last_success_at?}`。刷新失败保留已有完整名单及最近成功证据；重启后无证据返回 unknown，不把未知当作成功或清空模型范围。

策略挂接的 `recovery_memory` 保存在 `policy_bindings` 各项内。`routing.save_policy_error_text`（布尔值，默认 `false`）显式开启当前请求配置下的可取得策略错误文本采集与持久化；`routing.save_upstream_error_text`（布尔值，默认 `false`）显式开启有界上游错误文本采集与持久化，涵盖已缓冲的非流式非 `2xx` 响应、SSE `error`/`response.failed` 帧、策略预读缓冲的错误响应，以及内置故障转移放弃未缓冲非 `2xx` 非二进制响应前的短超时有界前缀窥探（默认 ≤4 KiB / ≤100 ms）。两项开关均在请求开始时固定，共用同一诊断文本通道（独立短保留期默认 24 小时、单条 512B / 单请求 4096B 预算、已知秘密与 URL 查询串脱敏、`scope:"text"` 清理及 `?text=true` 门控）。`routing.dynamic_tiering`（布尔值，默认 `false`）显式开启动态档位分层；开启后在硬准入与硬约束、静态最高可用 `priority` 层内先按绝对门槛过滤健康降级档，再结合软粘性保护与同池相对性能档位（`fast` / `normal` / `slow`）按生效权重分流。

`routing.session_sources` 保存有序来源，每项为 `{id,kind,name,group?}`。`kind` 取 `header`、`query` 或 `json`，JSON 路径使用点分对象成员。第一项有值但不可用时结束查找，只在缺失时检查下一项。同一个显式 `group` 共用会话命名空间。简写 `session_header` 在有序来源为空时使用。

`model_access.openai.response_scope` 为空时按凭据定位严格续接范围，仅作用于 `openai` 接口族的 `responses` 操作。同一上游中显式填写相同非空值的凭据可共享该范围，发送前仍核验当前模型许可、原生上下文和限制。修改跟随 `model_access` 的字段标记。

### Starlark 回调输入与预提交窗口

策略 `facts` 提供 `original_model` 与 `original_model_state`（available/missing/invalid/ambiguous/unavailable）、当前准备值 `model`、`version`。

响应准备另含 `selected_wire_model`、实际 `wire_model`、`sending`、`transport_error`、`attempt_state`、`upstream_id`、`credential_id`。目标准备（`prepare_request` 且 `scope == "target"`）与响应/尝试窗口（`response_headers`、`response_body`、`response_frame`、`attempt_result`）的只读 `ctx.facts` 另提供四项整数进度字段：`attempt`（从 1 起计的当前尝试序号）、`max_attempts`（当前请求配置生效总尝试上限，缺省为 3）、`same_target_attempts`（当前逻辑候选上含本次在内的尝试次数，从 1 起计）与 `remaining_candidates`（固定候选快照内其余未尝试、当前获准且可用的候选数）。未发送本地失败也形成相应事实；这些事实不自动授予继续或重复执行许可。

- 目标准备及恢复窗口中的 `ctx.previous_failure` 提供上一真实 attempt 的可得状态、发送事实及目标，首次调用中为空。`ctx.previous_text()` 和 `ctx.previous_json()` 返回在额度内保留的上一实际出站业务正文。`ctx.replay_*()` 读取下一次准备所用的业务输入，`ctx.final_*()` 读取最近要发送的业务正文。读取方法返回值及可用性错误。
- 响应窗口中的 `ctx.continue_plan` 提供当前已提出的 `{action,delay_ms}`。继续计划可为 `stop`、`retry_same` 或 `reselect`，实际请求由宿主按已保存权限、当前限制和 `routing.max_attempts` 执行。单步 `continue.delay_ms` 上限为 30000 毫秒（30 秒，与内置同渠道固定间隔上限对齐），并与内置同渠道重试共享单请求 60 秒累计纯等待上限（超单步上限或剩余等待预算即拒绝该计划，不缩短等待）；脚本显式延迟保持两阶段接纳与到期重核语义，不受内置冷却预检跳过。
- `response_body`、`response_frame` 与 `attempt_result` 窗口同时提供剔除受保护头后的只读 `ctx.headers` 字典（无响应头的传输失败返回空字典 `{}`），供脚本结合有界错误正文读取 `retry-after` 等普通响应头；头修改权限仍仅限于 `prepare_request` 与 `response_headers` 窗口。
- 各策略窗口中的 `ctx.runtime_health` 提供当前目标的只读实时健康快照字典（仅当存在可识别目标时提供，否则为 `None`），包含 `error_rate`（浮点，0–1）、`smoothed_ttfb_ms`（整数或 `None`）、`tokens_per_sec`（浮点或 `None`）、`in_flight`（整数）、`tier`（`"fast"` | `"normal"` | `"slow"` | `"degraded"`）、`cooldown`（布尔）、`suspended`（布尔）、`sample_count`（整数）；该视图严格只读，脚本不得改写。
- 响应处理窗口（`response_headers`、`response_body`、`response_frame`）与尝试结果窗口（`attempt_result`）可返回受控隔离动作 `isolate`（字典）：`{"scope": "target"|"credential"|"upstream", "mode": "cooldown"|"suspend", "duration_ms"?: int, "reason": string}`。其中 `mode:"cooldown"` 须提供正整数 `duration_ms`（宿主按安全上限裁剪，最大 3600000 ms）；`mode:"suspend"` 挂起隔离直至管理员手动解除。宿主核验目标归属、当前活动配置相容性与安全边界后统一安装运行态阻挡，不修改数据库启停配置，也不越过固定候选快照或已提交响应边界。
- `response_headers` 可返回 `buffer`，其中 `max_bytes` 指定从 1 字节到默认输入限额 256 KiB 的预读范围，`allow_passthrough` 表达范围内无法完成处理时是否允许保持原响应。显式预提交读取等待上限为 5 秒。非流式窗口使用完整正文，SSE 按完整 frame 调用 `response_frame`。当上游响应 `Content-Type` 为二进制媒体类型（`audio/*`、`image/*`、`video/*`、`application/octet-stream`）且非 SSE 时，跳过正文观测缓冲（观测状态记为 `not_applicable`，不计入 `malformed_json` 或 `entity_limit`）与 `response_body` 策略窗口，直接流式透传原响应体；仍保留 `prepare_request`、`response_headers` 与 `attempt_result` 策略窗口。
- 严格 Responses 的首个 ID 必要观察各有 5 秒等待上限，按实际 JSON 或 SSE 形态执行。这项等待上限作用于必要观察阶段，普通 SSE 透传和后续正常流式交付继续沿各自传输生命周期。

### 运行态健康与冷却管理

- `GET /runtime/health` 返回当前进程运行期事实：`{scope:"current_process",started_at,window_seconds:3600,bucket_seconds:300,in_flight_total,waiting_capacity_total,upstreams:[...],credentials:[...],cooldowns:[...]}`，其中 `waiting_capacity_total` 为当前进程内处于并发满额排队等待状态的活跃请求总数。支持可选查询参数（非法值返回 `400 invalid_input`）：
  - `upstream_id`（正整数）：过滤该上游、其所属 `credentials` 及关联 `cooldowns`；默认同时为该上游及其所属凭据填充 `buckets`（12 个 5 分钟时段分桶，按时间由旧到新排列），并在该上游项填充 `short_window_targets`。
  - `credential_id`（正整数）：过滤该凭据、其所属 `upstream`（若在有效集合中）及关联该凭据或该凭据所属上游级（`scope:"upstream"` 且 `upstream_id` 匹配）的 `cooldowns`；默认同时为该凭据填充 `buckets` 和 `short_window_targets`（凭据 `health_tier` 仍继承所属上游挂起状态）。
  - 同时传入 `upstream_id` 与 `credential_id` 时按交集过滤。
  - `include_buckets`（布尔字符串 `1`/`true`/`0`/`false`，大小写不敏感；空或未传默认 `false`）：为 `true` 时为返回的全部 `upstreams` 和 `credentials` 填充固定 12 桶 `buckets`。
  - 重启后窗口、最近调用/失败摘要与冷却状态归零，不引入主动探测。
- `upstreams` 项为 `{upstream_id,in_flight,waiting_capacity,concurrency_limit,active_cooldowns,active_suspensions,health_tier,last_call_at?,last_success_at?,last_failure?,short_window?,short_window_targets?,window,buckets?}`，`credentials` 项为 `{credential_id,upstream_id,in_flight,waiting_capacity,concurrency_limit,active_cooldowns,active_suspensions,health_tier,last_call_at?,last_success_at?,last_failure?,short_window?,short_window_targets?,window,buckets?}`：
  - `waiting_capacity` 为当前活跃排队请求中监听该上游或该凭据的关联排队请求数（单个排队请求内按上游/凭据分别去重）；因单个排队请求可同时监听多个候选，各上游或各凭据的 `waiting_capacity` 之和可重叠并大于 `waiting_capacity_total`。
  - `health_tier` 取 `"normal"`、`"degraded"` 或 `"suspended"`（无近期调用且无阻挡时为 `"normal"`）；`short_window` 为短窗口实时健康汇总 `{sample_count,error_rate,smoothed_ttfb_ms?,tokens_per_sec?}`。
  - `last_call_at`、`last_success_at` 与 `last_failure` 保留在当前进程生命周期内（不随 1 小时滑动窗口滚出而消失，重启重置）：每次记录均按规范化 UTC 时刻更新 `last_call_at`，`success_2xx` 更新 `last_success_at`，`rate_limited_429`/`client_4xx`/`server_or_transport` 更新 `last_failure`，而 `canceled` 不更新 `last_success_at` 与 `last_failure`。`last_failure` 为结构化摘要 `{at,outcome,status?,transport_error?,transport_error_detail?,upstream_error_code?,native_interface?,wire_model?,credential_id?}`（全内存，绝不包含自由错误文本、正文或密钥）。
  - `short_window_targets` 仅在传入 `upstream_id` 时填充于对应上游项、传入 `credential_id` 时填充于对应凭据项（无活跃短窗口子目标时省略），每项为 `{credential_id,native_interface,wire_model,degraded,sample_count,error_rate,smoothed_ttfb_ms?,tokens_per_sec?,last_updated_at?}`，按 `degraded` 优先、`error_rate` 降序、`sample_count` 降序、`credential_id` 升序、`native_interface` 升序、`wire_model` 升序排列，最多返回前 24 条。
  - `buckets` 在 `include_buckets=true` 或传入 `upstream_id` 时填充于 `upstreams[]`，在 `include_buckets=true`、传入 `upstream_id` 或传入 `credential_id` 时填充于 `credentials[]`。`window` 与每个 `bucket` 包含结果分类计数 `{total,success_2xx,rate_limited_429,client_4xx,server_or_transport,canceled}` 及有样本时返回的客观耗时统计：`window` 包含 P50/P95 分位（`ttfb_p50_ms?`、`ttfb_p95_ms?`、`ttft_p50_ms?`、`ttft_p95_ms?`、`duration_p50_ms?`、`duration_p95_ms?`）；每个 `bucket` 包含 `start`、`end` 及各指标（`ttfb`、`ttft`、`duration`）有样本时返回的最小/P50/P95/最大耗时与样本数（`ttfb_min_ms?`、`ttfb_p50_ms?`、`ttfb_p95_ms?`、`ttfb_max_ms?`、`ttfb_samples?`、`ttft_min_ms?`、`ttft_p50_ms?`、`ttft_p95_ms?`、`ttft_max_ms?`、`ttft_samples?`、`duration_min_ms?`、`duration_p50_ms?`、`duration_p95_ms?`、`duration_max_ms?`、`duration_samples?`，无样本时省略）。成功率在展示层按 `success_2xx / (total - canceled)` 计算，排除客户端取消；无近期调用时 `total` 为 `0`。
- `cooldowns` 列出当前仍生效的被动冷却与运行态自动隔离（挂起）目标：`{kind,scope,upstream_id,credential_id?,native_interface?,version?,operation?,wire_model?,trigger,reason?,trigger_status?,level?,until?,remaining_ms}`，其中 `kind` 取 `"cooldown"` 或 `"suspend"`，`scope` 取 `"target"`、`"credential"` 或 `"upstream"`，`trigger` 取 `status_429`、`status_5xx`、`status_4xx`、`transport_failure`、`auth_failure`、`insufficient_balance`、`model_not_found` 或 `policy_isolate`；`kind:"suspend"` 且无自动过期时省略 `until` 且 `remaining_ms` 为 `0`。
- `GET /runtime/in-flight` 返回当前进程数据面仍在执行的请求只读快照：`{scope:"current_process",captured_at,total,truncated,items:[...]}`。支持可选查询参数 `caller_id`、`upstream_id`、`credential_id`、精确 `wire_model` 与 `limit`（默认 200，合法范围 1–200；非法参数返回 `400 invalid_input`）。`items` 按 `started_at` 降序、`id` 降序排列，`total` 为截断前匹配总数。每项为 `{id,started_at,elapsed_ms,caller_id?,request_profile_id?,operation?,model?,stage,attempts_completed,completed_attempts?,diagnostic_count?,has_diagnostic_text?,current_attempt?}`；其中在首次并发满额排队等待槽位期间 `stage` 为 `"waiting_capacity"`（此时尚未开始 attempt，不含 `current_attempt`），正在执行上游调用时 `current_attempt` 为 `{ordinal,started_at,elapsed_ms,upstream_id,credential_id,native,version,operation,wire_model,phase,status?,response_mode?,ttfb_ms?,ttft_ms?}`，其中 `phase` 取 `waiting_response`、`response_headers`、`streaming` 或 `delivering`。`completed_attempts` 为该在途请求已完成历史尝试的有界有序列表，每项为 `{ordinal,started_at,finished_at,elapsed_ms,upstream_id,credential_id,native,version,operation,wire_model?,status?,state,transport_error?,transport_error_detail?,upstream_error_code?,response_mode?,ttfb_ms?,ttft_ms?,has_diagnostic_text?}`。该接口只读进程内存，绝不返回诊断文本正文，不写库，也不计入观测统计与保存覆盖。
- `GET /runtime/in-flight/{id}/diagnostics` 返回指定在途请求在当前进程内存中记录的结构化诊断，响应形态 `{items:[...]}` 及 `?text=true` 门控与 `GET /observations/{id}/diagnostics` 一致；仅读进程内存，不写库。当 `id` 当前不在途（如请求已结束或不存在）时返回 `404 not_found`（客户端可回退查询 `GET /observations/{id}/diagnostics`）。
- `POST /runtime/cooldowns/clear` 沿统一管理会话鉴权，统一解除被动冷却与运行态自动隔离（挂起）：支持全局一键解除 `{"scope":"all"}`、按上游批量解除 `{"upstream_id":"..."}`、按凭据批量解除 `{"credential_id":"..."}`（或显式 `scope:"credential"` / `scope:"upstream"`）或按单条目标精确解除 `{"credential_id":"...","native_interface":"...","version":"...","operation":"...","wire_model":"..."}`。返回 `{"cleared":N}`；目标当前未处于冷却或隔离时幂等返回 `{"cleared":0}`。该操作不修改持久配置，也不中断在途请求。
- `POST /runtime/log-level`（仅密码会话，所有管理 API 令牌禁止）用于进程内存级日志级别热切换，不持久化至数据库，重启后恢复启动参数/环境变量确定的默认级别。请求体接受 `{level:"debug"|"info"|"warn"|"error",duration_sec?}`（`duration_sec` 省略或 `0` 表示持续至下次修改或重启；设为 `60–86400` 且与启动默认级别不同时到期自动回退默认级别）。返回 `{logging:{current_level,startup_level,format,add_source,revert_at?}}`。

### 系统设置与数据维护

- `GET /system/settings`（密码会话或含 `read` 作用域的管理 API 令牌）返回全局系统设置、默认值、分段编辑标记、环境变量锁定信息与观测逻辑水位：`{item,defaults,marks,env_locks,retention_state}`。
  - `item` 含 5 个逻辑分组（`marks` 按同名 5 个键提供不透明 HMAC 字段标记，`defaults` 返回同构系统默认值）：
    - `observation`：`{main_ttl_sec,diagnostic_ttl_sec,max_groups,rollup_5m_ttl_sec,rollup_1h_ttl_sec}`（默认 `604800` 秒 / `86400` 秒 / `100000` 组 / `172800` 秒（48 小时） / `7776000` 秒（90 天）；合法范围 `1–31536000` 秒、`1–31536000` 秒、`1–1000000` 组、`3600–2592000` 秒（1 小时–30 天）、`86400–31536000` 秒（1 天–365 天））。对应环境变量 `RELAY_LEAF_OBSERVATION_TTL`、`RELAY_LEAF_DIAGNOSTIC_TTL`、`RELAY_LEAF_OBSERVATION_MAX_GROUPS`、`RELAY_LEAF_ROLLUP_5M_TTL`、`RELAY_LEAF_ROLLUP_1H_TTL` 若在启动时显式设置，则锁定对应字段为只读并列入 `env_locks`（键为点分路径如 `"observation.main_ttl_sec"`、`"observation.rollup_5m_ttl_sec"`、`"observation.rollup_1h_ttl_sec"`，值为环境变量名）；未设置时以数据库为权威且跨重启保留。两级预聚合留存与主明细留存及 `max_groups` 独立解耦。
    - `cleanup`：`{observation_reclaim_interval_sec,responses_auto_cleanup,responses_cleanup_interval_sec,expired_admin_token_retention_days,catalog_orphan_cleanup}`（默认 `60` 秒 / `true` / `3600` 秒 / `0` 天关闭 / `true`；合法范围 `10–86400` 秒、`60–86400` 秒、`0–3650` 天）。
    - `catalog`：`{models_dev_auto_update,models_dev_refresh_interval_sec,upstream_refresh_interval_sec}`（默认 `true` / `3600` 秒 / `3600` 秒；周期合法范围 `300–604800` 秒）。
    - `health`：`{short_window_sec,degraded_min_samples,degraded_error_rate,degraded_ttfb_ms,auto_suspend_auth_failure,auto_suspend_insufficient_balance,auto_suspend_model_not_found,cooldown_max_escalation_sec}`（默认 `60` 秒 / `3` 样本 / `0.5` / `15000` ms / `true` / `true` / `true` / `600` 秒；合法范围 `10–600` 秒、`1–100`、`0.05–1.0`、`500–300000` ms、`10–86400` 秒）。
    - `lifetimes`：`{admin_session_ttl_sec,soft_affinity_ttl_sec,response_binding_ttl_sec,response_binding_max_entries,recovery_memory_ttl_sec}`（默认 `43200` 秒 / `1800` 秒 / `86400` 秒 / `100000` 条 / `1800` 秒；合法范围 `300–2592000` 秒、`60–86400` 秒、`60–604800` 秒、`1000–1000000` 条、`60–86400` 秒）。修改会话/粘性/续接/恢复记忆时限仅作用于新建立或续期记录，不回溯修改已有记录截止时刻。
  - `retention_state` 为只读观测逻辑截断水位 `{main_until?,text_until?,text_formed_until?,rollup_5m_until?,rollup_1h_until?}`（零值省略）。
- `PATCH /system/settings`（仅密码会话，所有管理 API 令牌永久禁止）按分组提交本次变更：`{observation?:{baseline,value},cleanup?:{baseline,value},catalog?:{baseline,value},health?:{baseline,value},lifetimes?:{baseline,value}}`（至少包含一个分组，基线不匹配返回 `409 edit_baseline`）。若试图修改 `env_locks` 锁定的字段值，返回 `400 invalid_input`（`field` 为点分路径，`details:{reason:"env_locked",env:"..."}`）。缩短 `observation` 留存或容量会立即单调前推逻辑水位，调长绝不复活历史数据。提交后热生效并立即唤醒后台任务，返回 `{item,defaults,marks,env_locks,retention_state,result}`。
- `GET /system/overview`（密码会话或含 `read` 作用域的管理 API 令牌）返回实例运行概览、存储规模与后台维护进度（不回显文件系统路径、DSN 或任何密钥）：
  - `runtime`：`{version,commit,build_date,started_at,uptime_sec,go_version,db_engine,logging:{current_level,startup_level,format,add_source,revert_at?},observation_queue:{queued,capacity,recent_gap_count},memory:{active_sessions,max_sessions,soft_affinity_entries,soft_affinity_capacity,recovery_memory_entries,recovery_memory_bytes,recovery_memory_max_entries,recovery_memory_max_bytes,active_cooldowns,active_suspensions,response_cache_entries,in_flight_requests}}`。
  - `storage`：`{db_engine,sqlite?:{file_bytes,page_size,page_count,freelist_pages,reclaimable_bytes,journal_mode,auto_vacuum},postgres?:{database_bytes},tables:{observations_total,observations_with_text,observations_oldest_at?,attempt_observations_total,rollup_request_rows,rollup_attempt_rows,rollup_error_rows,response_bindings_total,response_bindings_expired,admin_tokens_total,admin_tokens_inactive},catalog_cache:{file_count,total_bytes,orphan_file_count,orphan_bytes,models_dev_fetched_at?}}`。
  - `maintenance`：`{last_observation_trim_at?,last_observation_trim_error?,last_responses_cleanup_at?,last_responses_cleanup_deleted,last_admin_token_cleanup_at?,last_admin_token_cleanup_deleted,last_catalog_orphan_cleanup_at?,last_catalog_orphan_cleanup_deleted,last_vacuum_at?}`。
- `POST /system/maintenance/cleanup`（仅密码会话，所有管理 API 令牌永久禁止）执行受控单项维护动作，请求体为 `{action}`：
  - `observations_trim`：立即执行一次观测留存修剪与物理回收，返回 `{action,completed}`。
  - `response_bindings`：物理删除全部已过期的 Responses 续接绑定记录，返回 `{action,deleted}`。
  - `admin_tokens`：物理删除全部已过期或已吊销的管理 API 令牌记录，返回 `{action,deleted}`。
  - `catalog_orphans`：清扫本地目录缓存中的孤立临时文件与非当前版本的旧快照文件，返回 `{action,deleted_files,freed_bytes}`。
  - `sqlite_compact`：仅 SQLite 支持（PostgreSQL 返回 `400 invalid_input`），串行执行 `VACUUM` 整理数据库文件空间（并发触发返回 `409 conflict`），返回 `{action,before_bytes,after_bytes,freed_bytes}`。

### 观测查询

- `GET /observations` 的 request 行为 `{id,started_at,finished_at?,caller_id?,request_profile_id?,operation?,model?,reasoning_effort?,stage,error_code?,error_status?,delivery?,attempts:[...]}`（网关本地拒绝或终止时填充 `error_code` 与 `error_status`），支持按 `since`、`until`（RFC3339 request 开始时间）、`caller_id`、`request_profile_id`、精确 `operation`、精确 `model`、精确 `reasoning_effort`、`outcome`（`ok` | `failed` | `canceled`，非法值返回 `400 invalid_input`）、`limit`（1–200）及不透明游标 `cursor` 筛选；存在下一页时响应附带不透明 `next_cursor`，非法 `cursor` 返回 `400 invalid_input`。`attempt` 另含出站 `reasoning_effort?`、响应形态 `response_mode`（`sse`、`non_stream` 或 `none`）、客观耗时 `ttfb_ms?`（出站开始到收到上游 HTTP 响应头）、`ttft_ms?`（仅 SSE 流式且非 gzip 延迟解压时，出站开始到首个合法 SSE 事件到达）、`canceled?`（客户端取消标记）、细分传输错误子原因 `transport_error_detail?`（`dns` | `tls` | `connect_refused` | `proxy_auth` | `proxy_connect` | `first_byte_timeout` | `idle_timeout` | `attempt_timeout` | `transport_timeout` | `connection_reset` | `eof`，保留原有五类 `transport_error` 粗分类）以及已知有限协议白名单上游错误码 `upstream_error_code?`（仅限 OpenAI/Anthropic/Gemini 已知协议错误码白名单）。输出速率仅由前端/查询层基于可靠 `output_tokens` 与有效生成耗时派生，不写入原始报告。
- `POST /observations/clear`（仅密码会话，所有管理 API 令牌永久禁止）接受 `{scope,until,include_rollups?}`，返回 `{logical_complete,physical_complete,result}`：
  - `scope: "text"`：仅清理所选 request 开始范围的显式诊断文本，保留主记录与预聚合汇总。
  - `scope: "main"`：清理主记录组（`relay_request_observations`、所属 `relay_attempt_observations` 索引行与显式诊断文本）；可选布尔参数 `include_rollups` 默认 `false`，为 `true` 时同步按时间桶边界（向下对齐至 5 分钟 / 1 小时整桶，含覆盖截止时刻的边界桶）单调推进 `rollup_5m_until`/`rollup_1h_until` 并物理删除对应预聚合行。
  - `scope: "rollup"`：仅按时间桶边界（向下对齐至 5 分钟 / 1 小时整桶，含覆盖截止时刻的边界桶）单调推进 `rollup_5m_until`/`rollup_1h_until` 并物理删除预聚合汇总，不删除主明细记录。
- `GET /observations/attempts` 按 attempt 开始时间筛选，接受 `since`、`until`、`caller_id`、`limit`、`cursor`、`upstream_id`、`credential_id`、精确 `wire_model`、精确 `reasoning_effort` 与 `outcome`（`ok` | `rate_limited` | `client_error` | `server_or_transport_error` | `canceled` | `failed`，非法值返回 `400 invalid_input`）。返回 `{items:[{request_id,ordinal,...attempt}],next_cursor?,coverage}`（`attempt` 含上述 `transport_error_detail?`、`upstream_error_code?` 等全部字段）；存在下一页时附带不透明 `next_cursor`，非法 `cursor` 返回 `400 invalid_input`。
- `GET /observations/attempts/stats` 按上述相同条件统计实际匹配的 attempt，另支持可选 `group_by`（`upstream`、`credential`、`wire_model`、`caller` 或 `reasoning_effort`，非法值返回 `400 invalid_input`）。`limit` 与 `cursor` 只作用于列表。`GET /observations/stats?view=delivery|all` 按 request 开始时间及可选 `caller_id`、`request_profile_id`、`operation`、`model`、`reasoning_effort`、`outcome`（`ok` | `failed` | `canceled`）取相应视图。两个入口返回 `{stats:{count,groups,unclassified,unknown_start?,outcomes?,latency?},breakdown?,coverage}`。其中 `groups` 按 12 个计量语义分组分别汇总，键为 `openai_generation`（`openai/responses` + `openai/chat_completions`）、`anthropic_generation`（`anthropic/messages`）、`gemini_generation`（`gemini/generate` + `gemini/stream_generate_content`）、`openai/responses_compact`、`openai/responses_input_tokens`、`openai/embeddings`、`openai/images_generations`、`openai/audio_speech`、`openai/moderations`、`anthropic/count_tokens`、`gemini/count_tokens`、`gemini/embeddings`；`outcomes` 为 `{total,success_2xx,rate_limited_429,client_4xx,server_or_transport,canceled}`，`latency` 为明细精确分位 `{ttfb_p50_ms?,ttfb_p95_ms?,ttfb_samples,ttft_p50_ms?,ttft_p95_ms?,ttft_samples,duration_p50_ms?,duration_p95_ms?,duration_samples}`；传入 `group_by` 时返回 `breakdown:{group_by,items:[{key,count,outcomes,latency,groups,unclassified}]}`，按 `count` 降序、`key` 升序排列。
- `GET /observations/analytics`（密码会话或含 `read` 作用域的管理 API 令牌）基于两级 UTC 预聚合（5 分钟桶与 1 小时桶，按请求用量、尝试性能、错误诊断三张窄维度表存储）执行宏观趋势、多维排行、分桶拆解趋势与错误分析，不单独建 UTC 天表。
  - 查询参数：
    - `since`、`until`（RFC3339 时间范围；`since > until` 返回 `400 invalid_input`）；
    - `series_step`：可选 `auto`（默认） | `5m` | `1h` | `day`，按查询时间范围自动选择 5 分钟或 1 小时桶（`day` 基于 1 小时桶按 `tz_offset_min` 归组为调用方本地自然日），非法值返回 `400 invalid_input`；
    - `tz_offset_min`：可选整数（默认 `0`，范围 `-720–840`，调用方本地时区相对 UTC 的分钟偏移，仅影响本地自然日归组），非法值返回 `400 invalid_input`；
    - 维度筛选：可选 `caller_id`、`request_profile_id`、`model`、`operation`、`reasoning_effort`、`upstream_id`、`credential_id`、`wire_model`；
    - 排行与诊断参数：可选 `breakdown_by`（单维排行维度，默认 `model`：`caller`、`model`、`upstream`、`credential`、`wire_model`、`request_profile`、`operation` 或 `reasoning_effort`，非法值返回 `400 invalid_input`）与 `top_n`（单维排行及错误诊断 Top N 上限，默认 `15`，范围 `1–50`）。
  - 响应形态：`{resolution:"5m"|"1h",series_step:"5m"|"1h"|"day",tz_offset_min,latency_mode:"histogram_estimated",latency_cap_ms,retention,summary,series,breakdown,breakdown_series,errors,coverage}`：
    - `latency_mode` 明确标示预聚合延迟 P50/P95 为固定对数区间直方图合并估算值，区别于明细精确分位；`latency_cap_ms` 返回当前直方图封顶上界（`3600000` 毫秒，即 60 分钟，超出上界的样本落入溢出桶并在分位估算触顶时返回该值）；各延迟对象同时提供不受封顶影响的精确平均值（`ttfb_avg_ms?`/`ttft_avg_ms?`/`duration_avg_ms?`）与样本数。
    - `retention` 为 `{detail_retained_after,rollup_5m_retained_after,rollup_1h_retained_after}`，返回当前查询时刻主明细与两级预聚合的有效逻辑保留起始边界（RFC3339 时间戳）。
    - `summary` 汇总查询范围内的请求总量、一次成功率、重试次数与重试兜底成功数、尝试总量与 5 类结果分布（`outcomes`）、估算延迟分位与精确均值、流式有效输出速率（由 `stream_output_tokens` 与 `stream_gen_ms` 累加量派生）以及按 12 个计量语义分组的相容 Token 汇总（`groups`，严格不跨组混加、不补零）。
    - `series` 返回按 `series_step` 由旧到新排列的时序点数组（含时间边界、请求/重试/结果计数、延迟估算分位与均值、流式输出速率及相容 Token 分组）。
    - `breakdown` 为 `{dimension,scope:"request"|"attempt",items}`，返回所选单维按 `count` 降序、`key` 升序排列的 Top N 多指标排行（覆盖 `caller`/`model`/`upstream`/`credential`/`wire_model`/`request_profile`/`operation`/`reasoning_effort`）。其中 `upstream`/`credential`/`wire_model` 固定为 `scope:"attempt"`，`model`/`request_profile`/`operation` 固定为 `scope:"request"`；跨表共享维度 `caller` 与 `reasoning_effort` 默认采用 `scope:"request"` 并双侧合并输出请求侧与尝试侧指标（含 `attempt_count`、`outcomes`、`latency`、`tokens_per_sec` 等，`groups` 优先取请求侧并在为空时回退尝试侧），当查询仅含尝试侧筛选（`upstream_id`/`credential_id`/`wire_model`）且不含请求侧专属筛选（`request_profile_id`/`model`/`operation`）时自动切换为 `scope:"attempt"`，仅按匹配尝试预聚合行生成排行以避免未过滤请求行混入。
    - `breakdown_series` 为 `{dimension,scope:"request"|"attempt",top_keys,has_other,points:[{start,end,items:[{key,count,groups?}],other?:{key:"__other__",count,groups?}}]}`，按与 `breakdown` 一致的 `dimension` 与 `scope` 输出零额外查询的分桶趋势拆解序列。`top_keys` 取 `breakdown.items` 前最多 5 个键；`points` 与顶层 `series` 严格 1:1 对齐（长度、顺序及 `start`/`end` 一致），各时间点 `items` 按 `top_keys` 顺序仅返回当前槽位 `count > 0` 的桶，其余不在 `top_keys` 且 `count > 0` 的键合并至 `other`（`key:"__other__"`）并将 `has_other` 置 `true`；各桶与 `other` 的 `groups` 保持 12 语义组隔离，且与 `series` 对应口径的计数与相容 Token 汇总守恒。
    - `errors` 为 `{total,by_kind:{gateway,upstream,transport,policy},items}`，返回错误总量、4 类错误分类汇总及错误诊断 Top N 数组（按 `kind`=`gateway` | `upstream` | `transport` | `policy`、`code`、`upstream_id?`、`model?` 汇总计数）。
    - `coverage` 沿用既有保存覆盖与缺口语义，诚实回报已知缺口且不补零。
- `GET /observations/{id}/diagnostics` 返回结构化 `items`。每项包含 `source?`（`policy` | `upstream`，省略的历史记录按 `policy` 解释）、`attempt?`、`window?`、`category`、`status?`、`error_code?`、`at`、`text_state?`、`text?`、`truncated?`；上游错误诊断使用 `source:"upstream"`、`category` 取 `upstream_error` 或 `upstream_sse_error`、`window` 取 `response` 或 `failover`（并按需填充 `status` 与白名单 `error_code`）；单策略挂接失败时另含 `owner_kind`（`request_profile`、`upstream` 或 `credential`）、`owner_id`、`position`（从 1 起计的本位置启用列表顺序，跳过缺失钩子不重排）、`policy_id` 与 `revision`；多策略冲突或执行单元累计预算耗尽时改填 `scope`（`request_profile`、`target` 或 `response`），不归因到最后一项。显式传入 `text=true` 获取仍有资格的脱敏有界诊断文本。

观测列表及统计的 `coverage` 无可核实缺口时仍为 `"unverified"`。有证据时返回 `{state:"unverified",scope:"global",known_gaps:[{since,until,reason}]}`，按当前保留范围和查询时钟裁切。全局缺口不归因于某个调用方或目标；已保存样本统计不补造缺失记录，也不声称完整。

模型、策略与观测的具体负载随实现接入继续登记。本节和配置表都描述客户端接入约定。可用状态从实际服务与联调结果核实。
