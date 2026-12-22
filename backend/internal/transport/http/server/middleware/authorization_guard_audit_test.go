package middleware

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardSecretBodiesAreOmitted(t *testing.T) {
	for _, route := range []string{
		"POST /api/v1/admin/accounts/authorization-guard/imports",
		"PUT /api/v1/admin/accounts/authorization-guard/settings",
		"PUT /api/v1/admin/accounts/authorization-guard/registrations/:id",
	} {
		require.Contains(t, auditBodyOmittedRoutes, route)
	}
}
