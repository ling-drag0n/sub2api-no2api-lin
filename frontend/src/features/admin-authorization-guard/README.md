# Admin Authorization Guard

`/admin/account-authorization-guard` 管理 OpenAI / Codex OAuth 的外部授权服务、
账密 + TOTP 导入、授权登记、失败重试和定时巡检。

## 代码入口

- `data/datasources/authorizationGuardQueries.ts`：外部授权守护设置、登记和任务接口。
- `authorizationGuardImport.ts`：多格式导入归一化和请求合同，输出规范登录字段。
- `authorizationGuardAccounts.ts`：账号管理使用的公开组件、账号支持判断与批量登记查询入口。
- `presentation/widgets/AuthorizationGuardAccountPanel.vue`：已有登记重试、未登记绑定、取消与完成状态。
- `presentation/widgets/AuthorizationGuardAccountBadge.vue`：账号列表的守护状态和授权入口，不自行请求接口。
- `presentation/composables/useAuthorizationGuardWorkspace.ts`：设置、登记、任务轮询和操作状态。
- `presentation/pages/AuthorizationGuardPage.vue`：设置、导入和登记任务页面。
- 登记列表默认按固定登记时间倒序，以登记 ID 打破相同时间的并列；任务推进、巡检和重试不会改变默认顺序，新登记在首屏。可按邮箱、登记名称或账号 ID 搜索，用 `#123` 精确匹配，保留任务状态、自动恢复、绑定筛选和显式字段排序。任务和最近巡检分列，轮询保留查询和页码；轮询失败保留上次列表。成功导入后回到默认首屏，避免旧筛选遮住新登记。
- `presentation/widgets/AuthorizationGuardImportPanel.vue`：单条/批量账密 + TOTP 导入。
- `presentation/widgets/AuthorizationGuardSettingsPanel.vue`：外部服务地址、密钥和巡检设置。

## 行为边界

- no2api 只保存加密后的账密登记和 OAuth 凭据，不执行网页登录。
- 导入支持 `----`、Tab、`|`、`::`、CSV/TSV、JSON/JSONL 及带字段标签的文本；
  邮箱、密码、TOTP 和 HTTP(S) 邮箱取件链接按内容识别。TOTP 可使用 `otpauth://totp`。
  账号绑定、新建和批量导入共用解析入口，密码保留空格；部分失败时只保留失败条目为 JSONL。
- 请求只传规范 `email/password/totp_secret/inbox_url/auth_mode`。有密码时走密码登录，
  同时有 TOTP 时走密码 + TOTP；无密码且有邮箱取件链接时走邮箱验证码登录。
  JSON 的字符串 `account_id` 按 sub-convert 语义作为预期工作区，绑定本地账号仍由界面单独指定。
  邮箱取件链接与密码同属加密登录资料，列表和编辑弹窗不回显；六位临时验证码不能作为长期密钥。
- 外部服务负责 OAuth 登录，no2api 负责持久任务、凭据版本校验、账号暂停归属和缓存同步。
- 401 或刷新令牌永久失败时，已登记账号保留并暂停调度；恢复失败保留登记，等待重试或人工处理。
- 新账号在外部授权成功后复用普通账号创建流程；已有账号恢复时必须匹配原账号凭据、代理和出口。外部授权结果不再经过独立的本地业务 Probe 阶段。
- 账密/TOTP 批量导入的新账号默认并发为 20；明确传入的并发继续优先，已有账号重新授权不改其并发。
- 新账号的账密/TOTP 导入可选择 Codex OAuth（默认）或 SIWC；绑定已有账号时隐藏协议选择，不提交 `oauth_profile`，由后端按已保存的账号凭据确定协议，避免默认 Codex 覆盖 SIWC 意图。
- 导入未填写名称时，由后端按每行邮箱生成 `邮箱-OpenAI OAuth`；手填名称继续优先。
  已有账号重新授权不改名称、代理、并发、分组、倍率或过期设置，仅更新凭据及必要的恢复状态。
- 任务阶段只有 `authorize → sync → done`；`sync` 是凭据已写入后的缓存/调度同步检查点，不提供取消操作。
- `can_cancel` 是后端投影字段，决定任务是否还能向外部服务发起取消；它不等同于活跃任务。授权阶段的活动任务、需要验证码的 `action_required` 占位，以及 `external_cancel_pending` 都可取消，`sync` 永远不可取消。
- 验证码挑战只展示具体原因并允许取消，不提供验证码输入或专用处理页；取消确认前不显示重试。取消返回 `external_cancel_pending` 时仍可再次请求取消，远端确认后为 `cancelled` 且不可再取消。登记已禁用时仍可清理远端待取消任务，但不提供重试或巡检。
- 完成结果按后端 `resumed` 与原始原因展示：恢复调度、保持原暂停，或仅显示凭据已更新，不把所有成功都描述为恢复。
- 页面有活跃任务时每 2 秒刷新，空闲时每 15 秒发现后台新任务；页面隐藏或打开对话框时跳过刷新，离开页面清理轮询。巡检结果与历史授权结果分别展示。
- 页面不提供本地账号诊断、人工 OAuth 入口或旧的全局删除策略展示。
- 设置、列表、导入和操作错误使用固定翻译入口，不将后端错误拼接成翻译 key。
- 账号管理只消费公开入口，不导入本 feature 私有 presentation。批量查询按最多 100 个
  `account_ids` 分组，空 ID 不请求；已有账号的提交只携带绑定 ID 与原工作区，不修改代理、并发或分组。
- 账号面板仅对正在观察的任务成功后发出 `completed`，排队只发出 `changed`。
  登记读取失败不当成未登记；换号、卸载后忽略旧响应，输入变化后不复用旧导入请求 ID。

## 验证入口

在 `frontend/` 执行：

```sh
pnpm exec vitest run src/features/admin-authorization-guard
pnpm run typecheck
```
