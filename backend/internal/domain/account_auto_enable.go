// Package protocol provides business logic and domain services for the application.
package domain

import "errors"

var ErrAccountPauseSuperseded = errors.New("account no longer eligible for automatic pause")

const (
	// AccountAutoEnableSourceExtraKey marks a persistent scheduling pause that
	// may be reversed by a narrowly scoped automatic recovery policy.
	AccountAutoEnableSourceExtraKey = "account_auto_enable_source"
	// AccountAutoEnableAtExtraKey stores the upstream-confirmed quota reset Unix time.
	AccountAutoEnableAtExtraKey = "account_auto_enable_at"
	// AccountAutoEnableSourceOpenAIOAuthFailure identifies the OAuth failure circuit.
	AccountAutoEnableSourceOpenAIOAuthFailure = "openai_oauth_failure_circuit"
	// 共享额度由文字探针复测或人工恢复，普通 OAuth 窗口不接管。
	AccountPauseSourceSIWCUsageLimit = "siwc_usage_limit"
	// 旧版无来源的停调也可能来自余额或健康巡检，不能按人工操作处理。
	AccountAutoEnableSourceManual       = "manual"
	AccountAutoEnableSourceQualityProbe = "account_quality"
	AccountAutoEnableSourceInspection   = "account_inspection"
	AccountQualityAnswerStreakExtraKey  = "account_quality_answer_streak"
	AccountQualityPassesExtraKey        = "account_quality_consecutive_passes"
	AccountQualityLastCheckedExtraKey   = "account_quality_last_checked_at"
	AccountQualityHistoryExtraKey       = "account_quality_history"
	AccountQualityPausedAtExtraKey      = "account_quality_paused_at"
	AccountQualityResumedAtExtraKey     = "account_quality_resumed_at"
)

func (a *Account) SIWCUsagePaused() bool {
	return a != nil && !a.Schedulable && a.Extra[AccountAutoEnableSourceExtraKey] == AccountPauseSourceSIWCUsageLimit && a.IsOpenAISIWC()
}

func (a *Account) QualityAutoPaused() bool {
	return a != nil && !a.Schedulable && a.Extra[AccountAutoEnableSourceExtraKey] == AccountAutoEnableSourceQualityProbe
}

func (a *Account) ManuallyPaused() bool {
	return a != nil && !a.Schedulable && a.Extra[AccountAutoEnableSourceExtraKey] == AccountAutoEnableSourceManual
}
