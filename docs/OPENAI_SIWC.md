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
| 请求适配 | HTTP/SSE、非流式收集、compact 和 WS 使用对应协议字段；不压缩 SIWC 请求，不发送 ChatGPT workspace、Codex 模拟与桌面证明头 |
| 用量与重置 | 管理端 OpenAI 额度卡对 SIWC 账号查询 WHAM 5 小时/7 天等官方窗口、reset credit 数量/过期时间，并调用 reset-credit consume；请求使用 SIWC agent UA、Bearer token 和账号 principal |

`POST /api/v1/admin/openai/generate-auth-url` 新增可选字段 `flow=siwc`，省略时沿用 Codex OAuth。`exchange-code` 和 `create-from-oauth` 支持完整回调 URL 作为 `code`，或显式的 `code`、`state`、`client_id` 字段。接口继续经过管理端鉴权与权限校验。

服务端会话持有 flow、回调地址、nonce、设备与 PKCE；回调不能更换 token 端点或 redirect URI。兑换时校验 state、回调地址和重复参数，并检查 ID token 的 nonce、token 完整性与 direct scope。凭据刷新沿用现有账号出口、锁和持久化流程。SIWC token 不用于 ChatGPT 后台账号信息和训练隐私设置请求。

SIWC 账号用于直接模型请求。图片生成/编辑使用标准 `/v1/images/generations`、`/v1/images/edits`，
与 API Key 账号共用原生参数与响应路径；账号画图测试遵循同一规则。SIWC 不使用普通 OAuth 的
ChatGPT App conversation、Sentinel 或全局 Codex 中转覆盖。Live、Excel/BPS 与 Spark 影子账号功能不适用于此认证模式；额度查询和 reset credit 是独立的 WHAM 管理路径，不依赖这些功能。

主要源码：

- 协议与 token 校验：`backend/internal/shared/openai/oauth.go`、`siwc.go`。
- 认证编排与刷新见 `backend/internal/application/upstream/openai/openai_oauth_service.go` 和同目录的 `openai_siwc.go`。
- 上游 HTTP 客户端：`backend/internal/infrastructure/repository/openai_siwc.go`。
- 模型请求适配见 [网关实现索引](../backend/internal/application/gateway/README.md)。
- 管理端入口：`frontend/src/features/admin-accounts/presentation/widgets/OAuthAuthorizationFlow.vue`、同域 OAuth composable 和 datasource。

## 请求适配

- 看图保留 `input_image` 和图片选项。SIWC 跳过自动添加的 `image_generation`，显式画图工具仍受现有策略控制。
- Responses、compact、Chat 转 Responses 和 WS 都按原始 `call_id` 核对调用与回执。允许并行调用乱序返回。重复回执、工具族冲突、无从解析的本地引用在发往上游前报错。独立请求要带原调用，WS 增量请求可沿用续接上下文。网关不伪造工具结果。
- 默认发送完整工具输出。请求头 `X-Sub2API-Tool-History: dedup` 显式启用精确去重，此头只供网关使用。请求至少 8 MiB、输入至多 16,384 项、单份输出至少 64 KiB 时才检查。仅替换已明确结束的旧轮次中完全相同的纯文本，第一份保留全文，后续标记指向它在出站 `input` 中的位置。当前轮、压缩边界之前的历史、带引用或附加字段的输出保留。compact、Lite、带续接 ID 或网关已补齐的 HTTP 工具历史跳过该处理。
- 结构化资格拒绝映射为 403，明确的能力拒绝映射为 400。流已开始时使用对应协议的错误事件。错误消息采用固定文本，保留错误码。普通消息中的同名文本和 HTTP 424 不触发该映射。

## 源码对应

版本和取舍记录在[参考提交清单](reviews/siwc-compat-20261225/sources.json)。以下路径均位于 `backend/internal/application/gateway/`。

- [DeanZFC 历史处理](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_history_reduction.go#L94-L203)的 `siwcHistoricalOutputs`、`siwcHistoryFinalReply`、`siwcHistoryPlainOutput` 原样移至 `openai_siwc_history.go`。本项目显式开启去重，只替换目标字段，未移植摘录功能。
- [DeanZFC 输入检查](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_input.go#L25-L130)和[图片桥接条件](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_gateway_forward.go#L473)分别适配到 `openai_siwc_input.go` 和 `openai_gateway_service.go`。复用本仓 Chat 别名、工具族与长 ID 冲突处理。保留原生 `tool_search`，未引入需要连接级回程映射的函数转换。
- [ranxi2001 会话头校验](https://github.com/ranxi2001/sub2api/blob/63fc70155a52fb19174fde4d874a587946d33c9c/backend/internal/service/openai_siwc_headers.go#L36-L46)的 `validSIWCSessionHeader` 原样移至 `openai_siwc_gateway.go`。保留本项目已有会话隔离。
- `openai_siwc_rejection.go` 采用 [ranxi2001 资格错误字段](https://github.com/ranxi2001/sub2api/blob/63fc70155a52fb19174fde4d874a587946d33c9c/backend/internal/service/openai_siwc_errors.go#L17-L60)和 [kiss-kedaya 能力错误码](https://github.com/kiss-kedaya/sub2api/blob/d94094832a57127f226dc760231f2c6b35386fdf/backend/internal/service/openai_gateway_upstream_errors.go#L706-L743)。资格状态沿用 [DeanZFC 的 403](https://github.com/DeanZFC/sub2api-custom/blob/9db5762d198fc08956948568743850b7d0dbd939/backend/internal/service/openai_siwc_transport.go#L297-L309)。未引入消息文本匹配、账号能力缓存或自动换号重放。

## 验证边界

相邻 SIWC 测试使用本地 mock token 服务，覆盖授权参数、完整回调、state/nonce、scope、客户端 ID、刷新轮换、旧 OAuth 隔离及 HTTP/WS 请求契约。实际 OpenAI 登录和真实模型调用需要管理员使用自己的账号完成授权后验收；mock 测试不能证明上游账号资格、额度或未来协议兼容性。

2026-11-06 的本地验证结果：

- Docker / Go 1.26.10：以 `-tags=unit -p 1` 运行 SIWC、OpenAI OAuth/token、Codex models、OpenAI WS、Excel/BPS 与 shadow 相关回归，shared/openai、application/service、repository 和 admin handler 四个包通过，routes 包编译通过。SIWC 转发专项分别验证普通/透传、流式/非流式及 input/output 用量；额度专项 mock WHAM 验证 5 小时/7 天窗口、reset credit 详情和 consume 重置请求。
- Docker / Node 24、pnpm 11.17.0：完整 lint、typecheck 通过；账号管理、OAuth composable、路由词表和动态翻译门禁共 62 个文件、519 个用例通过。
- 仓库根 Dockerfile 构建 Linux ARM64 完整镜像 `sub2api:siwc-20261106` 成功；独立 PostgreSQL 18 / Redis 8 实例中健康与就绪检查通过，匿名管理端访问和原有凭据/token 版本门禁继续生效。
- 浏览器验证隔离实例登录成功后遇到原有合规承诺确认，未替用户确认；SIWC 组件另在独立模拟授权预览中检查桌面和 390px 移动布局，无横向溢出。
- `git diff --check` 通过。仓库原有门禁仍失败：`make check-docs` 的 `PR169_MEDIA_STUDIO_REVIEW.md` 链接目标缺失；`make -C backend check-layout` 的 `payment_fulfillment_test.go`（1201 行）与 `pricing_service.go`（1218 行）超限。这些问题在本次修改前已存在。

多实例部署应先完成全部节点升级，再添加 SIWC 账号。旧节点没有 SIWC 的刷新与模型选路能力。
