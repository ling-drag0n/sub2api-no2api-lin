package ports

import "context"

// SIWCRegistrationStore provides an atomic create-if-absent operation for
// server-owned SIWC registration records.
type SIWCRegistrationStore interface {
	EnsureSIWCRegistrationValue(ctx context.Context, key, candidate string) (string, error)
}

// SIWCHostIdentity provides the stable host identity used by SIWC.
type SIWCHostIdentity interface {
	HostID(context.Context) (string, error)
}
