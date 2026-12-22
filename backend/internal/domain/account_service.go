package domain

import (
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
)

// AccountBulkUpdate describes the fields that can be updated in a bulk operation.
// Nil pointers mean "do not change".
type AccountBulkUpdate struct {
	Name                   *string
	ProxyID                *int64
	Concurrency            *int
	Priority               *int
	RateMultiplier         *float64
	LoadFactor             *int
	Status                 *string
	Schedulable            *bool
	ManualPause            bool // 仅管理端明确关闭调度时设置，健康巡检等系统操作不设置。
	InspectionPause        bool // 只接管仍处于 active 且可调度的账号。
	Credentials            map[string]any
	CredentialKeysToDelete []string
	Extra                  map[string]any
	ProbeEnabled           *bool
	ExcelBPSEnabled        *bool
}

var (
	ErrAccountNotFound      = infraerrors.NotFound("ACCOUNT_NOT_FOUND", "account not found")
	ErrAccountNilInput      = infraerrors.BadRequest("ACCOUNT_NIL_INPUT", "account input cannot be nil")
	ErrAccountNotInFallback = infraerrors.BadRequest("ACCOUNT_NOT_IN_FALLBACK", "account is not in proxy fallback state")
)

// AccountBillingSettingsUpdate carries explicit edits to fields shared with the
// billing probe. Nil fields keep the values in the locked row.
type AccountBillingSettingsUpdate struct {
	ProbeEnabled, RateSyncEnabled, GroupSyncEnabled *bool
	RateMultiplier                                  *float64
	ProxyID                                         *int64 // nil 保留锁定行的出口，0 清除，正数替换。
}
