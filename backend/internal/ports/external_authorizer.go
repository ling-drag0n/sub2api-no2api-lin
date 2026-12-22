package ports

import (
	"context"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// OpenAIAuthorizationFailureSink is the narrow failure handoff consumed by
// request, quota and token-refresh paths. Implementations must persist the
// handoff quickly and return without waiting for the external login flow.
//
// The sink deliberately accepts a structured account snapshot and a closed
// reason vocabulary supplied by the caller. It must not receive raw upstream
// response bodies or secrets.
type OpenAIAuthorizationFailureSink interface {
	HandleAuthorizationFailure(context.Context, *domain.Account, string) (bool, error)
}
