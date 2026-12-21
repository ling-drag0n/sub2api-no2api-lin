package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestHTTPToolCompatSettingsHandlerDefaultsAndPersists(t *testing.T) {
	h, repo := newPanelSettingHandlerTest()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/http-tool-compat", nil)
	h.GetHTTPToolCompatSettings(c)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"mode":"off"`)
	require.Contains(t, recorder.Body.String(), `"scope":"selected"`)
	require.Contains(t, recorder.Body.String(), `"api_key_ids":[]`)

	recorder = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/http-tool-compat", bytes.NewBufferString(
		`{"mode":"shadow","scope":"selected","api_key_ids":[9,2,9,4]}`,
	))
	c.Request.Header.Set("Content-Type", "application/json")
	h.UpdateHTTPToolCompatSettings(c)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"api_key_ids":[2,4,9]`)

	var persisted map[string]any
	require.NoError(t, json.Unmarshal([]byte(repo.values[domain.SettingKeyHTTPToolCompatSettings]), &persisted))
	require.Equal(t, "shadow", persisted["mode"])
	require.Equal(t, float64(1), persisted["revision"])
}

func TestHTTPToolCompatSettingsHandlerRejectsInvalidPayloads(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"scope":"all","api_key_ids":[]}`,
		`{"mode":"on","scope":"all"}`,
		`{"mode":"on","scope":"selected","scope":"all","api_key_ids":[]}`,
		`{"mode":"on","scope":"all","api_key_ids":[],"unknown":true}`,
		`{"mode":"on","scope":"all","api_key_ids":[]} {}`,
		`{"mode":"on","scope":"all","api_key_ids":["not-an-id"]}`,
		`{"mode":"on","scope":"selected","api_key_ids":[]}`,
		`{"mode":"shadow","scope":"all","api_key_ids":[1]}`,
		`{"mode":"shadow","scope":"selected","api_key_ids":[0]}`,
		`{"mode":null,"scope":"selected","api_key_ids":[]}`,
		`{"mode":"on","scope":"selected","api_key_ids":null}`,
		`{"mode":"","scope":"selected","api_key_ids":[]}`,
	} {
		t.Run(body, func(t *testing.T) {
			h, repo := newPanelSettingHandlerTest()
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/http-tool-compat", bytes.NewBufferString(body))
			c.Request.Header.Set("Content-Type", "application/json")
			h.UpdateHTTPToolCompatSettings(c)
			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.NotContains(t, repo.values, domain.SettingKeyHTTPToolCompatSettings)
		})
	}
}
