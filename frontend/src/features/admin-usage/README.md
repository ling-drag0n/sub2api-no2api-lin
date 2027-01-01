# Admin Usage

管理员用量域负责用量明细、统计、筛选、导出、清理任务和错误请求联动。

## Owner

- `data/datasources/adminUsageDatasource.ts`: 用量列表、统计、搜索和清理任务协议；`adminUsageAPI` 仅保留兼容对象，新 presentation 调用使用命名导出。
- `presentation/pages/UsagePage.vue`: 用量明细、错误请求、用户排行与缓存分析四类视图的页面编排。排行隐藏时保留排序和条数，切回时仅在查询条件变化后补查。
- `presentation/widgets/UsageCacheAnalysis.vue` 与 `presentation/cacheMetrics.ts`: 按时间、路径和实际协议汇总 Token，按有效首字计时样本求平均。上报覆盖率、出站采集率和可信会话识别率共用非历史请求分母，识别率不是可比率。明确零算上报，未上报不进入命中率样本。历史估算单列。路径、输入长度、协议、缓存键来源、会话识别、发送方式、上游模型筛选随下钻、分页和导出保留，重置后退出缓存分析范围。
- `UsageCacheBadge.vue` 和 `UsageCacheDrawer.vue` 只向管理员展示本轮事实、实际返回的上游诊断和符合条件的跨轮对照。未识别会话与有会话但无合格上轮分别提示。`presentation/cacheComparison.ts` 使用服务端返回的上轮记录和网关完成时间，不从当前页或异步入账时间猜测。路径变化直接展示前后两轮的原生或 SIWC 路径，与 HTTP/WS 协议变化分开。仅明细列表请求 `include_cache_diagnostics=1`，导出只取本轮。未上报读量在页面显示为未知、在 Excel 留空；明确零值和历史记录保留原数值。缓存下钻导出保留原首字列，另列与抽屉、聚合口径一致的本地首字时间。
- [useUsageDateRange](../../common/composables/useUsageDateRange.ts) 供管理端和用户端共用。首次打开和重置时默认选择浏览器本地的「今天」。刷新时「今天」跟随本地日期，「近 24 小时」随当前时间滚动。翻页、排序和分批导出复用同一区间，链接中的固定时间和自定义日期保持原值。
- `presentation/widgets/UsageFilters.vue`: 用户、API Key、账号、分组、模型及请求属性筛选。
- `usageTable.ts`: 用户端与管理员端共享用量表的稳定公开入口；内部实现仍由本 feature 持有。
- `usageStatsCards.ts`: 用户端与管理员端共享统计卡片的稳定公开入口。
- `admin-dashboard/data/datasources/adminDashboardDatasource.ts`: 模型统计和聚合快照的跨域数据 owner。
- `admin-users/userBalanceHistoryDialog.ts`: 余额历史弹窗的稳定公开组件出口。
- `admin-ops/errorLogTable.ts`、`errorDetailDialog.ts`: 错误表格与详情弹窗的稳定公开组件出口。

## 约束

- presentation 不得依赖 `@/api/admin`、`adminAPI` 或 `adminUsageAPI`。
- 跨 feature 组件只能通过具体命名的公开出口引用，不得直接导入其他 feature 的 `presentation/`。
- 共享用量表和统计卡片必须显式传入 `audience="user"` 或 `audience="admin"`。用户 audience 即使收到异常的管理员字段，也不得渲染账号、上游模型/端点、映射链、渠道、账号费用或账号计费信息。
- 列表 AbortSignal、300ms 搜索防抖、防陈旧序列、分页/筛选、导出分批和清理轮询时序必须保持不变。
- `/admin/usage` 路由依赖的中英文 key 由全路由 locale scope 测试覆盖。
- 计时来源、本地/上游原值和差值仅管理员可见。用户首字与耗时由后端 DTO 投影，界面保持原样；规则见 [OpenAI 请求计时](../../../../docs/OPENAI_TIMING.md)。
- 管理员请求明细、详情弹窗和导出展示独立 `reasoning_tokens`；用户 audience 过滤该列，用户 DTO 不返回此字段。上游未返回计数及历史记录显示 `-`，明确返回 0 时显示 0。推理 token 已包含在输出 token 中，不另行计费。

快速列表返回 `total_is_lower_bound` 时，分页组件把记录数和页数标成下限。缺省或 false 时恢复精确值文案。导出请求继续使用 `exact_total=true`。

## 验证

```sh
pnpm exec vitest run src/features/admin-usage
pnpm exec vitest run src/core/i18n/__tests__/routeLocaleCoverage.spec.ts
pnpm run lint:check
pnpm run typecheck
```
