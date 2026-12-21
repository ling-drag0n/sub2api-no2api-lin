# Accounts

拥有账号生命周期、凭据持久化、手动测试、用量与额度查询、质量巡检、定时测试和上游计费探测。`account_test*`、`account_usage*`、`account_quality*`、`scheduled_test*` 和 `upstream_*` 按各自运行状态维护实现。

`account_proxy_intent.go` 让账号编辑、状态变更和 CRS 同步区分「未编辑代理」和「主动更换或清除代理」。部分更新交由仓储按锁定行合并，避免用旧账号对象撤销并发均分。

质量巡检由 `account_quality_monitoring.go` 编排；`account_quality_capability.go` 筛选可答题的通道，`account_quality_probe.go` 管理预置题、独立判题和自动停调/恢复。`account_quality_monitor.go` 保留综合判定与分组切换；账号列表只用答题结果判色。详见[质量巡检链路](../../../../docs/REQUEST_LIFECYCLES.md#账号级质量监控与降智分组切换)。

跨域仓储契约在 `internal/ports`，共享账号模型和巡检结果在 `internal/domain`。质量巡检只依赖 `account_quality_probe.go` 的 `AccountQualityProbeRepository`，通过 Wire 显式注入查询、条件保存和切组能力，不在运行时断言通用仓储。上游令牌、额度、TLS、设置、恢复状态和网关图片测试通过消费方接口接入；`ConfigureGatewayRuntime` 保留原启动配置顺序，不复制网关的连接、缓存或锁。

`account_quality_capability.go` 从路由模型目录生成 `probe_platforms`，并在排队和发送前校验实际账号及模型。`account_test_reasoning.go` 使用 `context.Context` 区分质量探针和普通测试，强度在模型映射后适配。`default` 只省略强度参数，不关闭流完整性检查和用量采集。

Ollama Cloud 的手动测试与质量巡检共用默认模型选择。映射后的 Clef 和 Clef-2（含标签）只支持 System One 结构化判断，手动测试走原生接口，不进入文本质量巡检。

`wire.go` 提供本域 ProviderSet。跨域启动装配保留在 `application/service/wire.go`；外部旧调用通过该包的别名继续兼容。独立回归在 `backend/` 执行 `go test -race -tags=unit ./internal/application/accounts/...`。
