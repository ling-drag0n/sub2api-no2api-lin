# Gateway

本包拥有 Anthropic 与 OpenAI 兼容入口的请求编排，包括 Responses、Chat、Messages、Images、Decisions、Live 和多模态转发。入口是 `gateway_service.go`、`openai_gateway_service.go`；装配与后台恢复启动在 `wire.go` 和 `wire_openai_gateway.go`。

| 职责 | 入口 |
| --- | --- |
| 消费方能力契约 | `dependencies.go` |
| 账号选择、失败排除和粘性会话 | `gateway_scheduling*.go`、`gateway_forward_sticky.go`、`openai_account_scheduler.go` |
| OpenAI 后台刷新失败运行态停调 | `openai_refresh_runtime_block.go` 在条件写库前读取单账号本机代次，确认写入后仅在代次未变、临时截止未过期时发布；临时冷却沿用真实截止，不重新延后 |
| 组合分组的模型目录 | `gateway_model_catalog.go` 按请求读取一次账号，区分缺省目录与显式空目录 |
| 组合账号归属与跨平台池 | `composite_model_ownership.go`、`composite_pool_accounts.go`、`composite_pool_channel.go` |
| 无可用账号诊断与恢复提示 | `gateway_model_availability.go`、`model_availability_diagnosis_cache.go`、`model_availability_recovery.go` |
| 转发阶段 | `openai_gateway_forward*.go`、`gateway_forward*.go` |
| HTTP → WS 模式 | `openai_http_ws_acceleration.go` 选择普通 OAuth 和 SIWC 的 `off/first_turn/full_session`；`openai_http_ws_session_plan.go` 判断逐轮增量，`_output.go` 收集完整输出。管理端创建、编辑和批编写入 `openai_http_ws_session_mode` |
| OpenAI Responses 自动透传 | `openai_gateway_passthrough.go` 持有请求编排；`openai_gateway_passthrough_request.go` 构建上游请求；`openai_gateway_passthrough_stream.go`、`_stream_support.go`、`_stream_errors.go` 分别处理流转发、事件状态与失败映射；`_nonstream.go`、`_errors.go`、`_headers.go` 处理聚合响应、错误响应和头部策略 |
| SIWC 直接授权 | `openai_siwc_contract.go` 编排请求，`openai_siwc_input.go`、`_agent.go` 与 `_tools.go` 处理输入和工具声明，`openai_siwc_search*.go` 与 `_response.go` 处理客户端搜索转换及回程，`_gateway.go`、`_history.go`、`_diagnostics.go` 和 `_rejection.go` 分别处理出站、可选去重、形状统计与明确拒绝。见 [SIWC 请求适配](../../../../docs/OPENAI_SIWC.md)及[重构记录](../../../../docs/reviews/siwc-compat-20261225/transport-refactor.md)。 |
| HTTP/SSE 单次尝试 | `openai_gateway_forward_http.go`、`openai_gateway_stream*.go` |
| 可选 HTTP 工具调用兼容 | `openai_http_tool_turn.go` 串联按 Key 选取的策略；`_input.go` 配对，`_wire.go` 复核出站，`_history.go` 和 `_sse.go` 仅在显式允许时留存一轮完整原件。默认关闭，见[请求生命周期](../../../../docs/REQUEST_LIFECYCLES.md)。 |
| Chat Completions 回程 | `openai_gateway_chat_completions.go` 处理流式事件，`openai_gateway_chat_completions_buffered.go` 聚合非流式 JSON，`openai_stream_rule.go` 按本次尝试的原始错误帧执行停调策略 |
| Grok 原生网页和 X 搜索、语音 | `openai_x_search.go`、`grok_voice.go` 负责上游请求、语音归属与计量 |
| WS 入口与逐轮编排 | `openai_ws_ingress_dial.go`、`openai_ws_forwarder_ingress*.go`、`openai_ws_forwarder_v2*.go`；`openai_ws_bridge_dispatch.go` 判断 API Key 桥接的未发送帧是否可移交重调度 |
| App / 原生 Images | `openai_images*.go` |
| OpenAI 推理能力 | `openai_reasoning_capability.go` 根据实际出站模型适配档位。`openai_codex_group_capabilities.go` 汇总分组内可用账号的推理档位和上下文窗口，保留来源清单的输入模态 |
| Seedance 视频任务、计价与归属 | `multimodal_media*.go`、`multimodal_seedance.go`、`multimodal_ark*.go`、`multimodal_video_token_billing.go`、`video_balance_hold*.go` |
| 方舟与第三方视频互转 | `multimodal_ark_native.go` 按客户端协议生成回执，`multimodal_media_native.go` 按任务原协议读取并交付成片。双向转换复用归属校验和结算，见[互转规则](../../../../docs/CUSTOM_MODELS_AND_MEDIA.md#方舟与第三方视频互转)。 |
| 渠道视频模型规则 | `video_model_rules.go` 按目标平台与客户端公开名读取规则，`multimodal_video_catalog.go` 汇总账号可接受的参考素材并批量解析工坊组合路由。详见[规则和备注](../../../../docs/CUSTOM_MODELS_AND_MEDIA.md#渠道视频模型规则)。 |
| 第三方视频供应商 | `multimodal_third_party_video.go` 处理任务请求和回执找回，`multimodal_video_proxy.go` 代理成片，`multimodal_video_catalog.go` 解析模型来源。计费复用 `video_balance_hold*.go`。 |
| Astra 请求、API Key 持续模式与推理上限 | `openai_gpt63_request.go`、`openai_gpt63_persistent.go`、`openai_reasoning_effort_policy.go` |
| OpenAI 响应档位与订阅计费 | `openai_service_tier_billing.go` |
| 计费交接 | `gateway_usage_billing.go`、`openai_gateway_usage.go` |
| 账号运行态删除 | `openai_account_runtime_block_fastpath.go` |

[openaiws](../openaiws/README.md) 管理连接池、租约和连接读写生命周期；网关拥有请求重放、身份、准入和逐轮结算。单次 SSE 提交状态、WS 会话状态和逐轮用量保持各自生命周期，状态字段不对其他应用包开放。

客户端 WS 首轮先选原生 WS 或显式 `http_bridge`。没有候选时按 Responses 能力补选 HTTP 账号，允许 `off`，不选 SIWC、Excel/BPS 或仅支持 Chat 的账号。原生 WS 握手冷却与 HTTP → WS 的退避分开；首轮连接池取连接成功或透传握手成功会清除该账号的入口冷却。强制桥接标记不传给下一个候选。

客户端 WS 自动模式下，首轮拨号遇到网络故障或 HTTP 502/503/504 时走故障调度，不先在同一账号改试 HTTP，也不写入 WS 握手冷却。404/405/426/501 等握手拒绝仍可按账号能力桥接。依赖原连接的续接不换号。

普通 OAuth 原生 WS 在物理连接首帧未启用内置搜索时，按现有历史预算保留完整输出。后续首次声明 `web_search`（含 Lite）时，用可完整还原的输入在同账号新连接发起请求。缺少父链或工具配对时不拼接。上游明确返回 `previous_response_not_found` 时，仅在允许恢复、历史完整、未下发内容且不含工具结果时重建一次。这里不使用 HTTP → WS 的 Full 检查点。

普通 OAuth 的顶层字符串在提取历史前转换为用户消息。重放用的推理项移除响应专用的非空 `content`，不改客户端收到的响应。原生 WS 收集器优先使用完整终态，稀疏终态保留已经完成的项；文本、拒答及工具参数片段只记录项目标识，不累积正文。若已交付的片段缺少对应完整项，或输入依赖服务端引用，原生 WS 仍可用原父 ID 正常续接，但不再删除父 ID 自动重放。无存储 HTTP 桥接只从实际交付的完整输出建立本地父链。

上下文池本身不将 HTTP 请求升级为 WS。普通 OAuth 的 `first_turn`（含旧 `openai_oauth_ws_sse_acceleration=true`）要求账号协议决策允许 WSv2，预热不能替代该许可。原生流式 POST `/responses` 可带工具声明和完整调用历史；显式续接、非流式、Compact、Messages 和自动透传保留原路径。Lite、store、background、conversation 不单独阻止首轮加速，仍按 OAuth 规则转换。编码后的首轮帧超过 `sse_acceleration_max_payload_bytes`（默认 15 MiB）时在业务写入前转 HTTP。握手 500 不回退，客户端取消不触发冷却；业务帧写入后不以断线为由重放。

`full_session` 和 SIWC 的显式 HTTP → WS 选择仍独立于客户端 WS 模式；SIWC 缺省为 `off`，其首轮加速不接管工具请求。所有加速模式都受全局 `enabled`、`oauth_enabled`、`responses_websockets_v2` 和 `force_http` 约束。Full、WS 桥接和出站投影共用 `openai_codex_session_headers.go` 的线程解析；缓存亲和信号不作为自动增量的会话归属。

`full_session` 让普通 OAuth 的每轮 Responses（包括工具和显式续接）使用现有 WSv2 relay，流式客户端仍收 SSE，非流式客户端仍收 JSON。借到独占 socket 后才读取该连接的 checkpoint；分组、API Key、账号、会话、窗口、请求字段及 input/output 历史摘要匹配时，只发送新增 input 和 `previous_response_id`，历史相等时发送 `input=[]`。不匹配的完整请求继续全量走 WS。function/custom、local shell、客户端 tool search 分别按真实结果类型配对，exec 进度通知保留完整输入。完整的 hosted tool 和加密压缩项可建立新基线，未知或不完整项只放弃增量优化。工具 ID 保留上游原值；reasoning 比较采用既有 OAuth 输入投影，推理密文不变。成功终态含完整输出时才发布下一 checkpoint，稀疏终态用 `output_item.done` 补齐，超限或不完整时只跳过增量优化。

普通 OAuth 自动增量只认客户端在改写前声明的线程或会话。线程优先于会话，独立的记忆任务分开处理。检查点随本机 socket 存活，历史摘要 10 分钟过期。连接关闭或写入新帧会使前一份检查点失效。多实例部署要复用同一条连接仍需会话亲和。

SIWC 共用同一套中继、计量和检查点，不预热。HTTP 桥接的连接按模式、出站会话 UUID 和本地对话隔离。全会话缺少显式线程时，首问摘要只定位候选连接；输入须严格追加到该连接上一次已交付的输入和实际输出之后，历史相等也不发空增量。显式 parent 还要求同 Key、同一物理连接和最新交付点，丢失时要求客户端重发完整历史。详见 [SIWC 请求适配](../../../../docs/OPENAI_SIWC.md#请求适配)。

普通 OAuth 有绑定的完整输入优先原连接。并发时只用同一会话握手兼容且未写过的备用连接，或在余量内独立建连；满池时只等原连接，受现有获取超时和队列上限约束。原连接已消失且没有空位时按池满处理，不淘汰无关会话。等待后重新校验检查点，兄弟分支仍可能需要完整历史。

普通 OAuth 的入站摘要由 `openai_gateway_scheduling.go` 生成，出站会话由 `openai_codex_session_headers.go` 统一推导。透传只将出站 ID 用作缺省状态索引。HTTP 和 WS 的 Codex 生图桥接都尊重 `tool_choice: "none"`，保留已有声明，跳过额外工具和提示。详见 [Responses 选号与缓存](../../../../docs/REQUEST_LIFECYCLES.md#responses-选号与缓存)。

原生 Responses HTTP 的 OAuth 转换仅在独立请求中去除已无损提升到 `instructions` 的前导纯文本 `system`；JSON object、带 ID 和混合图片的前缀沿用原处理。6.1 Sol 缺省指令为空，显式非空指令即使与通用模板相同也原样保留；6.2/6.3 继续保留可缓存的 developer 前缀。

客户端显式提供有效的 `previous_response_id` 时，调度前校验分组、用户、账号和上游身份。`null` 和空字符串不是续接锚点。普通 OAuth 允许同一用户在组内换 API Key，优先原连接，丢失后可在新连接原样提交该 ID，由上游决定是否接受。显式续接不参与自动历史拼接，下一轮完整输入重新建立基线。失效或归属未知时返回错误，不移除客户端锚点。账号粘性和归属摘要使用既有状态存储，Redis 不保存会话正文。

`full_session` 包含 Responses Lite，握手和帧按最终映射模型统一其标记。预热沿用全局或账号开关，对符合条件的非官方客户端在新连接上发送一次 `generate=false,input=[]`，只用预热 ID 连接首个业务帧。官方客户端、显式生成控制、续接及恢复不额外预热。旧账号的原生 WS 和缺省模式仍按原设置处理。

当 `text.format.type=json_object` 时，全会话和 Codex 续接都跳过空输入预热，直接发送业务帧，避免清空包含 JSON 指令的消息。网关不补写提示词，也不改动输出格式。`json_schema` 和保留输入的通用预热仍按原规则处理。

完成事件交付前先发布响应归属和连接定位；下一轮据此取得同一 socket 的独占 lease，再读取上一轮释放前提交的 checkpoint。普通 OAuth 默认路径在每次尝试时从原始元数据推导会话，正文轮次元数据优先，握手和帧共用处理结果。

开启 HTTP 桥接时，首轮和全会话都在预热前按当前握手限额核对实际帧大小；全会话先裁剪。预热帧和添加预热父 ID 后的业务帧分别复核。只有本地确定业务帧尚未发送且历史完整时，才因尺寸在当轮走 HTTP，保留健康连接且不触发会话冷却。写出后收到断线或关闭码不等于未发送。

反向的 WS → HTTP 桥接中，API Key 客户端的首帧空预热（`generate=false`、无引用）仅在本地应答，不生成上游归属、不计费；默认字段只补到同一连接的下一帧。桥接优先读 JSON 的 `type`，缺失时读 SSE 的 `event:`。OpenAI 未触发切号的普通裸错误等待成功或失败终态，流结束仍无终态时合成一条 `response.failed`。这不改变 HTTP → WS 的重试策略。

全会话遇到握手 401 先重读同一身份的轮换凭据，仍失败才刷新一次。明确的账号拒绝、模型拒绝和额度耗尽按各自错误处理。未知握手 403 允许完整请求按既有策略回退 HTTP，连续的边缘拦截只短暂影响相同出口上的新握手。426 和暂时性握手故障按会话降级，遵循上游 Retry-After 和现有重试预算，恢复后重新建连。

网关注入的锚点失效、失败终态确认缺少完整历史中已有的工具结果，或可重放的自动增量在收到任何事件前断线时，可用完整请求重新建立 WS。全会话首次正常关闭（1000）前若只收到 `codex.rate_limits`、`codex.response.metadata` 或零帧，仍需原请求与准备后的请求均可重放，才能在预算内同账号重建一次。显式锚点、托管工具和不明确的业务写入故障不自动重放。被明确拒绝的字段复用 HTTP 侧修正规则。

`canReplay` 同时检查上游执行进度、计量、下游交付和取消状态。上游生成正文或执行工具后，即使尚未写出非流式 JSON，也不重发。图片按实际完成数和上游报告数取较大值。读取事件或组装 JSON 失败时仍返回已计量的结果。转发循环取得结果即停止重试，沿原链路结算。全会话的断流终态和明确额度拒绝见[请求生命周期](../../../../docs/REQUEST_LIFECYCLES.md)，对应回归在 `openai_http_ws_session_*_test.go`。

调度快照、默认 OpenAI 选择器、并发和限流由 [scheduler](../scheduler/README.md) 管理。网关通过消费方接口使用相同的快照、缓存、设置和计费对象；可选接口在构造边界规范化 nil，保留原指针存在性判断。`gatewaySettings` 保留设置服务原有 nil receiver 默认值。

`PrepareOpenAIRefreshBlock` 不跨数据库操作持有运行态锁。管理员清错、删除账号或更新停调代次后，旧刷新失败的发布闭包不覆盖本机新状态；已过期的临时截止不再触发桥接冷却。永久错误仍沿用零截止的既有短时桥接。该保护只管理本机运行态，数据库的凭据快照条件写、全局临时停调开关和共享调度快照仍各自生效。

用量交给 [billing](../billing/README.md) 的可靠、幂等结算流程。错误信封、JSON、SSE 和 WS 协议保持原约定；不要在重构中改变重试预算、已输出后的换号边界或槽位释放顺序。

自动账号归属与跨平台池由 `gateway.composite_account_pools_enabled` 显式启用。routing 解析不可变池；每次尝试在独立 context 中固定平台，再执行渠道、配额与模型映射。显式组合路由优先。升级和启用顺序见[本次同步审查](../../../../docs/reviews/upstream-sync-20261207/README.md)。

`RunChatGPTAppImageTest` 接受明确依赖与事件回调，供账号测试复用同一 App 图片会话流程。跨域测试使用正式构造器；私有状态和连接行为测试留在所属包。

验证：在 `backend/` 执行 `go test -race -tags=unit ./internal/application/gateway/...`；涉及公共协议、计费或调度时同时运行对应 owner、transport 和 repository 测试。

通用调度由 `gateway_scheduling_load.go` 按组编排，`_sticky.go` 区分模型路由内和普通粘性选择，`_slots.go` 管理槽位与完整账号回填。候选筛选、窗口及 RPM、排序和失败诊断分别见 `_candidates.go`、`_limits.go`、`_order.go` 和 `_failure.go`。候选页和最终列表共用额度预取逻辑，各阶段仍独立检查额度。

组内普通负载选择的前两次尝试按优先级、可选重置窗口、负载、精确最后使用时间分层筛选。连续抢槽失败后，若未启用最早重置策略且剩余账号 ID 唯一，就对请求内的可用列表排序并打乱完全并列的账号。开启最早重置时，每轮重查窗口是否过期。兜底排队始终使用完整候选集，沿用原有的秒级并列和等待策略。

`openai_gateway_responses_chat_fallback.go` 在协议改写后调用 `apicompat.PrepareResponsesChatInput`。路由、Chat 请求构造和回程工具还原使用同一次工具解析。模型策略仍可在构造 Chat 请求前调整采样和推理参数。

`openai_ws_v2_passthrough_*.go` 把帧策略、逐轮元数据、生命周期、超时与错误映射分开。自动监测的目标调度在 `openai_codex_turn_state_probe.go`，进程级并发和 429 退避在 `openai_codex_probe_budget.go`。普通用户的转发不占用后台探测额度。

`codex_video_read_*.go` 负责直连 OAuth 服务端视频桥接、候选筛选和轮次响应。API Key 视频中继由 `codex_video_read_apikey_files.go` 管理上游文件生命周期，`codex_video_read_apikey_relay.go` 负责策略、单次推理和用量交接。`openai_turn_billing.go` 按轮次定价，仍只提交一次结算。原生客户端视频工具走标准 Responses API Key 路径。参见[视频理解](../../../../docs/VIDEO_UNDERSTANDING.md)。

`openai_pinned_models.go` 在显式分组配置下按序合并目录，`openai_claude_catalog.go` 在 Anthropic 及组合目录中按可路由模型交集声明图像能力。

`openai_terminal_client_error.go` 判断 HTTP 200 流中的确定性请求错误，并按响应提交状态处理。Gemini 图片模型走 `openai_images.go` 的 API Key 中继，调度时和转发前分别检查最终映射。

`openai_response_hints.go` 仅处理 Responses 协议允许清理的字段，同一请求的删除操作合并执行。`openai_responses_rejected_field_retry.go` 在 HTTP、Chat 与 Messages 转换路径共用响应判定及重试上限。空 SSE 心跳的有界前瞻位于 `openai_sse_json_documents.go`。

`openai_responses_empty_messages.go` 在 Responses 客户端下行移除已完整结束、仅含空白 `output_text` 的 assistant message，SSE 交付适配位于 `openai_responses_empty_messages_sse.go`。HTTP 原生与透传、非流式 JSON、WS 中继与 WS/HTTP 桥接共用该规则。候选消息按 64 KiB、256 个事件和每轮 1024 个跟踪项限制缓冲。首个非空白正文到达即释放原始前导空白，未完成、超限、重复字段或未知语义均保留。已交付的消息不再删除，正常段落、工具调用、reasoning 密文与原始用量保持完整。过滤后的事件序号和输出索引同步调整，计费使用原始事件；普通 OAuth 和非存储型 API Key 的 WS → HTTP 桥接用实际交付的输出续接，persistent 保留原始时钟和推理项。该过程不会清理客户端已经保存的历史消息。

没有候选消息且尚未发生索引重排时，常见的 SSE 事件直接沿用原始帧；`output_index` 或 `item_id` 仍用于保护已交付的输出项。

HTTP SSE 额外缓冲的单帧上限为配置的最大行长加 64 KiB。还没有删除项目时，超限帧原样透传并关闭本轮过滤。已有项目序号或索引改写后遇到超限帧时，返回下游写入错误，避免发出不一致的序号或索引。

`gateway_upstream_transport_error.go` 将 Anthropic/Bedrock 的无响应传输错误交给原 handler 换号，并复用共享的可达性/代理认证冷却。客户端取消保留原取消路径。流内额度耗尽、心跳和升级范围见[本次审查](../../../../docs/reviews/upstream-sync-20261223/README.md)。

`openai_encrypted_content_lineage.go` 按上游明确拒绝的条目记录摘要，在当前 API Key 和目标账号内恢复请求；进程内 TTL 与容量由 `openaiws/invalid_encrypted_lineage.go` 管理。`openai_codex_service_tiers.go` 复用 `modelcatalog` 的按 ID 交集。`openai_gateway_runtime_bindings.go` 保存启动期运行依赖绑定。协议、缓存、计费与滚动边界见[本轮复审](../../../../docs/reviews/upstream-sync-20261225/README.md)。
