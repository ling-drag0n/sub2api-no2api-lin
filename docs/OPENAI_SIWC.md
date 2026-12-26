# 管理端 OpenAI SIWC 授权

管理员在“账号管理 → 创建账号 → OpenAI → OAuth”的授权步骤中选择 **Sign in with ChatGPT（SIWC）**，生成链接后在浏览器登录并授权。浏览器跳转到 `http://127.0.0.1:1455/auth/callback` 后，把地址栏的**完整回调地址**粘贴回管理端，再点击“完成授权”。即使该本地页面无法打开，也可以复制地址栏；不需要在部署服务器上开放 1455 端口。

完整回调包含 `code`、`state` 和已签发的 `client_id`。只粘贴授权码会缺少 SIWC 动态客户端信息，服务端会拒绝兑换。重新授权 SIWC 账号会继续使用相同认证协议。

## 协议与实现位置

本实现参考 [CLIProxyAPI v8.0.57](https://github.com/router-for-me/CLIProxyAPI/tree/c2f402b) 的 `internal/auth/codex/siwc_auth.go`，保留本项目账号、代理和刷新架构。该参考版本的 HEAD 是 `c2f402b`；上游协议变化时应重新核对源码。

| 环节 | SIWC 行为 |
| --- | --- |
| 授权 URL | `https://auth.openai.com/api/accounts/authorize`，使用 `dynamic_agent_client`、Sub2API 标识、设备 UUID、state、nonce、PKCE S256 |
| 请求 scope | `openid profile email offline_access resource.invoke chatgpt.tokens.use.direct` |
| token 兑换与刷新 | `https://auth.openai.com/api/accounts/oauth/token`，发送已签发 `client_id` 和 `resource=https://api.openai.com/v1` |
| 账号凭据 | 继续保存为 OpenAI OAuth 账号，`credentials.auth_mode=siwc`，保留 `client_id`、scope、设备 UUID、access token、refresh token 与过期时间 |
| 模型请求 | 默认通过 `https://api.openai.com/v1/responses`；WebSocket 使用相同源的 `wss` 地址；账号自定义上游继续使用已有地址校验策略 |
| 请求适配 | HTTP/SSE、非流式收集和 WS 使用对应协议字段；独立 compact 端点不对 SIWC 开放；不压缩请求，不发送 ChatGPT workspace、Codex 模拟与桌面证明头 |
| 用量与重置 | 管理端 OpenAI 额度卡对 SIWC 账号查询 WHAM 5 小时/7 天等官方窗口、reset credit 数量/过期时间，并调用 reset-credit consume；请求使用 SIWC agent UA、Bearer token 和账号 principal |

`POST /api/v1/admin/openai/generate-auth-url` 新增可选字段 `flow=siwc`，省略时沿用 Codex OAuth。`exchange-code` 和 `create-from-oauth` 支持完整回调 URL 作为 `code`，或显式的 `code`、`state`、`client_id` 字段。接口继续经过管理端鉴权与权限校验。

服务端会话持有 flow、回调地址、nonce、设备与 PKCE；回调不能更换 token 端点或 redirect URI。兑换时校验 state、回调地址和重复参数，并检查 ID token 的 nonce、token 完整性与 direct scope。凭据刷新沿用现有账号出口、锁和持久化流程。SIWC token 不用于 ChatGPT 后台账号信息和训练隐私设置请求。

SIWC 账号用于直接模型请求。现有图片生成/编辑代码会转发到标准 `/v1/images/generations`、`/v1/images/edits`，
但官方 SIWC 文档仅列出 Responses 端点，本轮没有验证独立 Images API 的授权支持或真实成功率；该转发路径的存在不代表官方支持。SIWC 不使用普通 OAuth 的
ChatGPT App conversation、Sentinel 或全局 Codex 中转覆盖。Live、Excel/BPS 与 Spark 影子账号功能不适用于此认证模式；额度查询和 reset credit 是独立的 WHAM 管理路径，不依赖这些功能。

主要源码：

- 协议与 token 校验：`backend/internal/shared/openai/oauth.go`、`siwc.go`。
- 认证编排与刷新见 `backend/internal/application/upstream/openai/openai_oauth_service.go` 和同目录的 `openai_siwc.go`。
- 上游 HTTP 客户端：`backend/internal/infrastructure/repository/openai_siwc.go`。
- 模型请求适配见 [网关实现索引](../backend/internal/application/gateway/README.md)。
- 管理端入口：`frontend/src/features/admin-accounts/presentation/widgets/OAuthAuthorizationFlow.vue`、同域 OAuth composable 和 datasource。

## 请求适配

- Responses、Chat 转 Responses、Messages 转 Responses 和 WS 使用同一份 SIWC 请求计划，分别生成实际传输需要的 envelope。预处理保留客户端 `stream` 偏好，HTTP 上游仍使用 SSE，非流式结果由网关聚合。按[官方 preview 限制](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations)省略 `max_output_tokens` 及其旧别名和采样字段；SIWC 不提供这些参数对应的控制。
- 按[官方公开的 Responses 端点范围](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference)和 ranxi 的端点策略，本项目将 SIWC 独立 `/responses/compact` 判为不支持。选号时不能被历史探测值或 `force_on` 放开；直接转发也在出站前返回本地 `unsupported_endpoint`。Messages 经 `/responses` 生成文本摘要的 fallback 保留，它不调用独立 compact 端点。
- 看图保留 `input_image`、`input_file` 和图片选项，跳过自动添加的 `image_generation`。Responses 的工具声明按 SIWC 契约处理，独立 Images API 仍走上文所述的标准路径。
- 输入按原始 `call_id` 核对调用与回执，允许并行调用乱序返回。重复回执、工具族冲突、无从解析的引用在出站前报错。`agent_message` 提取可见的 `text`/`input_text`/`output_text` 片段转为普通文本消息，忽略 `encrypted_content`、媒体和额外代理元数据；完全没有可见文本时不猜测正文并明确拒绝。
- 普通 HTTP 请求携带完整所需历史，未解析的 `previous_response_id` 返回明确错误，避免删除锚点后丢失上下文。WS→HTTP bridge 先合并本地完整历史，再按独立请求复核；原生 WS 的显式续接 ID 必须等于当前客户端连接成功交付的上一响应 ID，再由原有物理连接租约处理上游续接。仅格式正确的外部 ID 不构成证明。续接身份只校验终态协议对象，长正文或内容块较多不应使已成功交付的 ID 失效；帧大小仍受原有传输配置约束。
- Codex prewarm continuation 的账号开关和全局 force 不作用于 SIWC，包括 HTTP 转上游 WS 与本地 429 调度豁免；SIWC 仍保留自己的 HTTP、原生 WS 和额度边界。
- 客户端 `tool_search` 在请求阶段转换为普通函数，校验搜索调用与结果、发现工具的当前轮次及声明冲突；回程恢复客户端搜索事件。`custom` 与 namespace 工具保持原生语义。连接内搜索续接只接受同一已鉴权连接中成功写给客户端的完整成功终态所证明的调用；失败终态、写出失败或无法确认的旧发现不提供该证明。服务端搜索不直接伪装成客户端搜索。
- 工具结果中的结构化 `input_image`/`input_file` 数组会保留为工具结果后的用户媒体消息；对象型结果、参数和 schema 仍按 opaque 数据处理。Anthropic `tool_result` 中直接的 image/document 块同样随 Responses 转换保留。能力路由只记录最终出站实际包含的多模态能力，不把参数或工具结果内部的任意 `type` 当成能力。
- 默认发送完整工具输出。请求头 `X-Sub2API-Tool-History: dedup` 显式启用精确去重，此头只供网关使用。请求至少 8 MiB、输入至多 16,384 项、单份输出至少 64 KiB 时才检查。仅替换已明确结束的旧轮次中完全相同的纯文本，第一份保留全文，后续标记指向它在出站 `input` 中的位置。当前轮、压缩边界之前的历史、带引用或附加字段的输出保留。compact、Lite、带续接 ID 或网关已补齐的 HTTP 工具历史跳过该处理。
- 请求形状诊断统计输入、工具、附件及密文字节分布，仅输出已知类型和计数，不输出正文、URL、工具参数或凭据。统计预算耗尽时标记不完整，不把诊断预算当作请求或 token 上限。
- 结构化资格拒绝映射为 403，明确的能力拒绝保留 400 分类。流已开始时使用对应协议错误事件，消息采用固定文本并保留错误码。仅在错误明确指向实际发送的单项能力时记录账号能力限制；后续选号避开已知不兼容账号，不重放本次被拒绝的请求。
- 能力缓存按账号、实际出站模型、传输、凭据与出口摘要隔离，最多 4096 项、有效期 1 小时。缓存键仍保留 compact 类别隔离，不能绕过独立端点限制。完整成功且回程处理成功后才清除本次能力，旧请求成功不会覆盖较新的失败记录。所有候选被缓存挡住时只绕过能力缓存重选，原有分组、额度和排除规则仍生效。缓存仅在当前进程有效，不共享到其他副本。跨副本共享需要新增带凭据代际和版本合并的独立缓存协议，不能直接复用按账号分组的旧 Redis 键。

## 源码对应

固定审阅版本与核查到的远程 HEAD 分别记录在[参考提交清单](reviews/siwc-compat-20261225/sources.json)。完整模块对应、改造边界和来源许可记录见[本轮传输重构](reviews/siwc-compat-20261225/transport-refactor.md)。以下路径均位于 `backend/internal/application/gateway/`。

- [DeanZFC 历史处理](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_history_reduction.go#L94-L203)的 `siwcHistoricalOutputs`、`siwcHistoryFinalReply`、`siwcHistoryPlainOutput` 原样移至 `openai_siwc_history.go`。本项目显式开启去重，只替换目标字段，未移植摘录功能。
- [DeanZFC 请求编排](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_transport.go)、输入、纯文本 agent 和工具声明处理适配到 `openai_siwc_contract.go`、`openai_siwc_input.go`、`openai_siwc_agent.go` 与 `openai_siwc_tools.go`，复用本仓 Chat 别名、工具族和长 ID 处理。
- [DeanZFC 客户端搜索](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_search.go)及搜索续接处理对应 `openai_siwc_search*.go`。回程复用本仓 `shared/apicompat` 的搜索恢复器，HTTP 响应适配在 `openai_siwc_response.go`，原有 WS 连接池继续持有物理连接租约。
- [DeanZFC 请求诊断](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_diagnostics.go)除包名外原样移至 `openai_siwc_diagnostics.go`。本轮没有移植其全局 socket registry、纯文本历史 digest 自动续接锚点或默认有损摘录。
- [ranxi2001 会话头校验](https://github.com/ranxi2001/sub2api/blob/63fc70155a52fb19174fde4d874a587946d33c9c/backend/internal/service/openai_siwc_headers.go#L36-L46)的 `validSIWCSessionHeader` 移至 `openai_siwc_gateway.go`。出站会话 ID 会按账号作用域稳定生成 UUID，请求 ID 仍单独随机生成；缺少上游账号头时由网关内部账号作用域补齐隔离。
- `openai_siwc_rejection.go` 采用 [ranxi2001 资格错误字段](https://github.com/ranxi2001/sub2api/blob/63fc70155a52fb19174fde4d874a587946d33c9c/backend/internal/service/openai_siwc_errors.go#L17-L60)和 [kiss-kedaya 能力错误码](https://github.com/kiss-kedaya/sub2api/blob/d94094832a57127f226dc760231f2c6b35386fdf/backend/internal/service/openai_gateway_upstream_errors.go#L706-L743)。资格状态沿用 [DeanZFC 的 403](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_transport.go#L297-L309)。`openai_siwc_capability.go` 取 kiss 的能力分类、有界缓存、选号过滤和耗尽兜底结构，按本仓增加模型/传输/凭据/出口隔离、单项归因及并发版本保护。

## 验证边界

相邻 SIWC 测试使用本地 mock token 服务，覆盖授权参数、完整回调、state/nonce、scope、客户端 ID、刷新轮换、旧 OAuth 隔离及 HTTP/WS 请求契约。实际 OpenAI 登录和真实模型调用需要管理员使用自己的账号完成授权后验收；mock 测试不能证明上游账号资格、额度或未来协议兼容性。

本轮传输重构的命令、结果与限制见[验收记录](reviews/siwc-compat-20261225/transport-refactor.md#验证记录)。尚无生产 A/B 或成功率、延迟改善数据；下列历史结果不作为本轮验证结果。

2026-11-06 的本地验证结果：

- Docker / Go 1.26.10：以 `-tags=unit -p 1` 运行 SIWC、OpenAI OAuth/token、Codex models、OpenAI WS、Excel/BPS 与 shadow 相关回归，shared/openai、application/service、repository 和 admin handler 四个包通过，routes 包编译通过。SIWC 转发专项分别验证普通/透传、流式/非流式及 input/output 用量；额度专项 mock WHAM 验证 5 小时/7 天窗口、reset credit 详情和 consume 重置请求。
- Docker / Node 24、pnpm 11.17.0：完整 lint、typecheck 通过；账号管理、OAuth composable、路由词表和动态翻译门禁共 62 个文件、519 个用例通过。
- 仓库根 Dockerfile 构建 Linux ARM64 完整镜像 `sub2api:siwc-20261106` 成功；独立 PostgreSQL 18 / Redis 8 实例中健康与就绪检查通过，匿名管理端访问和原有凭据/token 版本门禁继续生效。
- 浏览器验证隔离实例登录成功后遇到原有合规承诺确认，未替用户确认；SIWC 组件另在独立模拟授权预览中检查桌面和 390px 移动布局，无横向溢出。
- `git diff --check` 通过。仓库原有门禁仍失败：`make check-docs` 的 `PR169_MEDIA_STUDIO_REVIEW.md` 链接目标缺失；`make -C backend check-layout` 的 `payment_fulfillment_test.go`（1201 行）与 `pricing_service.go`（1218 行）超限。这些问题在本次修改前已存在。

多实例部署应先完成全部节点升级，再添加 SIWC 账号。旧节点没有 SIWC 的刷新与模型选路能力。
