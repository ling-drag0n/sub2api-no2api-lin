# Accounts

`account_list_performance.go` 按需读取账号列表的本机与 Redis 用量快照。`account_performance_monitor.go` 独立批量读取巡检证据并判定阈值。`account_performance_refresh.go` 在各网关后台为 OpenAI 调度刷新评分，和巡检停调开关相互独立。三者共用原巡检设置中的 `performance`，取数和保存规则见[请求链路](../../../../docs/REQUEST_LIFECYCLES.md)。

`account_inspection.go` 将原始运维成功率和自动停调健康指标分开；后者不把临时 429/529、客户端和明确兼容性错误升级为持久健康停调。`account_inspection_recovery.go` 在同一巡检轮次复用文本连接测试，只有巡检拥有的停调、健康条件已解除、没有有效冷却且完整测试成功时才条件恢复。恢复边界独立于人工调度、答题探针和鉴权熔断；不以零流量代替恢复证据。

拥有账号生命周期、凭据持久化、手动测试、用量与额度查询、质量巡检、定时测试和上游计费探测。`account_test*`、`account_usage*`、`account_quality*`、`scheduled_test*` 和 `upstream_*` 按各自运行状态维护实现。

`account_video_test_*.go` 负责[管理员视频生成测试](../../../../docs/CUSTOM_MODELS_AND_MEDIA.md#管理员视频生成测试)。仅单独的手动提交接口创建供应商任务。连接测试和定时任务保持只读。幂等记录绑定管理员、账号和测试编号，查询和下载复用同一任务。

`account_test_models.go` 根据 OpenAI 账号配置提供本地测试目录。普通映射探测使用目标模型，自动透传探测保留请求模型。手动同步上游模型继续使用 `upstream_model_catalog.go`。

`account_proxy_intent.go` 让账号编辑、状态变更和 CRS 同步区分「未编辑代理」和「主动更换或清除代理」。部分更新交由仓储按锁定行合并，避免用旧账号对象撤销并发均分。

质量巡检由 `account_quality_monitoring.go` 编排；`account_quality_capability.go` 筛选可答题的通道，`account_quality_probe.go` 管理预置题、独立判题和自动停调/恢复。`account_quality_monitor.go` 保留综合判定与分组切换；账号列表只用答题结果判色。连续次数和跨轮判定以账号已保存的状态为准，运行报告只用于展示。详见[质量巡检链路](../../../../docs/REQUEST_LIFECYCLES.md#账号级质量监控与降智分组切换)。

`account_quality_results.go` 对本轮已保存的结果执行筛选和排序，再由 `GetOverview` 分页返回。查询参数仅影响展示，缺失的推理 Token 和未完成的耗时排在已知数据之后。

调度开关和有时限的冷却分开判断：前者允许复测，后者到期再入队。`account_test_health.go` 的 `QualityProbeHealth` 接收本次 HTTP 或流式协议错误；判题器不解析响应正文、不开关账号健康状态。文字请求失败不继续画图，发题前失去资格的 `skipped` 不写答题历史。画图阶段只在收到非空白正文或图片后解除首输出超时，角色、思考和工具参数帧不算输出。

`account_quality_queue.go` 处理新账号首测、完整重授权后的复测和冷却到期补测。队列只保存账号 ID 和复核时刻；取出后按最新配置读取账号、复核范围和冷却，复用全量巡检的并发、锁、判题、计数与归属检查。单号任务不覆盖全量报告。额外保留最近 24 个明确答题点，请求故障不挤占点位。

跨域仓储契约在 `internal/ports`，共享账号模型和巡检结果在 `internal/domain`。质量巡检通过 `AccountQualityProbeRepository` 查询、条件保存和切组，账号测试通过 `QualityProbeHealth` 处理探针上游故障。两者由 Wire 显式注入，不在运行时断言通用仓储。上游令牌、额度、TLS、设置、恢复状态和网关图片测试通过消费方接口接入；`ConfigureGatewayRuntime` 保留原启动配置顺序，不复制网关的连接、缓存或锁。

`account_quality_capability.go` 从路由模型目录生成 `probe_platforms`，并在排队和发送前校验实际账号及模型。`account_test_reasoning.go` 使用 `context.Context` 区分质量探针和普通测试，强度在模型映射后适配。`default` 只省略强度参数，不关闭流完整性检查和用量采集。

Ollama Cloud 的手动测试与质量巡检共用默认模型选择。映射后的 Clef 和 Clef-2（含标签）只支持 System One 结构化判断，手动测试走原生接口，不进入文本质量巡检。

`wire.go` 提供本域 ProviderSet。跨域启动装配保留在 `application/service/wire.go`；外部旧调用通过该包的别名继续兼容。独立回归在 `backend/` 执行 `go test -race -tags=unit ./internal/application/accounts/...`。
