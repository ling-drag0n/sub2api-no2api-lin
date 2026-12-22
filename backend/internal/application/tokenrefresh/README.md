# Background credential refresh

持有后台 OAuth 候选分页、按提供者节流/并发门、重试与失败统计，以及 Grok 凭据修复的预览和执行流程。共享 OAuthRefreshAPI 属于 upstream/refresh，网络 token 刷新由各提供者适配器实现。

根装配提供 TokenRefreshRegistrations 工厂。本包先建立原上下文和状态，再按原顺序创建五个适配器，最后配置依赖并启动 worker。可选设置、锁预算和运行时隔离通过消费方接口协作；服务状态与重试预算保持私有。

`token_refresh_conditional_failure.go` 只扩展 OpenAI OAuth 刷新失败的交接和条件写入，不重排原有 Grok 分支：`until` 为零时认领永久错误，非零时认领重试耗尽后的临时冷却。匹配本次实际使用的完整凭据、代理及 active 状态，仓储确认写入后才发布停调；永久错误再由调用方失效 Token 缓存，临时冷却不清缓存且保持 active。条件写未命中时返回 `ErrRefreshSkipped`，不发布本次停调、不清缓存。缺少条件写能力或数据库写入失败时返回提供者配置/轮次隔离错误，不回退到无条件置错或冷却。共享契约位于 `internal/ports/token_refresh_service.go`，OpenAI 额度查询复用永久错误契约。

重试耗尽时，若应用层已读到全局临时停调关闭，则直接返回最后一次刷新错误，不发起冷却写入。OpenAI 还在仓储复核凭据 owner 和全局策略，仅延长冷却，不缩短已有截止时间。`prepareRefreshBlock` 在数据库写入前取得本机运行态发布闭包，成功提交后再按原代次发布；临时截止已过期或期间运行态已更新时不发布，不重新计算一段更长冷却。此处不新增后台巡检，也不替代共享刷新锁或跨节点调度快照。

ProviderSet 导出 worker 的完整装配；service/tokenrefresh_alias.go 仅保留原构造 API 的转发和提供者组合。独立测试可使用相同适配器的构造脚手架，不复制刷新算法。

验证：在 backend 执行 `go test -race -tags=unit ./internal/application/tokenrefresh/...`。
