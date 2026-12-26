package openai

// QuotaRefreshScheduler 只唤醒后台扫描，实际待查账号由已落库的授权和采样时间决定。
type QuotaRefreshScheduler interface {
	ScheduleQuotaRefresh()
}
