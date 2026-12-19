// Package protocol provides business logic and domain services for the application.
package domain

const (
	// AccountAutoEnableSourceExtraKey marks a persistent scheduling pause that
	// may be reversed by a narrowly scoped automatic recovery policy.
	AccountAutoEnableSourceExtraKey = "account_auto_enable_source"
	// AccountAutoEnableAtExtraKey stores the upstream-confirmed quota reset Unix time.
	AccountAutoEnableAtExtraKey = "account_auto_enable_at"
	// AccountAutoEnableSourceOpenAIOAuthFailure identifies the OAuth failure circuit.
	AccountAutoEnableSourceOpenAIOAuthFailure = "openai_oauth_failure_circuit"
	// 质量探针只恢复自己暂停的账号，不使用额度熔断的定时恢复时间。
	AccountAutoEnableSourceQualityProbe = "account_quality"
	AccountQualityAnswerStreakExtraKey  = "account_quality_answer_streak"
	AccountQualityHistoryExtraKey       = "account_quality_history"
)

func (a *Account) QualityAutoPaused() bool {
	return a != nil && !a.Schedulable && a.Extra[AccountAutoEnableSourceExtraKey] == AccountAutoEnableSourceQualityProbe
}
