package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/handler"
	adminhandler "github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/handler/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardRoutesRejectMachineCredentials(t *testing.T) {
	gin.SetMode(gin.TestMode)
	paths := []struct{ method, suffix string }{
		{"GET", "/settings"}, {"PUT", "/settings"},
		{"GET", "/registrations"}, {"POST", "/imports"},
		{"PUT", "/registrations/00000000-0000-4000-8000-000000000001"},
		{"POST", "/registrations/00000000-0000-4000-8000-000000000001/retry"},
		{"POST", "/registrations/00000000-0000-4000-8000-000000000001/inspect"},
		{"GET", "/jobs/00000000-0000-4000-8000-000000000001"},
		{"POST", "/jobs/00000000-0000-4000-8000-000000000001/cancel"},
	}
	for _, role := range []string{"admin", "staff"} {
		router := gin.New()
		group := router.Group("/api/v1/admin")
		group.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyUserRole), role)
			c.Set("auth_method", "admin_api_key")
			c.Next()
		})
		registerAuthorizationGuardRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{
			AuthorizationGuard: adminhandler.NewAuthorizationGuardHandler(nil),
		}})
		require.Len(t, router.Routes(), len(paths))
		for _, path := range paths {
			writer := httptest.NewRecorder()
			router.ServeHTTP(writer, httptest.NewRequest(path.method, "/api/v1/admin/accounts/authorization-guard"+path.suffix, nil))
			require.Equal(t, http.StatusForbidden, writer.Code, "%s %s (%s)", path.method, path.suffix, role)
		}
	}
}
