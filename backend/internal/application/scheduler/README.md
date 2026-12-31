# Scheduler

OpenAI 候选评分与管理端预览均从 `protocol/account_performance_score.go` 读取进程内只读快照。每轮排名固定一份快照，不在选号时访问性能统计库。加权默认关闭，过期或缺少有效样本时保留原评分。详见[请求链路](../../../../docs/REQUEST_LIFECYCLES.md)。

持有账号候选评分、Top-K 与加权排序、粘性会话选择、利润准入状态、并发槽位、优先级准入、CPA/Live/WS 租约、错误限流和调度快照。账号快照、退休分组、写入 epoch、outbox 水位与后台重建由同一 SchedulerSnapshotService 管理。

账号选择只通过候选读取、粘性会话、策略快照、流恢复和槽位五个消费方接口调用网关策略。构造器复用原仓储、快照、并发服务及统计对象，不复制计数器、锁、重试预算或释放回调。AccountSelectionResult 的利润门与粘性命中状态保持私有；请求内的评分计划仅公开用于检查的值字段，并排除 JSON/YAML 序列化。

仓储与缓存接口归 ports，写入令牌、分组租约、引擎状态和调度请求值归 domain。高级调度配置继续读取 settings 的同一共享缓存。wire.go 导出 ProviderSet，按原时机启动并发清理、限流和快照后台工作。

`ratelimit_quality_probe.go` 接收当前质量探针的结构化上游错误，复用限流、过载与显式临时规则。`QualityProbeHealth` 复用已有 `RateLimitService`，通过 Wire 注入专用写入端口。授权故障与冷却均按请求目标（平台、类型、凭据、代理 ID）条件写入，成功后才更新运行态，不改套餐、不删号、不联动同工作区账号。网关与探针共用 OAuth 401 冷却结构 `TempUnschedState` 和 OpenAI 429 的模型范围判断 `openAI429ModelScope`。账号冷却只延长不缩短，401、临时规则和流超时写入后失效详情缓存，下次读取以数据库实际生效的原因为准。

OpenAI 429 从额度耗尽窗口、错误体和 `Retry-After` 取最晚截止；仅有重试提示不代表额度或授权已恢复。账号熔断与限流是独立状态，额度回读和分钟任务只解除自身的熔断标记与内存拦截。

V2 重建无分组候选池时不使用管理列表的 `active` 筛选：它会排除正在冷却的账号。候选池按持久状态和调度开关决定成员，选取时再判断冷却，避免到期后等待下一次重建。

测试：在 backend 目录运行 `go test -race -tags=unit ./internal/application/scheduler/...`。网关组合测试继续验证真实候选重查、分组迁移、并发释放和身份亲和。

`openai_quota_auto_reset.go` 按独立窗口检查自动兑换阈值，并通过小接口发送有界通知；不导入提供方服务、不在候选过滤中访问数据库或上游。原普通暂停规则和无显式容量冷却时的重试预算继续生效。
