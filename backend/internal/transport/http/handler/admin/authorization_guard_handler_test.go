package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type guardHandlerFixture struct {
	authorizationGuardService
	importFn   func(context.Context, int64, authguard.ImportRequest) ([]authguard.ImportResult, error)
	settingsFn func(context.Context) (authguard.Settings, error)
	listFn     func(context.Context, authguard.ListFilter) (authguard.RegistrationPage, error)
}

func (f guardHandlerFixture) Import(ctx context.Context, id int64, input authguard.ImportRequest) ([]authguard.ImportResult, error) {
	return f.importFn(ctx, id, input)
}

func (f guardHandlerFixture) Settings(ctx context.Context) (authguard.Settings, error) {
	return f.settingsFn(ctx)
}

func (f guardHandlerFixture) List(ctx context.Context, filter authguard.ListFilter) (authguard.RegistrationPage, error) {
	return f.listFn(ctx, filter)
}

func TestAuthorizationGuardHandlerImport(t *testing.T) {
	gin.SetMode(gin.TestMode)
	calls := 0
	handler := &AuthorizationGuardHandler{service: guardHandlerFixture{importFn: func(_ context.Context, actor int64, input authguard.ImportRequest) ([]authguard.ImportResult, error) {
		calls++
		require.EqualValues(t, 77, actor)
		require.Equal(t, " secret ", input.Entries[0].Password)
		if input.Entries[0].InboxURL != "" {
			require.Equal(t, "https://mail.example.test/?token=mail-secret-canary", input.Entries[0].InboxURL)
			require.Equal(t, "password", input.Entries[0].AuthMode)
		}
		return []authguard.ImportResult{{Index: 0, Reason: "invalid_totp_secret"}}, nil
	}}}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 77})
	})
	router.POST("/imports", handler.Import)
	for _, test := range []struct {
		name, body string
		status     int
	}{
		{"normal", `{"client_request_id":"a","entries":[{"email":"fixture@example.com","password":" secret ","totp_secret":"SECRET"}],"options":{}}`, 200},
		{"inbox", `{"client_request_id":"b","entries":[{"email":"fixture@example.com","password":" secret ","auth_mode":"password","inbox_url":"https://mail.example.test/?token=mail-secret-canary"}],"options":{}}`, 200},
		{"malformed", `{"password":"secret-canary",`, 400},
		{"unknown fields", `{"password":"secret-canary"}`, 400},
		{"trailing object", `{} {}`, 400},
		{"oversized", `{"client_request_id":"` + strings.Repeat("a", 512<<10) + `"}`, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			writer := httptest.NewRecorder()
			router.ServeHTTP(writer, httptest.NewRequest(http.MethodPost, "/imports", strings.NewReader(test.body)))
			require.Equal(t, test.status, writer.Code)
			require.Equal(t, "no-store", writer.Header().Get("Cache-Control"))
			require.NotContains(t, writer.Body.String(), "secret-canary")
		})
	}
	require.Equal(t, 2, calls)
}

func TestAuthorizationGuardHandlerErrorProjection(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
		reason string
	}{
		{authguard.ErrConflict, 409, "conflict"},
		{authguard.ErrNotFound, 404, "not_found"},
		{authguard.ErrDisabled, 409, "service_disabled"},
		{errors.New("service_key_required"), 400, "service_key_required"},
		{errors.New("invalid_oauth_profile"), 400, "invalid_oauth_profile"},
		{errors.New("invalid_inbox_url"), 400, "invalid_inbox_url"},
		{errors.New("invalid_auth_mode"), 400, "invalid_auth_mode"},
		{errors.New("actor_permission_changed"), 403, "actor_permission_changed"},
		{errors.New("database error containing secret-canary"), 503, "storage_unavailable"},
	} {
		writer := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(writer)
		guardResponse(context, nil, test.err)
		require.Equal(t, test.status, writer.Code)
		require.Contains(t, writer.Body.String(), test.reason)
		require.NotContains(t, writer.Body.String(), "secret-canary")
	}
}

func TestAuthorizationGuardHandlerSettings(t *testing.T) {
	calls := 0
	handler := &AuthorizationGuardHandler{service: guardHandlerFixture{settingsFn: func(context.Context) (authguard.Settings, error) {
		calls++
		return authguard.Settings{HasKey: true}, nil
	}}}
	writer := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(writer)
	context.Request = httptest.NewRequest(http.MethodGet, "/settings", nil)
	handler.Settings(context)
	require.Equal(t, 200, writer.Code)
	require.Equal(t, 1, calls)
}

func TestAuthorizationGuardHandlerInvalidIDNeverCallsService(t *testing.T) {
	handler := &AuthorizationGuardHandler{}
	writer := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(writer)
	context.Params = gin.Params{{Key: "id", Value: "secret-canary"}}
	handler.Retry(context)
	require.Equal(t, 400, writer.Code)
	require.NotContains(t, writer.Body.String(), "secret-canary")
}

func TestAuthorizationGuardHandlerListParsesAccountIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var got authguard.ListFilter
	handler := &AuthorizationGuardHandler{service: guardHandlerFixture{listFn: func(_ context.Context, filter authguard.ListFilter) (authguard.RegistrationPage, error) {
		got = filter
		return authguard.RegistrationPage{}, nil
	}}}
	router := gin.New()
	router.GET("/registrations", handler.List)
	writer := httptest.NewRecorder()
	router.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/registrations?account_ids=1,%202,1&page=3&page_size=10", nil))
	require.Equal(t, http.StatusOK, writer.Code)
	require.Equal(t, []int64{1, 2}, got.AccountIDs)
	require.Equal(t, 3, got.Page)
	require.Equal(t, 10, got.PageSize)
}

func TestAuthorizationGuardHandlerListPassesAllFilters(t *testing.T) {
	var got authguard.ListFilter
	handler := &AuthorizationGuardHandler{service: guardHandlerFixture{listFn: func(_ context.Context, filter authguard.ListFilter) (authguard.RegistrationPage, error) {
		got = filter
		return authguard.RegistrationPage{}, nil
	}}}
	router := gin.New()
	router.GET("/registrations", handler.List)
	writer := httptest.NewRecorder()
	router.ServeHTTP(writer, httptest.NewRequest(http.MethodGet,
		"/registrations?search=%23%2042&account_ids=7%2C8&recovery=on&binding=bound&job_status=queued&sort_by=last_checked_at&sort_order=asc&page=2&page_size=25",
		nil))
	require.Equal(t, http.StatusOK, writer.Code)
	require.Equal(t, "# 42", got.Search)
	require.Equal(t, []int64{7, 8}, got.AccountIDs)
	require.Equal(t, "on", got.Recovery)
	require.Equal(t, "bound", got.Binding)
	require.Equal(t, "queued", got.JobStatus)
	require.Equal(t, "last_checked_at", got.SortBy)
	require.Equal(t, "asc", got.SortOrder)
	require.Equal(t, 2, got.Page)
	require.Equal(t, 25, got.PageSize)
}

func TestAuthorizationGuardHandlerListWithoutAccountIDsKeepsDefaultQuery(t *testing.T) {
	var got authguard.ListFilter
	handler := &AuthorizationGuardHandler{service: guardHandlerFixture{listFn: func(_ context.Context, filter authguard.ListFilter) (authguard.RegistrationPage, error) {
		got = filter
		return authguard.RegistrationPage{}, nil
	}}}
	router := gin.New()
	router.GET("/registrations", handler.List)
	writer := httptest.NewRecorder()
	router.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/registrations", nil))
	require.Equal(t, http.StatusOK, writer.Code)
	require.Nil(t, got.AccountIDs)
}

func TestAuthorizationGuardHandlerListRejectsInvalidAccountIDs(t *testing.T) {
	called := false
	handler := &AuthorizationGuardHandler{service: guardHandlerFixture{listFn: func(context.Context, authguard.ListFilter) (authguard.RegistrationPage, error) {
		called = true
		return authguard.RegistrationPage{}, nil
	}}}
	router := gin.New()
	router.GET("/registrations", handler.List)
	for _, raw := range []string{"", "1,,2", "0", "abc"} {
		writer := httptest.NewRecorder()
		router.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/registrations?account_ids="+raw, nil))
		require.Equal(t, http.StatusBadRequest, writer.Code)
		require.Contains(t, writer.Body.String(), `"reason":"invalid_account_ids"`)
	}
	require.False(t, called)
}
