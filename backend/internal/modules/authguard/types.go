// Package authguard owns external OAuth authorization jobs. Login execution
// stays in the configured service; this package owns durable intent and account CAS.
package authguard

import (
	"context"
	"errors"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

const SettingKey = "external_authorization_guard_v1"

var (
	ErrConflict   = errors.New("authorization guard state changed")
	ErrNotFound   = errors.New("authorization guard record not found")
	ErrLeaseLost  = errors.New("authorization guard lease lost")
	ErrDisabled   = errors.New("authorization guard is disabled")
	ErrSuperseded = errors.New("authorization guard account changed")
)

// ExternalError 只公开固定原因码；适配器仅对明确可重试的失败设置 Retryable。
// 挑战句柄仅供内部加密保存，外部正文不进入管理接口。
type ExternalError struct {
	Reason    string
	Retryable bool
	Challenge *ExternalChallenge `json:"-"`
}

func (e *ExternalError) Error() string { return Reason(e.Reason) }

// ExternalChallenge is kept only inside the encrypted cancellation handle.
// The UI receives the fixed reason and CanCancel, never the remote session ID.
type ExternalChallenge struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Settings struct {
	Version           int64  `json:"version"`
	Enabled           bool   `json:"enabled"`
	EndpointURL       string `json:"endpoint_url"`
	AllowPrivate      bool   `json:"allow_private"`
	AutoRecover       bool   `json:"auto_recover"`
	InspectionEnabled bool   `json:"inspection_enabled"`
	IntervalMinutes   int    `json:"interval_minutes"`
	Concurrency       int    `json:"concurrency"`
	MaxAttempts       int    `json:"max_attempts"`
	HasKey            bool   `json:"has_key"`
	EncryptionReady   bool   `json:"encryption_ready"`
}

type StoredSettings struct {
	Settings
	KeyCiphertext string `json:"key_ciphertext"`
	TrustVersion  int64  `json:"trust_version"`
}

type UpdateSettings struct {
	Settings
	Key      string `json:"key"`
	ClearKey bool   `json:"clear_key"`
}

type Login struct {
	Email               string `json:"email"`
	Password            string `json:"password"`
	TOTPSecret          string `json:"totp_secret"`
	InboxURL            string `json:"inbox_url,omitempty"`
	AuthMode            string `json:"auth_mode,omitempty"`
	ExpectedWorkspaceID string `json:"expected_workspace_id,omitempty"`
	OAuthProfile        string `json:"oauth_profile,omitempty"`
	// SIWCSession is injected by the no2api OAuth owner after decoding the
	// caller's login payload. It is deliberately excluded from JSON so callers
	// cannot select an arbitrary authorization transaction or callback target.
	SIWCSession *SIWCSession `json:"-"`
}

// LoginMode derives the external login method from the reusable credentials.
func (l Login) LoginMode() string {
	if l.AuthMode != "" {
		return l.AuthMode
	}
	if l.Password == "" && l.InboxURL != "" {
		return "email_otp"
	}
	if l.TOTPSecret != "" {
		return "password_2fa"
	}
	return "password"
}

// AccountDraft deliberately contains no credentials or arbitrary Extra fields.
// Existing account creation policy is applied again before the atomic commit.
type AccountDraft struct {
	Name               string   `json:"name"`
	Notes              *string  `json:"notes,omitempty"`
	ProxyID            *int64   `json:"proxy_id"`
	GroupIDs           []int64  `json:"group_ids"`
	Concurrency        int      `json:"concurrency"`
	Priority           int      `json:"priority"`
	RateMultiplier     *float64 `json:"rate_multiplier,omitempty"`
	ExpiresAt          *int64   `json:"expires_at,omitempty"`
	AutoPauseOnExpired *bool    `json:"auto_pause_on_expired,omitempty"`
	SkipMixedCheck     bool     `json:"skip_mixed_channel_check"`
}

type ImportEntry struct {
	Login
	Name      string `json:"name"`
	AccountID *int64 `json:"account_id,omitempty"`
}

type ImportRequest struct {
	ClientRequestID string        `json:"client_request_id"`
	Entries         []ImportEntry `json:"entries"`
	Options         AccountDraft  `json:"options"`
}

type Registration struct {
	ID                  string       `json:"id"`
	AccountID           *int64       `json:"account_id"`
	Email               string       `json:"email"`
	Name                string       `json:"name"`
	Enabled             bool         `json:"enabled"`
	AutoRecover         bool         `json:"auto_recover"`
	Revision            int64        `json:"revision"`
	CreatorID           int64        `json:"-"`
	ClientItemID        string       `json:"-"`
	ClientAccountID     *int64       `json:"-"`
	LoginCiphertext     string       `json:"-"`
	Draft               AccountDraft `json:"-"`
	ExpectedWorkspaceID string       `json:"expected_workspace_id,omitempty"`
	ScheduleVersion     int64        `json:"-"`
	PauseVersion        *int64       `json:"-"`
	LastCheckedAt       *time.Time   `json:"last_checked_at,omitempty"`
	NextInspectionAt    time.Time    `json:"-"`
	LastReason          string       `json:"last_reason,omitempty"`
	LastJob             *Job         `json:"last_job,omitempty"`
	CreatedAt           time.Time    `json:"created_at"`
	UpdatedAt           time.Time    `json:"updated_at"`
}

// All secret-bearing fields are omitted from management projections, even if a
// caller accidentally serializes this internal object instead of a view DTO.
type Job struct {
	ID                  string     `json:"id"`
	RegistrationID      string     `json:"registration_id"`
	AccountID           *int64     `json:"account_id"`
	Kind                string     `json:"kind"`
	Trigger             string     `json:"trigger"`
	Status              string     `json:"status"`
	Stage               string     `json:"stage"`
	Reason              string     `json:"reason,omitempty"`
	ConfigVersion       int64      `json:"-"`
	SecretVersion       int64      `json:"-"`
	Attempt             int        `json:"attempt"`
	BaselineCiphertext  string     `json:"-"`
	ChallengeCiphertext string     `json:"-"`
	CanCancel           bool       `json:"can_cancel"`
	LeaseToken          string     `json:"-"`
	LeaseUntil          *time.Time `json:"-"`
	NextRunAt           time.Time  `json:"next_run_at"`
	Deadline            time.Time  `json:"-"`
	Resumed             bool       `json:"resumed"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

func (j Job) Active() bool {
	return j.Status == "queued" || j.Status == "running" || j.Status == "retry_wait"
}

type RegistrationUpdate struct {
	Revision    int64   `json:"revision"`
	Enabled     *bool   `json:"enabled,omitempty"`
	AutoRecover *bool   `json:"auto_recover,omitempty"`
	Password    *string `json:"password,omitempty"`
	TOTPSecret  *string `json:"totp_secret,omitempty"`
	InboxURL    *string `json:"inbox_url,omitempty"`
}

type ListFilter struct {
	Page, PageSize int
	Search         string
	AccountIDs     []int64
	Recovery       string
	Binding        string
	JobStatus      string
	SortBy         string
	SortOrder      string
}

type RegistrationPage struct {
	Items    []Registration `json:"items"`
	Total    int64          `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
}

type ImportResult struct {
	Index        int           `json:"index"`
	Registration *Registration `json:"registration,omitempty"`
	Job          *Job          `json:"job,omitempty"`
	Reason       string        `json:"reason,omitempty"`
}

type CommitPlan struct {
	Expected *domain.Account
	Account  *domain.Account
	Groups   []domain.AccountGroup
}

type CommitResult struct {
	AccountID int64
	Resumed   bool
}

// Store methods commit intent before network I/O. Job writes must compare the
// lease token and both configuration and registration versions.
type Store interface {
	LoadSettings(context.Context) (StoredSettings, error)
	SaveSettings(context.Context, int64, StoredSettings) (StoredSettings, error)
	CreateRegistration(context.Context, Registration, Job) (Registration, Job, error)
	GetRegistration(context.Context, string) (Registration, error)
	GetRegistrationByAccount(context.Context, int64) (Registration, error)
	ListRegistrations(context.Context, ListFilter) (RegistrationPage, error)
	UpdateRegistration(context.Context, Registration, int64) (Registration, error)
	Queue(context.Context, Job) (Job, error)
	GetJob(context.Context, string) (Job, error)
	Cancel(context.Context, string) (Job, error)
	Claim(context.Context, string, time.Time) (Job, Registration, error)
	// 保存重试或终态时匹配原阶段，避免迟到的授权结果覆盖已提交的同步任务。
	SaveJob(ctx context.Context, job Job, expectedStage string) error
	SaveChallenge(context.Context, Job) (Job, error)
	ClearChallenge(context.Context, string, string) (Job, error)
	Complete(context.Context, Job, CommitPlan) (CommitResult, error)
	CaptureFailure(context.Context, *domain.Account, string, Job) (bool, error)
	// ClaimInspection 预留下次检查时间，返回预留前的快照供失败退避使用。
	ClaimInspection(context.Context, time.Time, time.Time) (Registration, error)
	RecordInspection(context.Context, Registration, time.Time, time.Time, string) error
}

type ExternalResult struct {
	Credentials  map[string]any `json:"credentials"`
	OAuthProfile string         `json:"oauth_profile,omitempty"`
	SessionID    string         `json:"session_id,omitempty"`
	CallbackURL  string         `json:"callback_url,omitempty"`
}

// Authorizer uses the external service's existing start/cancel actions.
// Browser/session execution stays external; local jobs own account updates.
type Authorizer interface {
	Authorize(context.Context, StoredSettings, string, Login) (ExternalResult, error)
	Cancel(context.Context, StoredSettings, string, string) error
}

type Accounts interface {
	Get(context.Context, int64) (*domain.Account, error)
	PrepareCreate(context.Context, int64, AccountDraft, map[string]any) (*domain.Account, []domain.AccountGroup, error)
	AuthorizeActor(context.Context, int64) error
	ValidateDraft(context.Context, int64, AccountDraft) error
	Inspect(context.Context, *domain.Account) (*domain.Account, string, time.Duration, error)
	AfterCommit(context.Context, *domain.Account) error
}
