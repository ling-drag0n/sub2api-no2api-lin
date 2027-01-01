# Admin Accounts

管理账号 feature 负责账号列表、创建/编辑、批量更新、授权和用量展示。

“运维”和“额度”预设默认显示“性能 · 近 N 分钟”。保留已有列偏好；在“列与视图”隐藏性能列后，列表不再请求 `include_hourly_usage=1`。列表、手机卡片和抽屉共用 `AccountHourlyUsageCell.vue`，依次展示平均 TPS、降智率（30/60/180 分钟探针答错率）、首字（平均/p25）、缓存（平均/p95）、本进程上游 HTTP 错误率。首字和缓存的两个值分别着色。错误率颜色使用运维阈值，取不到阈值时保持中性色。“配置全局阈值”进入账号巡检，不是按账号单独配置。

桌面端点击列标题可统一折叠，行内箭头仅切换当前账号。折叠后按缓存平均值、首字平均值、TPS、上游错误率、降智率的顺序选取首个有样本的指标。`useAccountPerformanceColumn.ts` 按当前页账号 ID 保存单行状态，折叠不会重新请求数据。

刷新失败回退时标注“旧快照”。点击数值查看窗口、分位数、成功率、Token 命中率、答错率、连接错误和当前网关非零的性能调度分调整。展开“样本数与统计口径”查看各项分母。未采集与 0% 分开显示。表格不对当前页做局部性能排序。自动刷新比较 `hourly_usage`、`scheduler_score` 和 `scheduler_scores`，即使用量快照未变，探针、连接统计和调度分也可独立更新。指标定义见[请求链路](../../../../docs/REQUEST_LIFECYCLES.md)。

桌面账号页的统计、工具栏和筛选随页面滚动；表格工作区最高为扣除应用顶栏和页底间距后的可用高度。表体使用原生横纵滚动，固定表头，批量栏和分页留在表体外。翻页、排序或筛选只重置表内纵向位置，刷新保留阅读位置。手机卡片随页面滚动，翻页回到首张卡片。

每页超过 50 条时，桌面按表格视口、手机按页面视口虚拟渲染。桌面与手机共用底部分页，在站点配置的条数以外提供 100、200 条，不改变默认值。名称旁的复制按钮只复制完整账号名称，不跟随主页链接或打开详情。

筛选改变立即清空勾选，账号列表与顶部统计共用 300ms 防抖。等待期间手动刷新、排序、切换状态或翻页会直接应用最新条件。切换列表时取消旧的自动刷新请求，旧响应即使迟到也不会写回账号或 ETag。

勾选后保留普通工具栏，在筛选区下方、表格上方显示独立的批量操作栏，「更多操作」仍可导出已选账号。手机保留底部单行批量栏。表头勾选只影响本页；点击已选数量可仅选本页、追加本页或选择全部筛选结果。翻页保留勾选，修改筛选清空勾选。全选结果返回前手动改选会取消旧请求。跨页停止调度时，先确认选中总数和其他页数量，再按确认时展示的范围提交。

OpenAI 普通 OAuth 账号在「重新授权」中复用授权守护的外部授权面板，已有加密登记直接重试，
未登记时可补录账密/TOTP 并绑定当前账号；原手动 OAuth 作为另一种方式保留。
`useAccountAuthorizationGuard.ts` 按当前页账号 ID 批量读取独立守护投影，账号状态下方的盾牌和短状态可打开同一弹窗；
不扩展普通 Account DTO、不逐行请求。仅活跃任务轮询，弹窗打开时暂停列表轮询。
提交任务只刷新守护投影，后台确实完成后才刷新账号，不将排队误报为凭据已更新。

添加账号表单的默认并发为 20，覆盖 OAuth、Codex、PAT 和账密/TOTP 授权导入；
编辑已有账号不会被这个默认值修改，用户手动填写的并发仍按填写值提交。

勾选后，`AccountBulkActionsBar.vue` 显示「复制邮箱」和「代理均分」。`useAccountEmailCopy.ts` 按跨页勾选顺序取邮箱，`accountEmailsDatasource.ts` 每次请求至多 500 个 ID。邮箱格式由服务端判定，前端跳过空值和多行值，忽略大小写去重，全部成功后才按行复制。选择改变、离开页面或请求失败时不写剪贴板。

`AccountProxyBalanceDialog.vue` 与 `useAccountProxyBalance.ts` 展示服务端筛选的候选代理，负责搜索、选择和确认。默认保留明确出口与回退，重新均衡会提示将覆盖的出口和清除的回退。预览按 ID 核对节点和负载行，分配计算由服务端负责。选择变化作废旧预览，刷新代理只保留原选择与可用池的交集。结果未知、仍在执行或退避时用同一幂等键重试。成功后刷新列表，仅在勾选仍与提交一致时清空，取消时保留。详见[勾选账号批量操作](../../../../docs/REQUEST_LIFECYCLES.md#勾选账号复制邮箱和代理均分)。

编辑弹窗打开后保留账号初始快照，后台刷新不覆盖草稿。`accountEditUpdatePayload.ts` 只在明确改绑时发送 `proxy_id`，清除发送 `0`，影子账号不单独编辑代理。

[管理员视频生成测试](../../../../docs/CUSTOM_MODELS_AND_MEDIA.md#管理员视频生成测试)由 `AccountVideoTestPanel.vue` 和 `useAccountVideoTest.ts` 管理。账号和渠道入口共用 `accountVideoTestDatasource.ts`。只有确认费用后才创建任务，暂停、重开和下载均复用已有回执。

多模态账号在创建和编辑时复用 `MultimodalProviderFields.vue`。选择[第三方视频供应商](../../../../docs/CUSTOM_MODELS_AND_MEDIA.md#第三方视频供应商)后，通过 `/v1/models` 获取模型，连接测试只核对目录。切换新建账号的来源时清理未修改的内置中转模型，保留手动映射。

`AccountsPage.vue` 通过 `useAccountUsageCache.ts` 为列表和检查面板共享用量数据。同一版本和来源复用查询，手动刷新令牌变化时重新获取。缓存和进行中的请求索引各最多 512 项，数据有效期 5 分钟，管理员切换或页面销毁时清理。

「添加账号」先从可搜索的厂商目录选择平台，再填写「连接与凭证」和「调度与策略」。OpenAI 新增及编辑表单通过「OpenAI 专属设置」配置 WS、Compact、图片工具和额度暂停策略；普通 OAuth 还可配置 Codex、TLS、订阅档位与 Excel BPS。API Key 是新表单的初始认证方式，Antigravity 默认使用上游地址和密钥。厂商支持的 OAuth、Bedrock、服务账号和其他授权入口在原有认证控件中选择。返回同一厂商保留草稿，更换厂商重新初始化凭证。编辑已有账号直接打开其配置，替换密钥通过原账号更新接口提交。选择厂商和填写账号复用同一个弹窗。首次使用导览等当前弹窗关闭后再自动启动。厂商清单在 `src/core/constants/modelProviders.ts`，与账号列表筛选和渠道创建共用。

`useOpenAIQuotaSnapshotRefresh.ts` 按当前页分批读取 OpenAI OAuth 本地额度、暂停状态和 5h/7d 用量统计，每批最多 200 个账号。常规间隔 30 秒，授权后短时加速，隐藏页面和翻页取消旧请求。只有账号检查抽屉通过 `useAccountsOpenAIUsagePush.ts` 观察当前单个账号，列表不逐行建连或请求 `/usage`。`OpenAIQuotaResetCell.vue` 保留手动查额、用卡和窗口展示。“使用统计”的上游详情仍由 `useOpenAIUsageDetails.ts` 管理。后台同步独立于页面，详见 [用量说明](../../../../docs/OPENAI_USAGE.md)。

OpenAI OAuth 授权步骤可选择 Sign in with ChatGPT（SIWC）。完整回调 URL 必须保留已签发 `client_id`；切换认证方式会清空已有授权会话，重新授权 SIWC 账号继续使用该协议。入口、刷新和模型请求边界见 [SIWC 说明](../../../../docs/OPENAI_SIWC.md)。

账号列表的“同步上游模型”通过 `useAccountUpstreamModelSync.ts` 按每批 20 个账号调用批量同步 Action，`UpstreamModelSyncResultsDialog.vue` 展示进度与逐账号结果。成功后刷新列表，失败/跳过账号保持选中；保存规则和平台边界见 [同步说明](../../../../docs/ACCOUNT_UPSTREAM_MODELS_SYNC.md)。

- `data/dtos/adminAccountDtos.ts`, `openAIQuotaDtos.ts`: 账号创建/更新、混合渠道预检、Codex 导入、OpenAI quota、模型和临时不可调度状态等账号专属协议类型；`src/types` 仅保留兼容转发。
- `data/datasources/adminAccountQueries.ts`: 列表、ETag、详情、摘要、统计、用量、临时不可调度状态、Ollama Cloud 状态、模型、Antigravity 默认映射和上游计费设置/快照查询。
- `data/datasources/adminAccountActions.ts`: 账号创建/更新、OAuth 凭据应用/错误清理、Codex session/PAT 导入、上游模型同步、CPA 测试、页面批量操作、导出、账号状态维护、重复账号、上游计费探测、OpenAI OAuth 主动批量额度查询和 Ollama Cloud 配置动作。
- `data/datasources/adminAccountOAuthActions.ts`: 通用账号与 OpenAI OAuth 授权 URL、code exchange、cookie 授权和 refresh token 动作；旧 `accountsAPI` 继续兼容转发。
- `data/datasources/adminAccountsDatasource.ts`: 旧 `accountsAPI` 兼容聚合与尚未迁移的账号操作。
- `data/datasources/scheduledTestsDatasource.ts`: 账号定时测试计划、启停、删除和结果查询。
- `presentation/openAIServiceTierBilling.ts` 与 `presentation/widgets/BulkEditServiceTierOption.vue` 控制自定义 OpenAI API Key 中转的档位选项。服务端按生效地址再次校验。单个账号换址后需重新选择，批量编辑可保持原值、启用或关闭。
- `presentation/pages/`: 列表查询、筛选、刷新和对话框编排。
- `presentation/composables/useAccountTableInteraction.ts`: 处理表格拖选、表头勾选和列表渲染后的滚动定位，数据请求仍由页面管理。
- `presentation/widgets/AccountPriorityCell.vue`: 优先级快捷调整、450ms 合并保存与卸载清理；直接调用账号 Action，成功后由列表 owner 合并返回账号。
- `presentation/widgets/AccountProbeHistory.vue` 与 `AccountUsageProbeSection.vue` 在用量窗口首行展示 `extra.account_quality_history` 最近 24 次明确答题结果，最新在右。仅 `answer_outcome=passed/wrong` 显示绿/红点；请求异常、待确认及纯绘图不替代最近答案或时间。悬停、点按或左右键可查看题目、答案和时间。当前故障看账号状态，逐次请求详情看质量巡检。复用列表刷新，不逐行请求。
- `AccountStatusIndicator.vue`、临时停调详情、操作菜单和抽屉共用 `useAccountStatusNow` 判断冷却是否到期，不把历史答题点当成当前故障。带状态码的临时停调与限流、过载重叠时保留详情入口和各自的状态标记。单独过载归入「临时不可调度」。自动刷新开启后，列表即使返回 304 也会重新读取按当前时间计算的状态汇总。
- `presentation/widgets/AccountProbeSchedule.vue` 在调度开关下展示最近的探针动作。点开或悬停可查看 `extra.account_quality_paused_at` 和 `extra.account_quality_resumed_at` 的本地时间。只在 `quality_auto_paused` 且调度关闭时标记当前「探针停调」。旧记录没有动作时间时，不用答题时间代替。
- `presentation/widgets/AccountUsageWindowPanel.vue` 与 `usageWindowDisplay.ts`: 负责官方额度窗口、本地请求/Token/账号费用/用户扣费和 7d 预估费用的展示选择；未知官方桶继续由用量详情区保留，窗口判定和费用估算不进入账号请求生命周期。
- `presentation/widgets/create/`: 创建表单的领域字段。
- `presentation/widgets/edit/`: 编辑表单的领域字段。
- `presentation/composables/`: 有界的表单策略、OAuth 与提交编排。
- `presentation/antigravityQuotaDisplay.ts`: 分组额度进度条和模型额度汇总的纯展示转换；请求与定时器继续由现有单元格持有。

账号列表页保留路由、请求和弹窗编排，表格 DOM 由 `AccountsTableView.vue` 静态承载。列表列偏好、展示映射、今日统计和上游额度分别由同域 composable 管理；表格只消费 `accountTableViewContext.ts` 的 typed context，不直接请求 API 或创建 watcher、timer。`excel_bps` 独立筛选普通 OpenAI OAuth 账号的账号级 BPS 状态，筛选在后端分页、导出与上游计费快照前生效；编辑开关保存为 `extra.excel_bps_enabled`，显式 `false` 覆盖旧字段。

`oauth_quota` 在服务端分页前筛选已持久化的 OAuth 用量快照：支持有额度、任一窗口满额、OpenAI 有可用重置次数、OpenAI 5h 满额和 OpenAI 7d 满额；缺少快照的账号保持未知，不会被误判为有额度或满额。

请求生命周期由 presentation 明确持有：账号页负责列表 AbortController、ETag、筛选和写后刷新；今日统计 composable 用请求序号忽略过期响应；上游计费 composable 负责费率 ETag、轮询暂停条件、探测后的列表刷新和额度缓存失效。重复账号 Action 在请求成功前将幂等键同时保存在内存与 `sessionStorage`，失败重试和页面重载继续复用同一个键。

当前接口 owner 盘点：列表、详情、摘要、统计、用量和只读快照属于 Query；创建、更新、删除、授权、批量操作、导入导出与主动探测属于 Action；账号专属请求/响应类型属于 `data/dtos/adminAccountDtos.ts`。迁移按调用链分片推进，兼容 `accountsAPI` 在所有旧消费者迁完前保持相同方法和响应形状，兼容 `@/types` 继续转发已迁移类型。账号页和批量编辑对话框直接依赖 Query/Action owner，不再经过统一 admin barrel。

账号额度通知的账号级阈值仍由 `useQuotaNotifyState.ts` 管理；其中全局启用状态直接读取 `admin-settings` datasource，失败时保持关闭，不再通过统一 admin barrel 跨域访问。

定时测试面板直接依赖 `scheduledTestsDatasource.ts`，由面板继续持有打开时加载、创建后刷新、局部更新、删除和结果展开状态。

OAuth composable 和创建账号的 OAuth 兑换编排直接依赖账号 OAuth Action、账号 Action owner 或对应平台 datasource。授权 URL、state/session、代理参数、code exchange、cookie 授权、refresh token 和旧服务器 capabilities fallback 的请求语义保留在 feature data；composable 继续拥有 loading、错误反馈和凭据组装。

账号管理页挂载的 `AdminReAuthAccountDialog.vue` 统一通过 `apply-oauth-credentials` 提交各平台的重新授权结果。服务端增量合并 extra、清理错误和 Token 缓存，并为符合条件的账号安排质量探针；弹窗成功后发出 `reauthorized` 事件并关闭。普通 Token 刷新不触发质量探针。未挂载的 `ReAuthAccountDialog.vue` 保留原有的 `update + clear-error` 流程。

OpenAI 管理员弹窗关闭、卸载，或账号、代理、认证方式、管理员变化时，会使已有链接和兑换操作的异步响应失效；弹窗仍打开时切换上下文也会清空旧表单输入。`useOpenAIOAuth.ts` 在重置或重新申请链接时递增代次；旧请求不得补回新弹窗的链接、错误或加载状态，也不再触发尚未发送的账号凭据写入。已经发出的写请求不回滚；其迟到响应不会触发提示、事件或页面更新。此保护限定 OpenAI 手动 OAuth 流程。

创建和编辑对话框拥有各自的 reactive form，并在 setup 中同步装配 watcher、授权和提交 composable。字段组件只通过明确的 typed context 读写表单与触发动作，不持有 API 或 Store。

客户端 WS 模式和 HTTP → WS 模式分开配置。手动新建普通 OpenAI OAuth 和 API Key 账号默认使用 `ctx_pool`；SIWC、Agent Identity 和 PAT 保持各自协议默认。编辑已有账号时，缺少账号模式和旧启用字段表示「跟随网关默认」。不调整此项不会改写原设置；主动恢复继承会移除对应账号类型的模式和旧启用字段，不向后端发送 `inherit`。原生入口首轮没有可用候选时，支持 Responses 的 `off` 账号也可以通过 HTTP 桥接。

Codex 会话批量导入只发送手动选择的 WS 模式；后端仅为新增普通 OAuth 补 `ctx_pool` 和 HTTP 模式 `off`。创建时的预热偏好用 `prewarm_on_create` 传递，不覆盖已有账号。

普通 OpenAI OAuth 和 SIWC 在创建、编辑和批量编辑中共用「HTTP → WS 模式」的 `off / first_turn / full_session` 选项，保存到 `extra.openai_http_ws_session_mode`。仅选上下文池不会升级 HTTP 请求。普通 OAuth 的首轮加速要求账号允许 WSv2，可携带工具与完整历史；旧加速布尔值为真且未设置新模式时视为首轮加速。全会话 WS 和 SIWC 的 HTTP → WS 仍独立于客户端 WS 模式；SIWC 只认显式模式，缺省为 `off`，不使用 Codex 预热。

创建/编辑链路直接依赖账号 Query/Action owner：创建、更新、混合渠道预检、Codex 导入、上游模型同步、CPA 测试和创建后主动计费探测均不再经过统一 admin barrel。Web Search 全局开关与 TLS 指纹 profile 列表继续由 `admin-settings` datasource 所有。旧 `accountsAPI` 保持同名函数身份，供旧导入和其他兼容消费者使用；数据导入与 CRS 预览/同步的运行时调用已直接进入明确 owner。

- `accountEditorContext.ts`: 字段组件的最小类型契约。
- `accountFormPolicy.ts`: 创建和编辑共用的纯表单转换。
- `useCreateAccountEditorPolicy.ts`: 创建表单 watcher 与字段动作。
- `useCreateAccountOAuthActions.ts`: 创建账号的 OAuth exchange/import/batch 流程。
- `accountEditUpdatePayload.ts`: 按账号类型和平台构造编辑 payload。
- `useEditAccountSubmission.ts`: 编辑校验、风险确认与更新请求编排。
- `useCPATestConnection.ts`: CPA 未保存表单的连接测试、策略参数和反馈状态。
- `useAccountsUpstreamBilling.ts`: 上游计费探测、额度缓存、批量查询和定时刷新。
- `useAccountColumnPreferences.ts`: 列可见性迁移与服务端派生查询参数。
- `useAccountTodayStats.ts`: 当前页今日统计的请求并发保护。
- `useAccountTablePresentation.ts`: 纯列定义、徽标和单元格格式化。
- `BulkEditOpenAICustomRelayOption.vue`: OpenAI OAuth 自定义转发端点开关与地址输入。
- `BulkEditExcelBPSOption.vue`: BPS 账号批量开关的三态选择；后端验证资格并用数据库条件限制写入。
- `BulkEditCodexThinkingTagOption.vue`: 批量更新 Codex thinking tag 规范化开关，保持批量编辑主对话框在维护上限内。

新增平台字段时同步检查创建、编辑和批量更新 payload。不要复制无边界表单、把完整 Pinia Store 传入字段组件，或把控制器重新堆回单一 SFC。运行时代码保持在 1500 行以内，新增职责应进入现有有界组件或 composable。

验证入口：

```sh
pnpm exec vitest run src/features/admin-accounts
pnpm run typecheck
```

临时不可调度规则的 scope 归一化、旧值解析和可选字段序列化由 `presentation/accountFormPolicy.ts` 维护，创建/编辑 advanced widget 共用该协议；自动范围省略 scope。显式范围须在所有节点升级后启用，详见 [同步与回退边界](../../../../docs/UPSTREAM_SYNC_20261013.md)。

Claude 5.5 和 5.6 的原生白名单、Bedrock 映射预设以及 Antigravity 自有分档模型由 `presentation/composables/useModelWhitelist.ts` 维护。同步结果在原 `models` 列表之外可附带 `metadata`；已有列表调用保持兼容。

OpenAI 渠道的默认模型选项由同文件的 `openaiChannelModels` 独立维护，供创建表单、模型下拉和“填充相关模型”共用。平台下拉直接按平台清单生成选项及顺序；未指定平台时继续使用完整的 `allModels` 总目录。调整渠道清单不裁剪总目录，也不自动清理已保存或手动添加的模型。

OpenAI 与 Anthropic API-key 的 WebSearch 模拟共用已有三态字段和全局可见条件。创建 extra 的纯转换由 `accountFormPolicy.ts` 所有，编辑 payload 由 `accountEditUpdatePayload.ts` 所有；OAuth 不显示或启用该模拟。

`presentation/accountFilterState.ts` 校验并持久化账号平台/状态筛选；`presentation/accountQuota.ts` 统一 API Key、Bedrock 与 service account 的本地配额展示和编辑资格，池模式权限保持独立。

`GrokModelDiagnosticsPanel.vue` 查询已保存账号详情并显式刷新目录；诊断和 API 类型由同 feature 的 `data/dtos/grokModelDiagnostics.ts` 所有。Grok 白名单同步只补下拉可选项，不自动改变选择。账号切换后忽略迟到响应，旧节点缺少诊断字段时显示兼容提示。

`presentation/accountCreateOpenAIExtra.ts` 构造创建账号的 OpenAI extra；`openaiImageSizeTiers.ts` 与 `OpenAIImageSizeTiersField.vue` 统一创建、编辑和批量更新的图片档位。缺省/全选不限，批量 null 不修改、显式空数组清除限制；启用前须完成全部节点升级，见 [同步审查](../../../../docs/UPSTREAM_SYNC_20261104.md)。

`AdminAccountTestDialog.vue` 与 `AccountTestDialog.vue` 为原生 GPT Image 2.6 提供 SVG/GIF 输出测试，使用共享 `GPTImageOutputFields.vue`，结果按实际格式预览和下载。后端校验文件而非只看格式标签；ChatGPT App 账号的 GIF 测试走 conversation animation intent，SVG 测试自动回退到 Codex legacy Images 链路。

两个连接测试入口均支持按模型 ID 搜索或手输。图片提示词和格式选项按实际映射目标展示，发起探测时提交公开模型 ID，由后端读取当前账号配置。

`CNProviderUsageCell.vue` 保留手动探测结果直到供应商快照实际变化；账号/模式切换与卸载使旧响应失效，
普通列表刷新不新增探测。Gemini refetch 有旧结果时继续展示进度条。Command Code/Cline 仅官方主机显示余额查询；
`modelRoutedProviderCatalog.ts` 保存两者的内置模型目录，`ModelRoutedProviderSetup.vue` 是创建/编辑页的专用说明面板。
`accountEditorFlags.ts` 从存储值还原编辑页开关（Grok 客户端工具缓存、Gemini `explicit_cache_upstream`）。

`OpenAIPassthroughModelFilterField.vue` 在创建、编辑和批量表单复用默认关闭的账号模型筛选开关；
extra 和模型来源名单仍由原 payload owner 保存。`OpenAIQuotaResetCell.vue` 展示实际观测时间，
刷新失败保留旧窗口，账号切换和卸载使在途查询失效。启用和回退要求见
[后续同步](../../../../docs/UPSTREAM_SYNC_20261116_FOLLOWUP.md)。

OpenAI OAuth 的 `OpenAIQuotaResetCell.vue` 按采样时间合并推送、列表和查询结果，优先显示 5h / 7d 已用比例和倒计时。额度条下方按窗口常驻显示本地请求数、Token、账号计费和用户扣费，无上游快照时仍显示已有的本地统计。仅在 7d 上游使用率和本地账号计费均为正数时，预估周窗口用满时的账号总费用。

重置卡区分未知卡数和零张。用卡异常和 24 小时内到期的提示在折叠时也显示。展开详情不请求上游，可查看额度来源和采样时间、逐卡到期、自动用卡条件和状态、最近答题、额外窗口、服务端 Token 用量和每日明细。手动用卡须确认，确认时复核可用数量；成功后回读失败不复用原卡数。

`presentation/accountAutoResetCredit.ts` 还原和校验自动重置草稿，`OpenAIAutoResetCreditFields.vue` 提供独立 5h/7d 条件和阈值，`OpenAIAutoResetCreditStatus.vue` 展示账号列表状态。缺省关闭；开启至少选一窗；不把服务运行态随编辑写回。`useAutoResetCreditSwitch.ts` 只在普通 OpenAI OAuth 账号上提供快捷开关，开启前确认当前条件。保存经单账号 `bulkUpdate` 按键合并 `extra.auto_reset_credit_enabled`，不回写阈值、探针历史或调度。已开启时，主动查询额度成功会通知后台按条件检查是否用卡。

`AccountsDialogsHost.vue` 保持行操作菜单同步可用。检查抽屉和低频对话框直接按文件异步导入。风控页通过 `modelWhitelistSelector.ts` 使用模型选择器，模型数据与同步操作仍由账号模块持有。

Seedance 厂商入口使用多模态分组和 `media_protocol=ark`。创建与编辑复用 `MultimodalProviderFields.vue`，区域地址和模型目录由 `seedance.ts` 维护。存量中转保持原协议，密钥只在创建或主动替换时提交。连接测试仅读取任务接口，不生成视频。参见[供应商设置与价格](../../../../docs/CUSTOM_MODELS_AND_MEDIA.md#seedance-价格和币种)。
`CreateAccountPasswordTotpFields.vue` 只负责账密/TOTP 字段、Codex/SIWC 协议选择与原生校验；提交中锁定这些输入。`useCreateAccountPasswordTotp.ts` 负责协议状态、离开该模式后的清理、授权守护导入、幂等请求复用和成功回调；创建弹窗继续拥有表单与关闭编排。
`CreateOpenAIOAuthExtraFields.vue` 承载普通 OAuth 的订阅档位与 Excel BPS 字段，不持有请求或改变创建 payload。
