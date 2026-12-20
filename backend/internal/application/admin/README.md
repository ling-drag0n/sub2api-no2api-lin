# Admin

拥有管理端用户、账号、分组、代理和权限资源范围用例。`admin_account*`、`admin_group*`、`admin_user*`、`admin_proxy*` 与 `proxy_auto_assignment*` 维护对应操作和事务边界，`AdminService` 保留原公共方法集。

`account_emails.go` 通过 `AccountEmailRepository` 批量读取必要候选字段，统一母账号与影子账号回查时的邮箱优先级。`AccountEmailService.Batch` 按首次勾选顺序输出 ID 和单个有效邮箱，不扩展 `AdminService`。

勾选账号的代理均分由 `account_proxy_balance.go` 独立编排。`AccountProxyBalanceService` 限定输入范围，在预览和执行时调用同一个 `domain.PlanProxyBalance`。预览只公开 `targets` 中的节点标识和地址；使用部署内共享、用途隔离的密钥将凭据版本、账号绑定和负载纳入计划校验。执行只接受预览版本，由 `AccountProxyBalanceRepository` 在事务内重读分配依据、校验并落库；不通过普通批量更新或全局自动分配游标。

计费缓存、设置和 composite 路由解析通过本包定义的消费方接口接入。仓储及缓存端口位于 `internal/ports`；Wire 将接口绑定到原有实例。私有实现与测试共同留在本包，不向兼容门面开放可变状态。

`wire.go` 提供 ProviderSet。在 `backend/` 执行 `go test -race -tags=unit ./internal/application/admin/...`。
