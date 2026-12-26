# Admin Account Inspection

账号巡检 feature 负责管理员的巡检策略、手动执行、最近一次快照和账号结果分页。
质量巡检由独立的 `admin-account-quality` feature 和服务负责，拥有自己的设置、运行状态、定时器和手动运行接口；保存或执行账号巡检不会触发质量巡检。

- `data/dtos/accountInspectionDtos.ts`: 设置、运行摘要和账号结果协议。
- `data/datasources/accountInspectionDatasource.ts`: 账号巡检 Query/Action 请求 owner。
- `presentation/widgets/QuotaUsageDistributionChart.vue`: 完整巡检快照的额度使用率分布。
- `presentation/pages/AccountInspectionPage.vue`: 设置、摘要、筛选和结果表编排。

质量探针通过 `/admin/account-quality` 单独管理，支持文字题、绘图、范围选择及按结果自动处置。健康巡检的异常停调与答题停调分开，质量探针不会恢复由健康巡检关闭的账号。详见[账号质量巡检](../admin-account-quality/README.md)。

巡检默认不启用自动 runner；手动执行遵循当前保存的自动停调开关。API Key 的缓存命中率与倍率阈值为 0 时只展示，不作为异常条件。

结果表主列使用后端 `health` 中的健康请求数、成功率和首 Token 耗时，整体运维成功率另行保留。临时限流和客户端请求不兼容不会仅凭低整体成功率触发健康停调。没有健康样本时显示未知；历史报告缺少 `health` 时显示原指标。后续健康轮次会对巡检自己关闭且已无健康异常的文本通道执行恢复测试，完整成功后显示「已恢复调度」；人工和质量探针停调由各自策略控制。

额度分布由后端在结果分页或截断前汇总。每个账号取仍有效额度窗口中的最高使用率；`90-100%` 包含恰好 100%，`>100%` 仅统计已超过额度上限的账号，平均值不截断超额部分。无法取得有效额度上限或利用率的账号单独计入未知数量。
