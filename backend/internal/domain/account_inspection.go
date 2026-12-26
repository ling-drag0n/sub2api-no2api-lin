package domain

const (
	AccountInspectionPausedAtExtraKey  = "account_inspection_paused_at"
	AccountInspectionResumedAtExtraKey = "account_inspection_resumed_at"
)

func (a *Account) InspectionAutoPaused() bool {
	return a != nil && !a.Schedulable && a.Extra[AccountAutoEnableSourceExtraKey] == AccountAutoEnableSourceInspection
}
