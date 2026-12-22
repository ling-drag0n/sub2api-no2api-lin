package ports

import (
	"context"
	"time"
)

// OpenAIOAuthErrorRepository is shared by quota checks and background refresh.
// A stale failure must not disable an account after an administrator updated it.
type OpenAIOAuthErrorRepository interface {
	SetOpenAIOAuthErrorIfCredentialsUnchanged(ctx context.Context, id int64, expectedCredentials map[string]any, expectedProxyID *int64, message string) (bool, error)
}

// OpenAIOAuthRefreshCooldownRepository extends a temporary scheduling pause
// only for the unchanged owner of the failed refresh attempt.
type OpenAIOAuthRefreshCooldownRepository interface {
	SetOpenAIOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx context.Context, id int64, expectedCredentials map[string]any, expectedProxyID *int64, until time.Time, reason string) (bool, error)
}

// GrokOAuthRefreshMutationRepository protects background refresh failure
// mutations with the exact credential document used by the upstream attempt.
// This contract is intentionally Grok-only; existing provider behavior remains
// unchanged.
type GrokOAuthRefreshMutationRepository interface {
	SetGrokOAuthRefreshErrorIfCredentialsUnchanged(ctx context.Context, id int64, expectedCredentials map[string]any, expectedProxyID *int64, errorMsg string) (bool, error)
	SetGrokOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx context.Context, id int64, expectedCredentials map[string]any, expectedProxyID *int64, until time.Time, reason string) (bool, error)
}
