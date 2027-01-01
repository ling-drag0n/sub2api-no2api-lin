# Repositories

本包实现 application 层定义的数据库、Redis、缓存和上游数据端口。package 名保持为 `repository`。

[RASP](../../../../docs/RASP.md) 在 `ent.go` 的内置迁移完成后激活主连接池检查。`http_upstream*`、`req_client_pool.go` 和 `backup_pg_dumper.go` 分别在出站和命令执行前使用进程策略。拒绝创建备份时同样释放迁移锁。

## 文件索引

`usage_log_repo_list_performance.go` 聚合账号性能展示数据，`account_performance_cache.go` 只缓存其中的数据库统计。`usage_log_repo_performance_evidence.go` 复用文本样本定义，独立读取巡检和调度的实时均值与样本数。`http_upstream_metrics.go` 在普通和 TLS 上游响应路径旁路记录本机观测。

普通与 TLS 客户端共享 `http_upstream_pool.go` 的空闲最小堆。首次借用时移出，最后一次释放时检查缓存身份并放回，失效出口不能重新入堆。请求入口见 `http_upstream.go`，构造、目标校验、传输和响应体生命周期见 `http_upstream_clients.go`、`_destination.go`、`_transport.go` 和 `_body.go`。

`scheduler_cache*.go` 分离快照发布、候选索引、Lua 脚本、账号编解码和分批写入。`ops_runtime_cache.go` 与 `ops_recent_logs.go` 负责运维租约、报表时间、连接统计和最近 500 条日志的读写。

`usage_billing_video.go` 在冻结记录里保留完整的网关视频任务号。核对 `usage_logs.request_id` 时，64 字符以内直接使用任务号，更长的任务号使用其完整 UTF-8 字节的 SHA-256 小写十六进制值。超长请求路径中的任务号按 `{task_id}` 记录。查询归属、结算和重试始终按冻结记录处理。

`user_group_rate_repo.go` 在资料更新时使用调用者的 Ent 事务，单独更新时自行提交。迁移 388 把用户倍率变更和主次分组的定价变化写入现有鉴权缓存失效事件表。

`gateway_cache_integrity.go` 保存第一方 OAuth integrity 状态的共享读取与 Lua 原子 expected-state CAS。
`account_repo_lenovo_attribution.go` 保存账号归因安装身份、请求租约和结果的凭据/状态 CAS；普通编辑与通用 Extra 补丁保留其当前状态。
`account_repo_location.go` 原子固定账号首次位置偏移；`gateway_cache_location.go` 按固定 TTL 共享按请求生成的坐标和精度。
`account_repo_workspace_revocation.go` 按当前 OpenAI 工作区锁定 OAuth 凭据 owner，原子停用 owner/影子账号并写调度 outbox；返回实际变更的 ID，避免应用层旧列表误伤已切换工作区的账号。
`NewAccountQualityProbeRepository` 共用现有连接池与调度缓存，Wire 分别绑定 `accounts.AccountQualityProbeRepository` 和 `scheduler.QualityProbeHealthRepository`，不扩展通用账号接口。`account_repo_quality_probe.go` 按请求目标条件保存冷却、答题历史、连续计数和自动停调状态；切组锁定账号及 `account_groups` 行，复核分组和优先级，在同一事务保存原绑定、切换分组并写 outbox。调度缓存仅在事务提交后刷新。
`account_quality_queue.go` 用 Redis 有序集合 `account-quality:due` 按账号去重，事务成功提交后才排期；按到期时间有界读取，完成时只确认同一排期，保留在途更新。队列故障不回滚导入，全量巡检兜底。

`account_repo_codex_usage.go` 负责后台额度快照的条件写入。换绑时，账号编辑和凭据轮换共用持证主体判断；与实时写入均按母账号、影子账号的顺序加锁。只清除 `CodexUsageExtraKeys` 列出的额度观测，不清除计费和探针状态。
`account_repo_credentials.go` 的 OAuth 刷新条件冷却按完整凭据、代理及活跃状态做 CAS，并与调度 outbox 同语句提交；不缩短已有冷却。OpenAI 仅作用于凭据 owner，额外在 SQL 中复核全局临时停调开关，避免并发重新授权或关闭策略后被旧刷新结果再次冷却；Grok 保持原有策略。
`account_repo_crud.go` 对普通 SIWC 账号编辑先锁行并重读 grant-owned credentials，保留最新 token、身份、刷新 journal 和版本；新授权和 token 轮换由专用 CAS 入口提交，普通设置编辑不接管凭据所有权。
`account_repo_emails.go` 在单次查询中联接账号及未删除的母账号，只取名称和邮箱候选，不加载整份凭据、代理或分组。
`account_proxy_balance_repo.go` 在只读一致快照中预览局部代理均分，执行按代理、母账号、影子、IPv6 绑定顺序加锁，各类内按 ID 排序。只更新计划实际变更的主账号及其影子，清除出口相关计费/用量快照，同一事务分批写调度 outbox，最后复核全局开关、有效期和候选负载。`account_repo_crud.go` 在创建或更新影子时先锁母账号并继承当前代理，普通编辑不回写未修改的代理。
`proxy_repo.go` 将计费快照失效与调度刷新分开：代理协议、地址、端口、凭据或状态变化时，只清理实际存在的相关计费/用量快照，但对所有未删除的绑定账号（含 OAuth 和影子）发布调度刷新事件。只改名称不触发刷新。
`scheduler_outbox_repo.go` 对局部均分、全局重排和代理身份更新等显式参与的分片批次使用事务级共享锁，轮询在独占锁后的新语句快照中读事件并释放去重键，批次未提交则下轮再读。Redis 发布不持有该锁。此协议不对未参与的普通写入提供提交顺序保证。
`gateway_cache_codex_session.go` 原子创建并续期 Codex 虚拟会话身份，保持 UUIDv7 的首次生成时间和跨实例缓存亲和性。
`gateway_cache_gemini_responses.go` 为 Gemini Responses 提供跨实例历史与 TTL；历史所有权由应用层校验。
`user_repo_usage_sort.go` 在 SQL 分页前按全部匹配用户聚合排序，并用 ID 固定同值次序。
`http_upstream_gzip_request.go` 在既有 transport 外层按显式主机白名单压缩可重放 JSON，跳过签名和已编码请求，复用原连接池。

| 前缀 | 职责 |
| --- | --- |
| `account*`, `user*`, `group*`, `api_key*` | 核心身份和账号持久化 |
| `usage_log*`, `usage_billing*`, `billing_cache*` | 用量、计费队列和账务缓存 |
| `usage_billing_video.go` | 视频冻结的行锁事务，原子提交资金、额度、日志和终态 |
| `scheduler*`, `concurrency*`, `session_limit*`, `rpm_cache*` | 调度与并发状态 |
| `gateway_cache_live_billing.go` | Live 终止时长原子冻结、待结算索引和跨实例恢复 |
| `openai_oauth_gateway_rate_limit_cache.go` | OpenAI OAuth 按账号独立、同账号跨实例共享的请求令牌桶和逻辑请求去重 |
| `ops*`, `audit_log*`, `channel_monitor*` | 运维、审计和监控查询 |
| `admin_notification_*` | 管理员渠道及监控快照、Redis 账号信号与发送状态、推送服务客户端 |
| `model_plaza_health_repo.go` | 按分组和模型聚合网关日志，Redis 保存共享快照 |
| `migrations_plaza_health_indexes.go` | 普通表和已有分区表的模型广场覆盖索引迁移 |
| `ops_repo_latency_metrics.go` | TPS 精确分位数与现有 latency/TTFT 查询融合，供 raw/preagg/snapshot 共用，不新增扫描轮次 |
| `cloudflare_ingress*`, `cloudflare_waf*` | Cloudflare Access Rule/WAF 分片客户端、Redis 共享状态、异步同步、统计缓存与到期回收 |
| `email_cache*` | 注册/通知验证码的原子校验及密码重置链接的哈希和旧值兼容消费 |
| `payment*`, `subscription*`, `promo_code*`, `redeem_code*` | 商业对象持久化 |
| `chat*` | 在线客服会话、消息、素材、快捷回复及分批保留清理 |
| `cluster*` | 逻辑节点、runner 历史、共享任务租约与版本发布状态 |
| `*_oauth_*`, `http_upstream*`, `proxy*` | 外部凭据、代理池均衡/健康状态和网络访问实现 |
| `http_upstream_public.go`, `http_upstream_public_proxy.go` | 用户图片下载与显式标记的有界 HTTPS PUT 上传，逐跳公开 IP 校验和 DNS 固定，保留账号出口；上传不携带账号凭据或跟随重定向，HTTP/HTTPS 代理通过 CONNECT 访问固定 IP，SOCKS 代理接收固定 IP |
| `http_upstream_codex_tls.go` | req/v3 实验传输逐连接创建独立 ClientHello 和 key share，避免重连或并发握手复用 uTLS 的可变状态 |
| `oauth2_provider_store.go` | OAuth2 一次性 authorization code 与 access token 摘要的 Redis 存储 |
| `leader_lock_cache.go` | Redis 后台任务租约，按 owner 比较释放/续租，用于长期额度 WS owner |
| `wire.go` | repository provider 集合 |

`account_repo.go` 只保留仓储结构和构造器；账户持久化分别位于 `account_repo_crud.go`, `account_repo_list.go`, `account_repo_list_filters.go`, `account_repo_list_quota_predicates.go`, `account_repo_list_sort_and_ops.go`, `account_repo_credentials.go`, `account_repo_oauth_401_delete.go`, `account_repo_scheduler_cache.go`, `account_repo_scheduling.go`, `account_repo_extra.go`, `account_repo_probe.go`, `account_repo_mapping.go` 和 `account_repo_quota.go`。新增账户查询或写入应进入对应职责文件，不再回填主文件。

SQL、Ent 和 Redis 细节只能停留在本层。复杂文件按 `query/command/cache/batch/recovery` 拆分，事务边界必须保持在同一公开方法内。

`affiliate_budget_lock.go` 串行化邀请人上限计算与发放；`affiliate_refund.go` 按来源订单和历史实际返利幂等追回。返利发放、解冻、转入和追回统一按 affiliate 行 → ledger 行锁顺序执行；解冻只计尚未追回的部分，内部负 quota 表示欠额，公开可用额度不返回负值。`admin_api_key_usage.go` 仅更新当前密钥的使用时间，避免写回旧权限快照。

审核配置写入与分组删除通过 `group_moderation_scope.go` 约定 group → settings 锁顺序；普通删除直接获取写锁，级联删除保留原事务和写锁。配置写入复核仍存在的分组，删除在同一事务清理 `group_ids`，不改写无效历史 JSON。

API Key 列表排序由 `api_key_repo_sort.go` 定义，在 SQL 分页前按第一绑定分组名称排序，无分组项在两个方向都置后，ID 为稳定次序；有序路由绑定和列表预加载继续由现有 owner 维护。

`usage_billing_account_quota.go` 为日/周额度生成有限 SQL 变体，并对被省略的维度校验数据库当前配置；旧提示自动回退完整语句，阈值跨越仍在同一事务发布 scheduler outbox。

`api_key_auth_bloom_cache.go` 用标准 Redis Lua/位图保存共享 API Key 成员预筛；`api_key_auth_bloom_repo.go` 按主键分页预热，并用 PostgreSQL 事务 advisory lock 协调重建与创建。位图固定约 2 MiB，随机无效凭据不新增 key 或写入位图；准备标记与位图同键、构建代次与租约校验避免缓存丢失后发布不完整快照。

`mcp_oauth*` owns durable management grants, digest credentials, transactional replay revocation and the single joined token-authority read. Migration 252 also revokes grants for old-node user mutations during upgrade/rollback.

`user_repo_email_blacklist.go` 为管理端执行单次有界邮箱探针查询；application 按当前邮箱身份规则复核。
批量禁用在同一事务更新普通用户状态并撤销 MCP 授权，再由 application 触发既有鉴权缓存失效。

分组倍率/RPM 全量同步的清除、删除和 upsert 在 `user_group_rate_repo.go` 同一事务内执行；
重复用户最后一项优先。用量分布的 `actual_cost` 与 `account_cost` 分别代表用户实扣和账号成本，
不会因 account 筛选改写含义。混合版本边界见 [2026-11-16 同步](../../../../docs/UPSTREAM_SYNC_20261116.md)。

`account_repo_auto_reset.go` 按部分索引与 ID 游标查询已启用自动重置的母账号，不加载凭据或 COUNT。普通账号编辑在现有行锁内保留当前自动状态；迁移 387 仅并发新增索引。

`authguard_repo*.go` 持久化外部 Codex OAuth 授权登记、任务租约、配置信任代次和账号恢复 CAS。
登记列表在分页前筛选和排序。任务状态查询与当前页详情优先展示待验证任务，其次是活动任务，最后按创建时间和任务 ID 取最新记录。
登记列表可按最多 100 个 `account_ids` 筛选，COUNT 与返回行共用筛选，未匹配 ID 不回退全量；
不改变普通账号 DTO。原无筛选的分页入口继续用于守护管理页。
登录材料、任务基线及待取消的外部验证句柄只保存应用层密文，不持久化候选凭据；
验证句柄只含原外部地址、私网开关、密钥密文和挑战信息；未清理前在登记行锁下
阻止后续授权入队和领取登录任务（不阻塞 `sync`）。迟到句柄不与新任务争用活跃唯一索引，列表优先展示待清理句柄，
清理后再展示下一项，避免并发替换时丢失旧句柄。
`SaveChallenge` 不复活已取消任务，`ClearChallenge` 按句柄 CAS 清理。
`Complete` 复用
`CreateWithAccountGroups`，在同一事务写入账号、分组、OAuth 凭据、登记状态和任务
`sync` 检查点。[迁移 393](../../../migrations/393_external_authorization_guard.sql) 的账号触发器只为已登记账号推进 `schedule_version`。
重授权换发令牌后，`Complete` 清除旧凭据对应的鉴权错误。只有守护仍持有同一版本的停调权才恢复调度。
人工、质量检测和 SIWC 额度造成的暂停继续生效，独立冷却和质量历史保留。

`account_repo_scheduling.go` 的 `SetModelRateLimitIfLater` 用单条条件 UPDATE 延长模型冷却，供猜测性的 429 兜底使用；显式重置和恢复继续使用原写入方法。无需先读取账号，也不新增迁移。

`grok_voice_owners.go` 负责自定义声音的持久归属和分页元数据。查询范围由用户、API Key、分组和创建账号决定。迁移 395 不复制音频。
