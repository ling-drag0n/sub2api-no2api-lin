package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/response"
	"github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type authorizationGuardService interface {
	Settings(context.Context) (authguard.Settings, error)
	SaveSettings(context.Context, authguard.UpdateSettings) (authguard.Settings, error)
	Import(context.Context, int64, authguard.ImportRequest) ([]authguard.ImportResult, error)
	List(context.Context, authguard.ListFilter) (authguard.RegistrationPage, error)
	UpdateRegistration(context.Context, string, authguard.RegistrationUpdate) (authguard.Registration, error)
	Retry(context.Context, string) (authguard.Job, error)
	InspectNow(context.Context, string) error
	Job(context.Context, string) (authguard.Job, error)
	Cancel(context.Context, string) (authguard.Job, error)
}

// AuthorizationGuardHandler exposes durable intent, never login secrets or
// candidate tokens. Authentication and account permissions live on its route.
type AuthorizationGuardHandler struct{ service authorizationGuardService }

func NewAuthorizationGuardHandler(service *authguard.Service) *AuthorizationGuardHandler {
	return &AuthorizationGuardHandler{service: service}
}

func (h *AuthorizationGuardHandler) Settings(c *gin.Context) {
	value, err := h.service.Settings(c.Request.Context())
	guardResponse(c, value, err)
}

func (h *AuthorizationGuardHandler) UpdateSettings(c *gin.Context) {
	var input authguard.UpdateSettings
	if !bindGuardJSON(c, &input, 16<<10) {
		return
	}
	value, err := h.service.SaveSettings(c.Request.Context(), input)
	guardResponse(c, value, err)
}

func (h *AuthorizationGuardHandler) Import(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		guardResponse(c, nil, errors.New("authentication_required"))
		return
	}
	var input authguard.ImportRequest
	if !bindGuardJSON(c, &input, 512<<10) {
		return
	}
	items, err := h.service.Import(c.Request.Context(), subject.UserID, input)
	guardResponse(c, gin.H{"items": items}, err)
}

func (h *AuthorizationGuardHandler) List(c *gin.Context) {
	page, pageSize := response.ParsePaginationWithMax(c, 100)
	var accountIDs []int64
	if raw, ok := c.GetQuery("account_ids"); ok {
		var err error
		accountIDs, err = parseAuthorizationGuardAccountIDs(raw)
		if err != nil {
			guardResponse(c, nil, err)
			return
		}
	}
	value, err := h.service.List(c.Request.Context(), authguard.ListFilter{
		Page: page, PageSize: pageSize, Search: c.Query("search"), AccountIDs: accountIDs,
		Recovery: c.Query("recovery"), Binding: c.Query("binding"), JobStatus: c.Query("job_status"),
		SortBy: c.Query("sort_by"), SortOrder: c.Query("sort_order"),
	})
	guardResponse(c, value, err)
}

func parseAuthorizationGuardAccountIDs(raw string) ([]int64, error) {
	if raw == "" {
		return nil, errors.New("invalid_account_ids")
	}
	parts := strings.Split(raw, ",")
	ids := make([]int64, 0, len(parts))
	seen := make(map[int64]struct{}, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, errors.New("invalid_account_ids")
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid_account_ids")
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		if len(ids) > 100 {
			return nil, errors.New("invalid_account_ids")
		}
	}
	return ids, nil
}

func (h *AuthorizationGuardHandler) UpdateRegistration(c *gin.Context) {
	id, ok := guardID(c)
	if !ok {
		return
	}
	var input authguard.RegistrationUpdate
	if !bindGuardJSON(c, &input, 8<<10) {
		return
	}
	value, err := h.service.UpdateRegistration(c.Request.Context(), id, input)
	guardResponse(c, value, err)
}

func (h *AuthorizationGuardHandler) Retry(c *gin.Context) {
	id, ok := guardID(c)
	if !ok {
		return
	}
	value, err := h.service.Retry(c.Request.Context(), id)
	guardResponse(c, value, err)
}

func (h *AuthorizationGuardHandler) Inspect(c *gin.Context) {
	id, ok := guardID(c)
	if !ok {
		return
	}
	err := h.service.InspectNow(c.Request.Context(), id)
	guardResponse(c, gin.H{"accepted": true}, err)
}

func (h *AuthorizationGuardHandler) Job(c *gin.Context) {
	id, ok := guardID(c)
	if !ok {
		return
	}
	value, err := h.service.Job(c.Request.Context(), id)
	guardResponse(c, value, err)
}

func (h *AuthorizationGuardHandler) Cancel(c *gin.Context) {
	id, ok := guardID(c)
	if !ok {
		return
	}
	value, err := h.service.Cancel(c.Request.Context(), id)
	guardResponse(c, value, err)
}

func guardID(c *gin.Context) (string, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		guardResponse(c, nil, errors.New("invalid_id"))
		return "", false
	}
	return id.String(), true
}

func bindGuardJSON(c *gin.Context, value any, limit int64) bool {
	c.Header("Cache-Control", "no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		guardResponse(c, nil, errors.New("invalid_request"))
		return false
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		guardResponse(c, nil, errors.New("invalid_request"))
		return false
	}
	return true
}

func guardResponse(c *gin.Context, value any, err error) {
	c.Header("Cache-Control", "no-store")
	if err == nil {
		response.Success(c, value)
		return
	}
	status, reason := http.StatusServiceUnavailable, "storage_unavailable"
	switch {
	case errors.Is(err, authguard.ErrConflict), errors.Is(err, authguard.ErrLeaseLost), errors.Is(err, authguard.ErrSuperseded):
		status, reason = http.StatusConflict, "conflict"
	case errors.Is(err, authguard.ErrNotFound):
		status, reason = http.StatusNotFound, "not_found"
	case errors.Is(err, authguard.ErrDisabled):
		status, reason = http.StatusConflict, "service_disabled"
	default:
		switch err.Error() {
		case "authentication_required":
			status, reason = http.StatusUnauthorized, err.Error()
		case "actor_permission_changed":
			status, reason = http.StatusForbidden, err.Error()
		case "invalid_request", "invalid_id", "invalid_settings", "invalid_import", "invalid_search", "invalid_account_ids",
			"invalid_recovery", "invalid_binding", "invalid_job_status",
			"invalid_email", "invalid_password", "invalid_totp_secret", "invalid_inbox_url", "invalid_auth_mode", "invalid_workspace", "invalid_service_key",
			"invalid_account_options", "invalid_account_groups", "account_expired", "workspace_mismatch",
			"unsupported_account", "invalid_oauth_profile", "invalid_authorizer_url", "authorizer_https_required", "service_key_required":
			status, reason = http.StatusBadRequest, err.Error()
		case "service_not_ready", "encryption_unavailable", "service_unavailable", "service_key_invalid", "protocol_mismatch":
			reason = err.Error()
		}
	}
	// Errors are a closed vocabulary. Never expose parsing errors, database
	// messages, external bodies or request values containing credentials.
	c.JSON(status, gin.H{"code": status, "message": reason, "reason": reason})
}
