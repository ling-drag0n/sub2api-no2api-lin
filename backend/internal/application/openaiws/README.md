# OpenAI WebSocket

持有上游 WebSocket 的连接池、租约、读写循环、握手兼容键、消息限额、响应关联和有界非流式聚合。`v2/` 是原 `service/openai_ws_v2` 的协议状态机与双向 relay。

连接池、连接和租约的可变字段保持私有。网关通过 `Acquire`、`Release`、`MarkBroken`、连接读写和快照方法协作；默认状态存储仍复用同一 GatewayCache，进程内回退与过期策略不变。`FinalResponse` 返回聚合器持有的原终态字节，不增加复制。

启用动态上限且账号并发为正时，默认池容量为 `min(128, ceil(并发 × 5))`，不改变请求并发限制。空闲清理及借出时复查 50 分钟连接年龄，不中断活跃轮次或强行回收固定连接。严格续接不改借其他连接。`openai_ws_replay_portability.go` 校验跨账号回放的输入和工具声明，不影响原连接正常转发。

`HTTPWSSessionCheckpoint` 只附着在本机 socket 上，网关持有独占租约时读取与提交。请求和历史摘要、待返回工具调用用于自动裁剪，10 分钟后过期。每次实际写入前和关闭连接时清除旧检查点。显式续接的归属摘要使用既有共享状态缓存的独立命名空间，过期时间沿用响应账号粘性。缓存不保留正文。裁剪、续接、回退由 `gateway/openai_http_ws_session_*.go` 负责。

`openai_ws_search_activation.go` 在物理连接首次成功写出 `response.create` 时记录是否已声明内置搜索，预热也计入。后续帧或租约不重置该标记。连接池不保存回放正文，原生 WS 的会话历史和换连接策略由 `gateway` 管理。

`OpenAIWSAcquireCompatibility` 将外部代理和 IPv6 出口的路由摘要计入握手兼容键。新请求切换代理、轮换代理凭据或恢复直连后，不再复用旧路由的空闲连接；已借出的连接仍按原租约结束。

`openai_ws_client.go` 对接 [RASP](../../platform/rasp/README.md) 的握手 URL、重定向和直连 IP 检查。升级后的消息保持原读写路径。

`v2/` 透传按轮保存非增量响应中的用量快照，优先读取 `response.usage`，缺失时读取顶层 `usage`。有效非零终态替换进度快照；缺失或全零时沿用同轮快照。裸 `error` 不单独触发一次业务完成回调。客户端正常断开后先排空上游；终态走原逐轮回调，未完成轮只取本轮进度或已生成的图片，无用量时只释放资源。连接累计用量不用于结算。

账号准入、身份投影、跨协议回退、逐轮重试和可靠计费属于网关请求编排。HTTP/WS 共享的无状态消息转换由相邻 `protocol/` 持有。这里不导入兼容门面或网关具体实现。连接池继续由网关按原时机惰性创建和关闭，不增加 Wire 单例或后台任务。

测试：在 backend 目录运行 `go test -race -tags=unit ./internal/application/openaiws/...`；真实网关的多轮、断流、重试与结算组合回归由网关测试覆盖。

`invalid_encrypted_lineage.go` 保存网关恢复使用的进程内拒绝摘要，按分组、API Key、目标账号与可选会话隔离，逐摘要过期并限制作用域和总量。它不保存正文、不解密，也不改变既有 WS 状态存储或 Redis key。是否记录、剥离与重试仍由 gateway 决定。
