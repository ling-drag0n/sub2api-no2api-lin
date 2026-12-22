package ports

import (
	"context"
	"errors"
)

// ErrOAuthAccountManagedByAuthorizationGuard means that OAuth 401 cleanup
// intentionally skipped a registered account. The scheduler must continue
// with the normal 401 refresh/cooldown path instead of treating this as a
// stale credential race.
var ErrOAuthAccountManagedByAuthorizationGuard = errors.New("oauth account managed by authorization guard")

type Oauth401AccountDeletionRepository interface {
	DeleteOAuthAccountIfCredentialsUnchanged(context.Context, int64, map[string]any) ([]int64, bool, error)
}
