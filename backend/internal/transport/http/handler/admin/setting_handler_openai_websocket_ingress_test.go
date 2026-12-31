package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWebSocketIngressAdminHandlerValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &panelSettingHandlerRepo{}
	handler := &SettingHandler{settingService: appsettings.NewSettingService(repo, nil)}
	router := gin.New()
	router.GET("/settings", handler.GetOpenAIWebSocketIngress)
	router.PUT("/settings", handler.UpdateOpenAIWebSocketIngress)
	request := func(method, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		return recorder
	}
	for _, mode := range []string{"auto", "enabled", "disabled"} {
		require.Equal(t, http.StatusOK, request(http.MethodPut, `{"mode":"`+mode+`"}`).Code)
		get := request(http.MethodGet, "")
		require.Equal(t, http.StatusOK, get.Code)
		data := gjson.GetBytes(get.Body.Bytes(), "data")
		require.Equal(t, mode, data.Get("mode").Str)
		put := request(http.MethodPut, data.Raw)
		require.Equal(t, http.StatusOK, put.Code, mode)
		require.JSONEq(t, data.Raw, gjson.GetBytes(put.Body.Bytes(), "data").Raw)
	}
	require.Equal(t, http.StatusOK, request(http.MethodPut, `{"enabled":false}`).Code)
	for _, body := range []string{`{"unknown":true}`, `{"mode":"enabled","enabled":false}`, `{"mode":"auto","enabled":false}`, `{"mode":"disabled","enabled":true}`, `{"enabled":null}`, `{"mode":false}`, `{"mode":"enabled"} {}`} {
		require.Equal(t, http.StatusBadRequest, request(http.MethodPut, body).Code, body)
	}
}
