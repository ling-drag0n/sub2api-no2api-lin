package routes

import (
	"github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/handler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	"github.com/gin-gonic/gin"
)

func registerAuthorizationGuardRoutes(admin *gin.RouterGroup, h *handler.Handlers) {
	if h == nil || h.Admin == nil || h.Admin.AuthorizationGuard == nil {
		return
	}
	guard := admin.Group("/accounts/authorization-guard", middleware.AdminSessionOnly())
	guard.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	endpoints := h.Admin.AuthorizationGuard
	guard.GET("/settings", endpoints.Settings)
	guard.PUT("/settings", endpoints.UpdateSettings)
	guard.GET("/registrations", endpoints.List)
	guard.POST("/imports", endpoints.Import)
	guard.PUT("/registrations/:id", endpoints.UpdateRegistration)
	guard.POST("/registrations/:id/retry", endpoints.Retry)
	guard.POST("/registrations/:id/inspect", endpoints.Inspect)
	guard.GET("/jobs/:id", endpoints.Job)
	guard.POST("/jobs/:id/cancel", endpoints.Cancel)
}
