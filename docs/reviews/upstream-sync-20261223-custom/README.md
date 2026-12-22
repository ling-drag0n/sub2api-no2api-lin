# 自定义分支合入上游（2026-12-23）

## 冻结范围

- 合并前 `dev-custom`：`05f514a1f827f6a5b60fcf294f45d8ed4b56ba8f`。
- 上游 `upstream/main`：`644674c9922074a4175c5a4a0f9bd4fe7aba712d`。
- 共同祖先：`e7a75ea696d57660a9178c4cc55f88635e4e08ac`。
- 上游侧 47 个提交，涵盖 PR #313—316 的适配、Seedance、第三方视频及认证修复。
- 使用真实 merge 保留父关系，不重放、覆盖或删除自定义提交。
- 合并前备份分支：`backup/dev-custom-before-upstream-20261223`。

## 冲突决策

1. `account_test_service.go` 同时保留质量巡检的错误分类、首输出标记和上游文本探针约束。
   Responses 的失败终态、空输出不再视作手动连接成功；末帧无换行、终态文本和流式文本均保留。
   原测试对上述两种手动成功的旧断言改为失败，巡检断言不减弱。
2. `openai_response_hints.go` 接入占位工具清理和 Codex 根级 `max_tool_calls` 清理；
   缓存断点仍在确定真实出口后由 `normalizeCodexPromptCache` 处理。
   API Key 保留 provider 字段，不改用户字符串、工具参数、嵌套 schema 或 item 的调用上限。
   复核补齐转义键 `parallel_\u0074ool_calls` 的结构化删除回归，避免移空工具后遗留并行标记。
3. 创建账号的 import、测试、README 合并两边职责，保留账密/TOTP 与视频供应商入口。
   超长组件按密码授权字段、提交编排和普通 OAuth 订阅/BPS 字段拆分，不修改维护门禁。
4. 上游迁移 `392_video_balance_hold_reserved_tokens.sql` 保持原名。
   尚未部署的自定义授权守护迁移从 392 顺延到 `393_external_authorization_guard.sql`，SQL 不变。
   历史验收记录保留当时编号，不伪造历史部署状态。
5. 授权守护候选凭据测试单独归入 `candidate_test.go`，只移动测试，不修改业务规则。

## 验证记录

- `pnpm install --frozen-lockfile` 通过，未更新依赖声明或重新生成 lockfile。
- 共享网络、认证、授权守护、媒体工坊、渠道、分组价格、OpenCode 与分页回归：
  58 个文件、500 项通过；日志 `artifacts/merge-upstream-20261223-frontend-shared.log`。
- 独立 PostgreSQL 18.1 / Redis 8.4 执行全部迁移及守护、刷新条件写、视频结算集成回归：
  37 组、含子用例 76 项通过。已清理本轮容器及匿名卷，未连接业务数据库。
  日志 `artifacts/merge-upstream-20261223-integration.jsonl`。
- 固定 Go 1.26.12/Linux：accounts、gateway、tokenrefresh、upstream/refresh、protocol、
  apicompat、全部 HTTP handler 子包均通过；全仓编译检查通过（不等同全量测试）。
  日志 `artifacts/merge-upstream-20261223-linux-{unit,refresh,handler,compile}.log`。
  后续转义键修复及候选测试拆分再次定向通过，见 `merge-upstream-20261223-linux-final.log`。
- Windows Go 1.27.5 的局部业务测试通过；扩围中的 JSON 编码差异和 symlink 权限失败
  均在固定工具链/Linux 复验通过。Windows 网关 120 秒预算不足，Linux 扩为 300 秒后
  180.624 秒通过，没有通过删测试或改断言掩盖环境差异。
- 账号及根级前端扩围初次 949 项通过、2 项门禁失败：创建组件超长及守护页动态翻译。
  守护页改为固定错误翻译，不扩门禁白名单；守护及动态翻译回归 8 文件、55 项通过。
- 修复后的账号、根级门禁、i18n 与授权守护扩围：114 文件、1005 项全部通过；
  日志 `artifacts/merge-upstream-20261223-frontend-final.log`。
  创建组件 1497 行，按原有 1500 行门禁验收，不压行、不删测试或放宽门禁。
- 94 个变更 TS/Vue 文件 ESLint、TypeScript 检查及生产构建通过；
  `artifacts/merge-upstream-20261223-eslint-final.log`、`merge-upstream-20261223-frontend-build.log`。
- 真实组件 + 合成 API 的 Chrome 回归通过：已有登记重试、未登记绑定、queued 不报完成、
  完成事件一次、手动 OAuth、pending 取消、sync 锁定和 390px 移动布局。
  构建时源码已冻结；日志 `artifacts/merge-upstream-20261223-browser.log`，截图在
  `artifacts/authguard-accounts-20261222/`（本轮重新生成）。未使用真实账号或外部授权服务。
- 固定工具链的业务扩围覆盖调度、计费、媒体、管理账号、账号传输、路由及媒体协议；
  日志 `artifacts/merge-upstream-20261223-linux-business.log`。
- 文档、后端布局和服务架构门禁通过。

## 发布边界

用户确认的目标是验证后将 `origin/main` 与 `origin/dev-custom` 同步至同一提交。
只普通、非强制推送 origin，不向 upstream 推送；推送前再次 fetch 并检查祖先关系。
其他工作树的本地分支和未提交文件不作改写。本轮不部署，也不执行真实账号 OAuth。

## 后续 CI 收口与默认并发（2026-12-23）

`50d8e2352` 已推送不代表远端 CI 全绿。复核 GitHub 的
[CI 运行](https://github.com/ling-drag0n/sub2api-no2api-lin/actions/runs/51132917858)
和 [Docker 运行](https://github.com/ling-drag0n/sub2api-no2api-lin/actions/runs/51132919332) 后确认：

- 两个前端分片、后端单测、race 和安全检查通过。
- Go lint 因未检查的类型断言、资源关闭返回值、无效赋值和布尔表达式失败。
  修正源码与测试，不关闭规则；完整扫描同时处理先前每类输出上限隐藏的同类问题。
- 仓储集成中授权守护 fixture 留下两个代理，污染后续代理分配和列表断言。
  在删除 fixture 账号后，按本 fixture 的唯一前缀删除代理，并增加清理后的直接断言。
  不更改代理业务算法、不放宽列表数量断言、不连接或清理业务库。
- shell 作业被 GitHub 标注为 hosted runner 多次未分配；不是脚本测试失败。
  镜像及文档发布因前置 CI 未通过而跳过，不是镜像编译失败。
- 用户追加要求：账号管理原默认 10 的新建及其 OAuth/RT/session/PAT/账密导入改为 20，
  授权守护独立批量导入同为 20。手动指定值、导入文件中的配置与已有账号不改；
  CPA 每凭据并发不是该账号默认值，不作调整。

修复后本地验证：

- Go 1.26.12/Linux + golangci-lint 2.9.0，全量扫描且不截断同类问题：`0 issues`。
  日志 `artifacts/ci-20261223-golangci-lint-final.log`。
- 独立 PostgreSQL 18.1 / Redis 8.4 的整个仓储集成包通过：899 组、含子用例
  2163 项通过，10 项按原测试条件跳过；代理分配、健康迁移、空池及代理列表回归均通过。
  日志 `artifacts/ci-20261223-repository-full-final.jsonl`。本轮容器、网络及匿名卷已清理。
- 首次并行全包验证发生已有规模测试 SQL 语句超时，网关已有取消测试出现瞬态 nil；
  未修改这些测试或放宽业务超时。串行仓储全包复验通过，账号/网关/DTO 定向回归
  `-count=2` 通过，其他已修改包通过；保留失败日志，不把失败覆盖成首次通过。
- 创建表单、模块门禁、授权守护及动态翻译回归共 120 项通过，ESLint、typecheck 通过。
  日志 `artifacts/ci-20261223-frontend-final.log`。

远端 CI 状态需以补丁提交对应的新运行验收，不沿用上一轮定向测试作为完整 CI 证据。
