# 管理端 OpenAI SIWC 授权

管理员在“账号管理 → 创建账号 → OpenAI → OAuth”的授权步骤中选择 **Sign in with ChatGPT（SIWC）**，生成链接后在浏览器登录并授权。浏览器跳转到 `http://127.0.0.1:1455/auth/callback` 后，把地址栏的**完整回调地址**粘贴回管理端，再点击“完成授权”。即使该本地页面无法打开，也可以复制地址栏；不需要在部署服务器上开放 1455 端口。

首次注册的完整回调包含 `code`、`state` 和已签发的 `client_id`。仅在服务端会话已绑定
issued client 时，returning 回调才可省略 `client_id`；提供不同值会被拒绝。管理端已有账号
重授权携带 `account_id` 复用 client/host 并绑定原 subject；新授权失败后通过
`registration_id` 复用已加密保存的 pending issued client，不重复注册。
换票成功后管理端仍保留 pending registration，直到创建成功或显式重置；
切换代理会重置授权会话，避免用另一代理完成旧会话。

## 账密 + 2FA 自动授权

- 在“创建账号 → OpenAI → 账密 + 2FA”或“授权守护”的新账号导入中选择
  Codex OAuth（默认）或 Sign in with ChatGPT（SIWC）。新账号名称可留空，
  后端按邮箱生成名称；提交按钮显示“开始授权”，不会先创建空账号。
- 提交中锁定登录字段和协议；离开该模式或关闭弹窗后清理账密、TOTP 和协议状态，
  关闭前请求的迟到结果不会关闭新弹窗或显示旧提示。
- 已有 SIWC 账号支持“外部自动授权”。绑定已有账号时不传 `oauth_profile`，
  由后端按账号当前凭据确定协议，不把默认 Codex 强加给 SIWC 账号。
- no2api 创建并持有 OAuth session、换票、保存和刷新 token；`sub-convert`
  只执行账密/2FA 登录并返回完整 `callback_url`，不兑换或返回 token。

## 协议与实现位置

本实现参考 [CLIProxyAPI v8.0.57](https://github.com/router-for-me/CLIProxyAPI/tree/c2f402b) 的 `internal/auth/codex/siwc_auth.go`，保留本项目账号、代理和刷新架构。该参考版本的 HEAD 是 `c2f402b`；上游协议变化时应重新核对源码。

| 环节 | SIWC 行为 |
| --- | --- |
| 授权 URL | `https://auth.openai.com/api/accounts/authorize`，使用 `dynamic_agent_client`、Sub2API 标识、设备 UUID、state、nonce、PKCE S256 |
| 请求 scope | `openid profile email offline_access resource.invoke chatgpt.tokens.use.direct` |
| token 兑换与刷新 | `https://auth.openai.com/api/accounts/oauth/token`，发送已签发 `client_id` 和 `resource=https://api.openai.com/v1` |
| 账号凭据 | 继续保存为 OpenAI OAuth 账号，`credentials.auth_mode=siwc`，保留 `client_id`、scope、设备 UUID、access token、refresh token 与过期时间 |
| 模型请求 | 默认通过 `https://api.openai.com/v1/responses`；WebSocket 使用相同源的 `wss` 地址；账号自定义上游继续使用已有地址校验策略 |
| 提示缓存 | 原生 Responses 保留客户端的 `prompt_cache_key`。HTTP 入站缺少明确会话时按调用方 Key 和账号隔离出站会话头；推导值不写入客户端用量记录的会话字段，不能单独授权续接。 |
| 请求适配 | HTTP/SSE、非流式收集和 WS 使用对应协议字段；独立 compact 端点不对 SIWC 开放；不压缩请求，不发送 ChatGPT workspace、Codex 模拟与桌面证明头 |
| 用量与重置 | 管理端 OpenAI 额度卡对 SIWC 账号查询 WHAM 5 小时/7 天等官方窗口、reset credit 数量/过期时间，并调用 reset-credit consume；请求使用 SIWC agent UA、Bearer token 和账号 principal |

`POST /api/v1/admin/openai/generate-auth-url` 支持 `flow=siwc`、SIWC 专用 `account_id` 和 `registration_id`，响应带 `registration_id`；省略 flow 时沿用 Codex OAuth。`exchange-code` 和 `create-from-oauth` 支持完整回调 URL 作为 `code`，或显式的 `code`、`state`、`client_id` 字段。接口继续经过管理端鉴权与权限校验。

服务端会话持有 flow、回调地址、nonce、设备与 PKCE；回调不能更换 token 端点、redirect
URI 或代理。SIWC redirect 严格使用 `http://127.0.0.1:PORT/auth/callback`。换票前原子消费
会话，同一 code 即使结果不明也不重复提交。初次换票校验 ID token 签名、固定 issuer/JWKS、
issued-client audience、azp、exp/iat、nonce 和 sub，再检查 Token response 的 direct scope。
`email` 与 `siwc_subject` 只来自验证结果，不从 Codex 专有 claims 推断工作区。

SIWC refresh 已接入全凭据/proxy CAS intent、加密 receipt 和 owner fencing。结果不明时
保留 intent，不重放旧 refresh token；receipt 可本地恢复。省略 ID token/scope 时保留
已验证身份和旧 grant，显式空 scope 不视为省略。请求与后台刷新均走 durable executor。
稳定 host 保存在数据目录 `.siwc-host-id`；pending registration 使用现有 settings 表加密保存。
returning URL 带 retained `id_token_hint`，新 ID token 仍须验证原 subject。
可解析的 `earliest_refresh_at` 遵守上游时间；未知格式保留原值，并回退到 access token
过期时间，不永久冻结刷新。手动重授权从生成链接时捕获 `_token_version`，换票返回
`expected_token_version`；`apply-oauth-credentials` 用完整凭据和代理 CAS 提交，
拒绝晚到结果覆盖新 grant。请求、后台、管理端和 CRS 不再对 durable refresh 二次写回。
普通账号编辑在事务行锁内重读并保留当前 SIWC grant、刷新 journal 和版本，
名称、模型映射或代理设置不会回滚已经完成的 token 轮换。
刷新结果保存在服务端加密 receipt 后，ID token 按 receipt 的接收时间验证，
签名、issuer、audience 和 subject 校验仍完整执行；实时换票继续按当前时间验证。
只有传输层明确标记为 POST 前失败时，刷新 owner 才 CAS 撤销自己的 intent；
已发送或结果不明仍不重放旧 refresh token。撤销未确认返回存储待确认错误。
authguard 已接入 SIWC callback-only owner、候选验证和原子提交；成功重授权清理旧刷新日志。
authguard 重试复用同一 registration；提交结果不明时先读取 durable job，已进入 sync
阶段只恢复缓存发布，不重复登录。授权巡检使用 `GET /v1/models`，不发测试推理。
只有 HTTP 200 且目录中至少有一个有效模型标识时，巡检才返回 `no_issue`。兼容
`data[].id` 和 `models[].slug/id`。空列表、错误页、截断响应和其他 2xx 返回
`verification_unavailable`，巡检任务记录为 `inspection_failed`，不会发起重授权。
目录检查仅验证目录可访问性，无法据此确认某个模型的图片、工具或上下文能力。
令牌过期且预刷新失败时，巡检核对当前授权和持久化刷新日志。只有同一份授权已明确
失效才交给重授权流程。429 和 5xx 即使带有失效错误码也保留待确认状态，不重发旧令牌。
客户端配置、权限/资格、额度和 token 失效分别处理，前几类不循环账密重登。Codex/PAT 刷新路径不变。
SIWC token 不用于 ChatGPT 后台账号信息和训练隐私设置请求。

独立 `/v1/images/generations` 和 `/v1/images/edits` 选号时排除使用官方公共端点的 SIWC，
避免图片操作的 401 使同一账号的文本请求进入冷却。显式配置的自定义中转按原有图片能力判断。
Responses 中的图片输入、独立图片接口和账号手动测试各自处理。SIWC 不使用普通 OAuth 的
ChatGPT App conversation、Sentinel 或全局 Codex 中转覆盖。Live、Excel/BPS 与 Spark 影子账号功能不适用于此认证模式；额度查询和 reset credit 是独立的 WHAM 管理路径，不依赖这些功能。

## Responses 请求与工具历史

SIWC 账号会跳过 Codex 自动画图桥接。只上传图片不会附带 `image_generation`、
`tool_choice=auto` 或画图指令。客户端显式声明的画图工具仍受分组权限与账号策略约束，
能否使用取决于模型和上游资格。远程图片下载失败或尺寸超限需单独排查。

普通及透传 HTTP、旧版 `/responses/compact` 和原生 WebSocket 均执行 SIWC 预检。网关按原始
`call_id` 配对，区分函数、自定义工具与客户端搜索，保留并行回执、密文和附件。
只有独立出现的文本、图片、文件内容块会被包装为消息。工具参数对象转为字符串时保留
JSON 数字原文。未被引用的消息、推理和工具回放 ID 会被清理。
同一请求内，`function_call` 和 `custom_tool_call` 按工具族与原始 `call_id` 分别配对。
调用、回执或整对历史重复时，内容等价且重复调用之后有匹配回执，才保留首份调用和
首份回执。明确标记为未完成的项不参与合并。对象字段顺序、排版和等价字符串转义
不影响判断。数字原文、数组顺序、参数和结果字符串、扩展字段必须一致。
不同 `call_id` 的并行调用保持原顺序。
冲突、重复调用后缺回执或仅有重复增量回执时仍返回 `invalid_tool_pair`。
`error.param` 使用原始 `input` 下标，例如 `input[45].call_id`。混入 Chat 格式的
`assistant.tool_calls` 展开为多项后，仍按展开和去重前的位置报错。WS 增量帧可依赖上一轮，
转 HTTP 后会复核合并历史。上述处理不依赖下方的旧工具输出去重请求头。
客户端搜索检查回执配对与结果结构，仍使用原生搜索协议。Chat Completions 转给
Responses 时保留合法的工具 ID，避免 `call_x` 和 `fc_x` 被合并。

### 可选的旧工具输出去重

默认保留工具输出全文。愿意接受历史表示改变的客户端可发送单个请求头
`X-Sub2API-Tool-History: dedup`。删除此头即可关闭，网关不向上游发送此头。
普通 HTTP 和透传 Responses 请求、无续接的首个 WS 帧达到 8 MiB 才检查。
至少 64 KiB 且完全相同的旧纯文本结果只保留第一份原文，后续重复项替换为
指向第一份结果序号的文字。调用、回执和当前轮内容保留。它不会缩短唯一的超长输出。

超过 16,384 项或候选文本累计超过 32 MiB 时跳过去重。续接、预热、未结束轮次、
引用、密文、代理消息、附件、结构化工具结果和无法确认结构的历史受到保护。
只有出现最终答复（`phase=final_answer`，或未给出 phase 且 `status=completed`）
并收到下一条用户消息后，旧轮次才参与去重。旧版 HTTP `/responses/compact`、
HTTP Responses Lite 与按 Key 恢复的工具历史不参与去重。

### 上游拒绝

Responses 的 HTTP 错误和首次语义输出前的 SSE 错误按结构化错误码识别。
`subscription_sharing_user_not_eligible` 映射为 403，
`subscription_sharing_unsupported_capability` 映射为 400。
已发出 SSE 保活时写入 `response.failed`。这两类明确拒绝保留错误码，
不根据用户文本匹配，不触发换号或同账号重试。429 沿用限流处理。

## 主要源码

- 协议与 token 校验：`backend/internal/shared/openai/oauth.go`、`siwc.go`、`siwc_identity.go`。
- 认证、注册与刷新：`backend/internal/application/upstream/openai/openai_oauth_service.go`、`openai_siwc.go`、`siwc_registration.go`、`siwc_refresh_journal.go`。
- 重授权 CAS：`backend/internal/application/upstream/openai/siwc_reauthorization.go`；host 文件适配：`backend/internal/infrastructure/repository/siwc_host_identity.go`，通过 `ports.SIWCHostIdentity` 注入。
- 上游 HTTP 客户端：`backend/internal/infrastructure/repository/openai_siwc.go`。
- 模型请求适配见 `backend/internal/application/gateway/openai_siwc_gateway.go`、`openai_siwc_input.go`、`openai_siwc_history.go`、`openai_siwc_rejection.go` 与 `openai_siwc_probe.go`。
- 管理端入口：`frontend/src/features/admin-accounts/presentation/widgets/OAuthAuthorizationFlow.vue`、同域 OAuth composable 和 datasource。

## 请求适配

- Responses、Chat 转 Responses、Messages 转 Responses 和 WS 使用同一份 SIWC 请求计划，分别生成实际传输需要的 envelope。预处理保留客户端 `stream` 偏好，HTTP 上游仍使用 SSE，非流式结果由网关聚合。按[官方 preview 限制](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations)省略 `max_output_tokens` 及其旧别名和采样字段；SIWC 不提供这些参数对应的控制。
- 按[官方公开的 Responses 端点范围](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference)和 ranxi 的端点策略，本项目将 SIWC 独立 `/responses/compact` 判为不支持。选号时不能被历史探测值或 `force_on` 放开；直接转发也在出站前返回本地 `unsupported_endpoint`。Messages 经 `/responses` 生成文本摘要的 fallback 保留，它不调用独立 compact 端点。
- 看图保留 `input_image`、`input_file` 和图片选项，跳过自动添加的 `image_generation`。Responses 的工具声明按 SIWC 契约处理，独立 Images API 仍走上文所述的标准路径。
- 顶层工具、历史 `additional_tools` 和本轮客户端搜索结果按同一规则比较。函数的 `inputSchema`、`input_schema` 统一为 `parameters`。同名工具仅说明、延迟加载标记或命名空间成员顺序不同，就保留一份，优先使用当前声明。工具类型、参数结构、`strict` 或自定义格式冲突时，网关在转发前返回 `invalid_tools`。原始搜索回执保持不变。
- SIWC 在模型映射和严格校验后处理推理档位，WS 续接沿用已解析的会话模型。最后一次有效的 `configuration_update` 覆盖 `reasoning.effort`，再以 `reasoning_effort` 作为缺省值。用量记录取实际出站档位。
- 请求 `none` 或 `minimal` 时，按上游模型 ID 依次查账号覆盖、已同步的 `supported_reasoning_levels`、内置 API 目录，缺失时沿用已知模型规则。支持原值就保留，否则依次尝试目录声明的 `none`、`minimal`、`low`。未声明可用低档、明确禁用推理或未知模型缺少能力信息时保留原值，上游仍可能拒绝。请求过程中不发探测或重试。
- 账号目录明确支持 `max` 时保留原值。声明了 `xhigh` 且未列出 `max` 时使用 `xhigh`。没有档位声明时沿用协议的旧模型兼容规则。分组配置为超限拒绝时优先拒绝。有效档位到达分组上限时，按最终模型声明的已知档位选取不超过上限的最高档。比如模型只支持 `low/high`，上限为 `medium` 时选 `low`。上限低于全部已知档位时返回错误。缺少可识别的档位时保留分组策略结果。
- 后台同步对普通 OAuth 账号仍更新支持模型 ID。OpenAI 显式映射或透传账号只刷新 `upstream_model_metadata`，保留管理员映射、支持模型 ID 和原 ID 同步时间。仅返回 ID 的上游目录没有提供推理档位。
- 输入按原始 `call_id` 核对调用与回执，允许并行调用乱序返回。等价回放按上文规则合并，内容冲突、工具族不匹配或无从解析的引用在出站前报错。`agent_message` 的纯文本片段转为普通 user 消息，合法 `input_image`/`input_file` 按原顺序保留；`encrypted_content` 始终按原生 Codex opaque payload 处理，不解密、不猜测、不透传。存在可见文本或媒体时，在原位置替换为固定说明 marker；只有 opaque 内容的 agent 消息返回 `opaque_history`，避免静默丢失或把密文误当正文。
- 账号 Extra 的 `openai_siwc_agent_plaintext_compat` 默认关闭。仅当上游明确约定 `agent_message.encrypted_content` 实际是明文时才开启；开启后只改写 `agent_message` 的 nested/top-level 字符串字段为 `input_text`，不影响普通 `message`、`reasoning` 或 `compaction` 的原生 opaque 字段。
- 普通 HTTP 请求携带完整所需历史，未解析的 `previous_response_id` 返回明确错误，避免删除锚点后丢失上下文。WS→HTTP bridge 先合并本地完整历史，再按独立请求复核；原生 WS 的显式续接 ID 必须等于当前客户端连接成功交付的上一响应 ID，再由原有物理连接租约处理上游续接。仅格式正确的外部 ID 不构成证明。续接身份只校验终态协议对象，长正文或内容块较多不应使已成功交付的 ID 失效；帧大小仍受原有传输配置约束。
- Codex prewarm continuation 的账号开关和全局 force 不作用于 SIWC，包括 HTTP 转上游 WS 与本地 429 调度豁免；SIWC 仍保留自己的 HTTP、原生 WS 和额度边界。
- 账号的 HTTP → WS 模式默认关闭，`first_turn` 仅处理合格流式首轮，`full_session` 支持多轮、工具和非流式请求，客户端仍收到 SSE 或 JSON。HTTP 入站缺少明确会话时，用模型、工具、起始指令和首问计算摘要，结合可选的 `prompt_cache_key` 区分对话。相同账号、调用方 Key 和请求在关闭、首轮、全会话及临时回退时使用相同的出站会话 UUID。选择候选连接后仍须独立校验历史。
- HTTP 和 WS 发送完整历史时，网关先按原下标校验，再把新生成的静态工具组放在开头连续的 system/developer 指令之后、对话历史之前。提升到顶层的 `configuration_update` 不打断指令。客户端显式工具组保留原位置。仅声明 `tool_search` 或搜到已声明的工具时，生成的工具组仍放在静态前缀中。包含新发现工具的声明组和增量续接中的声明留在当轮。
- 只有上一轮的真实输出和全部历史严格匹配才自动裁剪。客户端搜索结果须提供配对历史。显式 `previous_response_id` 仅在原 Key、账号和同一认证连接的最新交付点有效；断线后须重发完整历史。允许 HTTP 回退且请求完整时，握手失败可用同一缓存身份回到 HTTP；业务拒绝或已产生用量的失败不按握手故障重放。
- 客户端 `tool_search` 在请求阶段转换为普通函数，校验搜索调用与结果、发现工具的当前轮次及声明冲突；回程恢复客户端搜索事件。`custom` 与 namespace 工具保持原生语义。连接内搜索续接只接受同一已鉴权连接中成功写给客户端的完整成功终态所证明的调用；失败终态、写出失败或无法确认的旧发现不提供该证明。服务端搜索不直接伪装成客户端搜索。
- 工具结果中的结构化 `input_image`/`input_file` 数组会保留为工具结果后的用户媒体消息；对象型结果、参数和 schema 仍按 opaque 数据处理。Anthropic `tool_result` 中直接的 image/document 块同样随 Responses 转换保留。能力路由只记录最终出站实际包含的多模态能力，不把参数或工具结果内部的任意 `type` 当成能力。
- 默认发送完整工具输出。请求头 `X-Sub2API-Tool-History: dedup` 显式启用精确去重，此头只供网关使用。请求至少 8 MiB、输入至多 16,384 项、单份输出至少 64 KiB 时才检查。仅替换已明确结束的旧轮次中完全相同的纯文本，第一份保留全文，后续标记指向它在出站 `input` 中的位置。当前轮、压缩边界之前的历史、带引用或附加字段的输出保留。compact、Lite、带续接 ID 或网关已补齐的 HTTP 工具历史跳过该处理。
- 请求形状诊断统计输入、工具、附件及密文字节分布，仅输出已知类型和计数，不输出正文、URL、工具参数或凭据。统计预算耗尽时标记不完整，不把诊断预算当作请求或 token 上限。
- 结构化资格拒绝映射为 403，SIWC 专用能力拒绝保留 400 分类。流已开始时使用对应协议的错误格式，消息采用固定文本。HTTP → WS 自动增量仍有完整历史，未执行时可按原策略换号；客户端显式指定的父响应不能换号。WS 失败沿用逐帧计量，错误中的 `data` 回显不覆盖有效用量。已产生语义输出、工具执行或用量时停止重放，不写能力负缓存。原生 WS 续接不增加跨账号重放。
- 实际发送图片或文件的 SIWC 请求可识别 HTTP 400/422 和 SSE、WS 的 `error`、`response.failed` 中明确的多模态输入拒绝。普通增量帧不参与判断，显式 429 等其他状态不触发媒体能力分流。图片损坏、大小或 detail 限制、格式错误、下载失败、内容审核、上下文超限及生图工具错误不作为媒体能力依据。图片与文件分别记录。`image_input_not_supported` 只影响图片，`file_input_not_supported` 只影响文件。泛化的多模态拒绝仅在请求只含一种媒体时归因，明确声明仅支持文本才同时记录两类。纯文本和工具能力独立。长历史按协议字段扫描到末尾或收齐对应能力，工具声明仍单独限制数量和嵌套深度。
- 候选账号命中能力负缓存后，HTTP Responses 选号按候选分组、映射模型和当前降级状态判断该用 HTTP 还是 WS 记录。同一请求按传输方式和转换选项复用规范化扫描结果。能力缓存按账号、实际出站模型、传输、凭据与出口摘要隔离，最多 4096 项、有效期 1 小时。缓存键仍保留 compact 类别隔离，不能绕过独立端点限制。完整成功且回程处理成功后才清除本次能力，旧请求成功不会覆盖较新的失败记录。所有候选被缓存挡住时只绕过能力缓存重选，原有分组、额度和排除规则仍生效。缓存仅在当前进程有效，不共享到其他副本。跨副本共享需要新增带凭据代际和版本合并的独立缓存协议，不能直接复用按账号分组的旧 Redis 键。

## 源码对应

本次对照了 [kiss-kedaya 的媒体识别](https://github.com/kiss-kedaya/sub2api/blob/24b0972bf3ac2a67cd88159dd77b2d485a93c73e/backend/internal/service/openai_siwc_capability.go#L462-L553)和[流式失败处理](https://github.com/kiss-kedaya/sub2api/blob/24b0972bf3ac2a67cd88159dd77b2d485a93c73e/backend/internal/service/openai_gateway_passthrough.go#L2487-L2505)。[ranxi2001 的音视频路由](https://github.com/ranxi2001/sub2api/blob/61adbb70fdfae223c6b2ac1a3f1929131e90ab7e/backend/internal/service/openai_media_routing.go#L246-L261)提供了部分输出和用量的重放边界参考。[Wei-Shaw 仓库的 PR #9098](https://github.com/Wei-Shaw/sub2api/blob/cd1ddae2088de65520a07da53c6b73c72115cc44/backend/internal/service/openai_reasoning_effort_stepdown.go#L105-L127)提供了从支持列表向下选择的算法参考，本项目仅对已有分组上限执行这项校正。

固定审阅版本与核查到的远程 HEAD 分别记录在[参考提交清单](reviews/siwc-compat-20261225/sources.json)。完整模块对应、改造边界和来源许可记录见[本轮传输重构](reviews/siwc-compat-20261225/transport-refactor.md)。以下路径均位于 `backend/internal/application/gateway/`。

- [DeanZFC 历史处理](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_history_reduction.go#L94-L203)的 `siwcHistoricalOutputs`、`siwcHistoryFinalReply`、`siwcHistoryPlainOutput` 原样移至 `openai_siwc_history.go`。本项目显式开启去重，只替换目标字段，未移植摘录功能。
- [DeanZFC 请求编排](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_transport.go)、输入、纯文本 agent 和工具声明处理适配到 `openai_siwc_contract.go`、`openai_siwc_input.go`、`openai_siwc_agent.go` 与 `openai_siwc_tools.go`，复用本仓 Chat 别名、工具族和长 ID 处理。
- [DeanZFC 客户端搜索](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_search.go)及搜索续接处理对应 `openai_siwc_search*.go`。回程复用本仓 `shared/apicompat` 的搜索恢复器，HTTP 响应适配在 `openai_siwc_response.go`，原有 WS 连接池继续持有物理连接租约。
- [DeanZFC 请求诊断](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_diagnostics.go)除包名外原样移至 `openai_siwc_diagnostics.go`。本轮没有移植其全局 socket registry、纯文本历史 digest 自动续接锚点或默认有损摘录。
- [ranxi2001 会话头校验](https://github.com/ranxi2001/sub2api/blob/63fc70155a52fb19174fde4d874a587946d33c9c/backend/internal/service/openai_siwc_headers.go#L36-L46)的 `validSIWCSessionHeader` 移至 `openai_siwc_gateway.go`。出站会话 ID 会按账号作用域稳定生成 UUID，请求 ID 仍单独随机生成；缺少上游账号头时由网关内部账号作用域补齐隔离。
- `openai_siwc_rejection.go` 采用 [ranxi2001 资格错误字段](https://github.com/ranxi2001/sub2api/blob/63fc70155a52fb19174fde4d874a587946d33c9c/backend/internal/service/openai_siwc_errors.go#L17-L60)和 [kiss-kedaya 能力错误码](https://github.com/kiss-kedaya/sub2api/blob/d94094832a57127f226dc760231f2c6b35386fdf/backend/internal/service/openai_gateway_upstream_errors.go#L706-L743)。资格状态沿用 [DeanZFC 的 403](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_transport.go#L297-L309)。`openai_siwc_capability.go` 取 kiss 的能力分类、有界缓存、选号过滤和耗尽兜底结构，按本仓增加模型/传输/凭据/出口隔离、单项归因及并发版本保护。

## 验证边界

相邻 SIWC 测试使用本地 token/JWKS fixture，覆盖授权参数、完整回调、state/nonce、scope、
客户端 ID、RS256/OIDC 校验、并发原子消费、持久刷新/恢复、旧 OAuth 隔离及 HTTP/WS
请求契约。本轮使用本地 fixture，未执行真实账号登录、刷新或模型调用。

本轮传输重构的命令、结果与限制见[验收记录](reviews/siwc-compat-20261225/transport-refactor.md#验证记录)。尚无生产 A/B 或成功率、延迟改善数据；下列历史结果不作为本轮验证结果。

2026-11-06 的本地验证结果：

- Docker / Go 1.26.10：以 `-tags=unit -p 1` 运行 SIWC、OpenAI OAuth/token、Codex models、OpenAI WS、Excel/BPS 与 shadow 相关回归，shared/openai、application/service、repository 和 admin handler 四个包通过，routes 包编译通过。SIWC 转发专项分别验证普通/透传、流式/非流式及 input/output 用量；额度专项 mock WHAM 验证 5 小时/7 天窗口、reset credit 详情和 consume 重置请求。
- Docker / Node 24、pnpm 11.17.0：完整 lint、typecheck 通过；账号管理、OAuth composable、路由词表和动态翻译门禁共 62 个文件、519 个用例通过。
- 仓库根 Dockerfile 构建 Linux ARM64 完整镜像 `sub2api:siwc-20261106` 成功；独立 PostgreSQL 18 / Redis 8 实例中健康与就绪检查通过，匿名管理端访问和原有凭据/token 版本门禁继续生效。
- 浏览器验证隔离实例登录成功后遇到原有合规承诺确认，未替用户确认；SIWC 组件另在独立模拟授权预览中检查桌面和 390px 移动布局，无横向溢出。
- `git diff --check` 通过。仓库原有门禁仍失败：`make check-docs` 的 `PR169_MEDIA_STUDIO_REVIEW.md` 链接目标缺失；`make -C backend check-layout` 的 `payment_fulfillment_test.go`（1201 行）与 `pricing_service.go`（1218 行）超限。这些问题在本次修改前已存在。

多实例部署应先完成全部节点升级，再添加 SIWC 账号。旧节点没有 SIWC 的刷新与模型选路能力。
