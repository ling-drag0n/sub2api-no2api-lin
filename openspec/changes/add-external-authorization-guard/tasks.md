# 授权守护：精简重构验收

## 当前范围

2026-12-21 按用户确认的解耦边界，撤掉未发布的外部五接口协议，
直接复用 sub-convert 的 `/api/v1/relogin`。2026-12-22 再按用户确认移除独立验证阶段，
统一现有失效判断；2026-12-23 补齐账号管理联动，见下一节。下方各次验证只对应当时版本，
不将历史通过结果当作后续调整的验证证据。

## 2026-12-23 合并 upstream/main

上游冻结到 `644674c99`，自定义分支冻结到 `05f514a1f`。
上游新增视频迁移已占用 392，因此未部署的授权守护迁移顺延到
`393_external_authorization_guard.sql`，SQL 内容保持不变；下方历史编号不改写。
保留 Token 刷新优先、永久失败交接、取消及凭据条件回写的现有语义。
本轮冲突决策与验证见
[同步记录](../../../docs/reviews/upstream-sync-20261223-custom/README.md)。

## 2026-12-23 合并 origin/main

- 用户确认将 `origin/main` 合入 `dev-custom`，已从 `20990a0b0` 快进到
  `a9a1e6a51`，纳入 97 个提交；未推送，未创建本地业务提交。
- 合并前 134 项未提交改动以 stash `6c12115784bd9ff73c18e7b627a92f008bd6c0f1`
  保留，原 HEAD 另存分支 `backup/dev-custom-before-main-20261223`。
  恢复后索引重新保持未暂存，所有原文件均保留；33 个未与远端重叠的已修改文件
  字节摘要一致，原 74 个未跟踪文件除迁移说明外内容一致（迁移仅重命名）。
- 处理 6 个冲突文件：保留新主线生命周期与本地守护停止顺序，Wire 按合并后的
  provider 图重新生成；保留远端批量操作栏及本地授权状态提示；合并两份 README。
  Token 撤销识别复用新主线共用函数，不保留已被替换的私有分类器。
- 远端已使用迁移 389—391，本地未发布迁移改名为
  `392_external_authorization_guard.sql`，SQL 内容不变；历史验证中的旧编号保持原记录。
- 合并后全仓 Go 编译、核心授权/HTTP、Token 刷新、调度及相关网关回归通过；
  前端 typecheck 和相关 ESLint 通过。前端扩围测试 181 项通过、1 项失败：
  原本地 `CreateAccountDialog.vue` 1582 行超过 1500 行维护门禁。
  已核对合并前后该文件 SHA-256 完全一致，本轮保留原改动，不放宽门禁或附带重构。
- 合并后干净 PostgreSQL/Redis 中 29 组、含子用例 68 项通过，验证新主线迁移与
  改名后的守护迁移共存。临时容器及卷已清理，没有连接现有业务库。

备份摘要与验证日志：`artifacts/merge-origin-main-20261223-preservation.json`、
`merge-origin-main-20261223-compile.log`、`merge-origin-main-20261223-integration.log`。

## 2026-12-23 账号管理联动

- [x] 普通 OpenAI/Codex OAuth 的「重新授权」复用外部授权面板，保留原手动 OAuth。
  已登记账号直接重试；未登记可补录邮箱、密码、TOTP，绑定当前账号和原工作区。
- [x] 列表按当前页账号 ID 批量读取独立守护投影，已确认未登记时显示入口，
  有登记时显示状态和固定原因，点击徽标打开同一重授权弹窗；不逐行查询。
  PAT、SIWC、Agent Identity、影子账号保持原入口。
- [x] 既有登记 GET 只增加 `account_ids` 筛选，每次最多 100 个、去重，
  显式空值/非法值返回 400，不回退全量。COUNT 与分页结果使用相同筛选。
  不扩展通用 Account DTO，不新增后端表、路由或任务协议。
- [x] 提交与完成事件分离：queued 只刷新守护状态，真正 succeeded 才刷新账号。
  历史成功任务初次载入不冒充本次完成；关闭弹窗不取消后台任务。
- [x] `can_cancel` 优先于重试，含验证码等待、取消待确认和已禁用登记清理；
  `sync` 不取消。登记读取失败不显示绑定导入表单，提供重新读取入口。
- [x] 面板使用当前账号/管理员生命周期隔离旧响应；手动 OAuth 切换作废旧兑换。
  列表只对活跃任务批量轮询，弹窗打开时暂停列表轮询；不增加全局 Store。

本轮主代理验证：

- 前端相关 16 个测试文件、166 项通过，覆盖新面板与徽标 20 项、
  原手动 OAuth 生命周期、账号页、导入、列表导航、批量查询与轮询。
- `pnpm run typecheck` 与相关 ESLint 通过；使用当前真实组件构建的 Chrome
  合成 API 验证通过：已有登记重试、未登记绑定、queued 不报成功、完成事件一次、
  手动 OAuth 切换、取消待确认、sync 锁定和 390px 移动宽度。
  截图/脚本位于 `artifacts/authguard-accounts-20261222/`。
- 后端模块/客户端/handler/仓储定向测试通过；全仓 Go 编译检查通过，
  日志 `artifacts/authguard-accounts-compile.log`，不等同全量测试。
- 主代理独立新建一次性 PostgreSQL 18.1、Redis 8.4，宿主 Go 1.27.5 / Windows，
  29 组、含子用例共 68 项通过；含批量 ID 筛选、未知 ID 不回退全量、
  COUNT、未绑定登记排除与 pending 任务优先，以及原取消/CAS/调度回归。
  日志 `artifacts/authguard-accounts-integration-20261222.log`。
  测试前确认无外部测试库配置，临时容器及匿名卷已清理，未连接业务库。
- 文档门禁在 Go 1.26.12 只读容器通过，`git diff --check` 通过。

验收中修正了待取消任务误显示重试、登记读取失败被当成未登记、
新旧异步操作相互覆盖、输入变化复用导入 ID，以及 Vue runtime-only 模式的组件构建问题；
最终使用实际 SFC 构建和行为测试验收，没有用静态截图代替功能验证。
最终只读复核发现轮询失败后恢复成功仍残留错误提示，已在读取成功时清除提示，
并新增瞬态轮询失败恢复的回归；其余已审集成链路未报告确凿 P1/P2。

本轮未修改外部 sub-convert、未部署、未执行真实账号 OAuth。

## 2026-12-22 结果可见与真实取消（本轮）

- [x] 区分邮箱验证码、手机号、手机验证码及 MFA 验证原因；完成结果区分
  凭据更新、恢复调度与保持原暂停，不回显外部原始消息。
- [x] 取消先撤销本地写回资格；worker 每秒读取任务状态并中断运行中的 HTTP，
  支持另一实例提交取消。已有 `sync` 检查点不提供取消。
- [x] 挑战返回后加密保存会话 ID 和原外部连接快照，复用原 `/api/v1/relogin`
  的 `action:cancel`，不新增外部接口、验证码输入页或 resume 流程。
- [x] 外部取消未知保留 `external_cancel_pending` 和再次取消入口；待清理句柄
  在登记行锁下阻止后续授权入队和领取登录任务，不阻塞 `sync`；登记禁用仍可清理句柄。
- [x] 取消先于挑战返回时不复活本地任务；清理按句柄 CAS，不误清新句柄；
  成功凭据仍受原提交 CAS 约束，取消后的迟到结果不写入账号。
- [x] 外部取消正确读取真实 `error.code` 嵌套终态；未知响应、鉴权失败及
  网络故障不视为远端已取消。句柄和连接快照不进入管理 JSON。

主代理实际验证：

- 核心模块、外部客户端与共用协议包定向测试通过；仓储
  `^TestAuthorizationGuardStore` 定向测试通过。
- handler、routes、middleware 的 `AuthorizationGuard|AuthGuard` 回归通过；
  `go test -p=2 -timeout=180s ./... -run '^$'` 全仓编译通过，不等同全量测试。
- 前端相关 9 文件 121 项通过，其中守护模块 4 文件 30 项；最终精简后
  `pnpm run typecheck`、守护 feature 及中英文翻译 ESLint 均通过。
- 宿主 Go 1.27.5 / Windows，独立新建 PostgreSQL 18.1 和 Redis 8.4，
  仅映射随机 `127.0.0.1` 端口，无业务卷，测试前确认没有外部测试库配置。
  最终 28 组测试通过，含子用例共 64 项、0 失败；覆盖本轮取消/挑战保存/CAS/去重，
  并回归既有凭据写回、暂停归属和刷新冷却。测试容器及其匿名卷已清理。
  最终日志：`artifacts/authguard-cancel-integration-20261222-verified.log`；
  首轮 26 组 / 60 项记录保留于 `authguard-cancel-integration-20261222.log`。
- 浏览器使用真实 Vue 页面和中英文翻译、合成 API，在 Chrome 中验证桌面与
  390px 移动宽度、具体失败原因、禁用登记取消、sync 锁定、成功/待确认取消和
  取消期间按钮禁用，无页面运行错误。脚本及截图：
  `artifacts/authguard-cancel-20261222/`；没有连接账号服务或真实数据库。
- 文档门禁在 Go 1.26.12 容器通过；`git diff --check` 通过。

验证中实际发现并修复：HTTP 中断测试的 httptest fixture 未消费请求体/刷新响应，
导致首轮超时；测试 fake 未适配取消待确认原因；最终 UI 精简遗留无参函数被模板
传参的 TS2554。最终复核另发现：旧任务被取消/取代后立即重试，迟到挑战会被
活跃/句柄合并唯一索引拒绝保存。已将活跃唯一索引与登记行锁下的待清理入队门控
分开，列表优先展示待清理句柄，新增“新任务先入队”和“多个迟到句柄逐个清理”
真实数据库回归，完整重跑通过。连接快照也收缩为取消实际需要的三个字段，
构造器按 Go 1.26 嵌入字段语法修正并重跑核心测试。均保留真实失败事实，
不以先前通过结果代替最终重跑。

本轮不改外部 sub-convert，不部署、不执行真实 OAuth、生产迁移或真实账号取消。
最终需求与代码精简双项只读复核均已收齐；已确认迟到句柄冲突问题闭合，
当前审阅范围内未发现新的 P1/P2。未将此结论等同生产联调或整仓全量测试通过。

## 2026-12-22 根本收敛

- [x] 任务改为 `authorize → sync → done`；外部返回后同任务检查身份和写回。
- [x] 删除独立 `verify`、候选 Token 持久化、验证失败计数及验证重试队列。
  未发布迁移 389、SQL 列/参数/扫描、接口、前端阶段类型和测试同步删除，不保留兼容分支。
- [x] 删除管理适配器的候选业务出口 Probe；网络出口探通不再是保存新 Token 的前置条件。
- [x] 正常刷新与授权巡检共用 `protocol.IsPermanentOAuthRefreshError` 单一判断；
  删除原私有 wrapper，不再维护额外的永久错误列表。请求侧两处分流也共用
  `openAIAuthorizationFailureReason`，不重复解析明确 401 的特征。
- [x] 手动和周期巡检共用 `inspectRegistration`，保留原有刷新流程及失败短间隔重检。
- [x] 区分自动删除的“受管账号保留”与“旧凭据 CAS 未匹配”。前者回到正常
  401 冷却/刷新，后者继续忽略迟到错误；两者均不误触发外部登录。
- [x] 保留活跃任务去重、凭据/租约/版本 CAS、暂停归属及提交后的同步补偿。
- [x] 外部结果只映射实际使用的三 Token 和 `client_id`，不接受多余账号补丁字段。

本轮实际验证：

- `go test -p=2 -timeout=60s ./internal/modules/authguard ./internal/infrastructure/externalauth/subconvert ./internal/application/protocol -count=1` 通过。
- `go test -tags=unit -p=2 -timeout=60s ./internal/application/tokenrefresh ./internal/application/scheduler -count=1` 通过。
- OpenAI 授权巡检定向测试通过，包括刷新返回 `refresh_token_reused`、
  `invalid_refresh_token` 的实际交接，以及 429/503 不触发重新登录。
- 仓储 `TestAuthorizationGuardStore*`、`TestOAuth401Cleanup*` 定向单测通过。
- 管理适配器、handler、routes、middleware 中 `AuthorizationGuard|AuthGuard` 定向测试通过。
- 前端相关 9 文件 114 项通过；typecheck 和守护相关 ESLint 通过。
- 全仓 Go 编译检查 `go test -p=2 ./... -run '^$'` 通过；不是全量测试。
- 文档入口、相对链接、Go 版本检查及 `git diff --check` 通过。
- integration tag 编译通过；新增真实数据库保号/CAS 区分测试。
  本轮 Docker Linux 引擎未运行，启动服务权限不足，因此数据库执行未验证。
  已确认没有外部测试数据库配置；未创建临时数据库容器，未连接业务数据库。
- 未执行真实 OAuth、生产迁移或部署；外部 sub-convert 本轮无改动。

## 实现清单

- [x] no2api 外部授权使用单次 `Authorize`，删除能力发现、提交/轮询/取结果协议；
  挑战取消只复用同一入口的原生 `cancel` 动作。
- [x] 配置改为完整 `endpoint_url`，移除只有一个选项的 protocol 字段。
- [x] 本地阶段缩减为 authorize、sync 和终态；移除候选验证队列、远端请求 ID、操作 ID。
- [x] 网络结果未知进入待处理，不通过自动重 POST 猜测执行结果。
- [x] 保留本地导入幂等、活跃任务唯一约束、凭据 CAS、暂停归属和缓存补偿。
- [x] 外部删除五接口、独立请求表和映射，现有 relogin 支持机器 Key。
- [x] 前端移除能力测试面板和旧协议字段，更新设置与任务文案。

## 本轮验证

- [x] authguard 导入、候选校验、恢复、取消、重试和并发单测。
- [x] 单 POST 客户端原生 NDJSON、完整三 Token、错误与目标地址边界测试。
- [x] 管理 handler/routes/middleware 定向回归。
- [x] 临时 PostgreSQL/Redis 中验证精简迁移、长登录租约、CAS、暂停归属和 outbox；18 组测试（含子用例共 44 项）通过。
- [x] 外部机器鉴权、现有 relogin、工作区目标与授权结果定向回归，72 项通过。
- [x] 前端 feature、原账号导入等 8 文件 108 项及独立设置表单 1 项通过，共 9 文件 109 项。
- [x] 前端 typecheck、相关 ESLint 通过。
- [x] `go test -p=2 ./... -run '^$'` 全仓 Go 编译通过，不等同全量测试。
- [x] 文档门禁（Go 1.26.12 容器）与 diff 空白检查通过。

定向后端验证：

```text
go test -p=2 -timeout=60s ./internal/modules/authguard ./internal/infrastructure/externalauth/subconvert
go test -p=2 -timeout=60s ./internal/infrastructure/repository -run '^TestAuthorizationGuardStore' -count=1
go test -p=2 -tags=unit -timeout=60s ./internal/application/tokenrefresh -count=1
go test -p=2 -timeout=60s ./internal/transport/http/handler/admin ./internal/transport/http/server/routes ./internal/transport/http/server/middleware -run 'AuthorizationGuard|External|NDJSON|Authorize|ImportIs|Worker|Candidate|OpenAI' -count=1
```

以上定向测试通过。Grok 刷新分支恢复原结构，原 `account_repo_credentials.go`
恢复为 HEAD 零差异；新增 OpenAI 条件冷却独立放入
`account_repo_openai_refresh_failure.go`，不为其他平台引入通用失败框架。

外部定向验证（主代理独立重跑，72 passed / 0 failed）：

```text
node --test --test-concurrency=1 --test-timeout=60000 test/authorization-machine-relogin.mjs test/studio-compat.mjs test/studio-compat-races.mjs test/job-factory-transaction.mjs test/console-job-commands.mjs test/access-service.mjs
```

外部七个专属文件已确认不存在：五接口应用层、请求存储、PostgreSQL/SQLite
两个请求表迁移、两个旧集成测试及其 fixture。原工作区中其他已经删除的文件
不归属于本次精简，也没有恢复或重复删除。

### 2026-12-22 复审调整

- 周期巡检不再忽略恢复任务交接错误；探测或交接失败记录为
  `inspection_failed`。探测上下文结束后，结果记录最多另用 5 秒，
  失败日志不携带底层错误正文。
- 巡检只领取已绑定账号的登记；失败后的巡检到期时间缩短至一分钟内，
  不推迟本来更早的到期时间，正常结果保留原间隔。
- `sync` 不再展示无效取消按钮；禁用登记明确显示状态且不提供重试、巡检操作。
- 设置读取用单一请求序号隔离旧响应，保存期间不发起新设置读取。
- 删除 `pause_reason` 全链路死字段、未使用的 JWT `client_id` 映射、
  `failed` 状态和 `retry_exhausted` 原因；取消辅助函数改为静态 SQL，
  删除固定参数和无人使用的行数返回值。
- 外部客户端复用已有 URL 规范化，保留 DNS/IP、TLS、重定向及响应上限检查；
  任务历史查询补充登记 ID 和创建时间的复合索引。

本轮实际验证：

- authguard 与外部客户端定向测试通过，新增交接错误、探测上下文结束后的
  结果记录、手动巡检交接失败及 URL 尾斜杠回归。
- 前端模块及原账号导入等 9 文件 114 项通过，其中守护模块 23 项；
  typecheck、相关 ESLint 通过。
- 全仓 Go 编译检查通过；仓储定向单测通过。
- 干净 PostgreSQL/Redis 中 22 组测试（含子用例共 52 项）通过、0 失败。
  新增未绑定登记过滤、跳过已锁定登记、失败到期时间四种边界和历史索引检查。
  日志：`artifacts/authguard-reviewfix-go126-integration-20261222-verified.log`。
- 新增数据库回归首次执行抓到 `$1 + INTERVAL` 被推断为 interval 的错误，
  已显式标注 `$1::timestamptz` 后完整重跑通过。失败证据保留在
  `artifacts/authguard-reviewfix-go126-integration-20261222-final.log`，
  没有用 SQLMock 通过替代真实数据库验证。
- 临时数据库容器已全部删除，无本任务专用网络残留；未执行真实 OAuth、
  生产迁移或部署。原有扩围测试失败记录仍保留如下。

### 临时数据库验证

2026-12-22 主代理接管验证，使用 Go 1.26.12、PostgreSQL 18.1 和 Redis 8.4。
三个容器共享独立的网络命名空间，仅通过 `127.0.0.1` 通信，无宿主端口映射、
无业务持久卷，禁用 Go 模块网络下载；测试前确认没有外部数据库环境配置。
先验证 PostgreSQL TCP 和 Redis PING，再执行：

```text
go test -p=2 -tags=integration -timeout=180s ./internal/infrastructure/repository -run '^Test(AuthorizationGuardIntegration_|OpenAIRefreshFailureConditionalWrites|OpenAIRefreshCooldownPreservesSchedulingPolicy)' -count=1 -v
```

实际结果：18 组测试通过，计入子用例共 44 项通过、0 项失败，退出码 0。
覆盖新迁移、长授权租约、并发领取、凭据 CAS、取消、人工暂停归属、
失败后等待明确重试、原子 outbox 和 OpenAI 条件冷却。
三个临时容器已删除；本任务旧容器及专用网络也经独立复核无残留。

日志位于工作区产物目录：
`artifacts/authguard-slim-go126-integration-20261222-loopback.log`。
此前两次热缓存运行因 Docker 内置 DNS 超时未进入测试，
记录保留在 `authguard-slim-go126-integration-20261221-rerun.log`；
没有通过修改业务代码规避该环境问题。

### 扩围测试失败记录

本机 Windows / Go 1.27.5 额外执行仓储包全部未标签测试时未通过：

- `TestPgDumper*`：测试要求的 `sh` 不在本机 PATH。
- 三项 OpenAI HTTP/2 keepalive 测试：没有取得预期的底层 HTTP/2 transport。
- `TestCodexExperimentalDiagnosticIsRateLimitedAndRedacted`：文件权限断言不匹配。
- `TestCodexExperimentalTLSHandshakeConcurrentConnections1600`：本地连接被拒绝。

未修改这些无关实现，也未通过 baseline 证明全部与本功能无关。
因此不将仓储全包或整仓全量测试描述为通过；临时 Linux 集成结果单独记录。

## 未验证

- 真实 OAuth 账号与外部测试部署联调。
- 真实 Linux IPv6 出口。
- 生产迁移、部署及整仓全量测试。

OpenAI 用量包中 `TestOpenAIUsageBackgroundHandshakeLimitAndNoObserverCap`
此前单独执行等待并发峰值超时；本次不把该包整体描述为全量测试通过。
