//go:build unit

package gateway

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestForwardAsChatCompletions_CacheAliases(t *testing.T) {
	for _, stream := range []string{"true", "false"} {
		for _, tc := range []struct {
			fields     string
			read       int
			present    bool
			clientRead bool
		}{
			{`"input_tokens_details":{}`, 0, false, false},
			{`"input_tokens_details":{},"prompt_tokens_details":{"cached_tokens":5}`, 5, true, false},
			{`"input_token_details":{"cached_tokens":6}`, 6, true, false},
			{`"input_tokens_details":{"cached_tokens":0},"cached_tokens":5`, 0, true, false},
			{`"cache_read_input_tokens":4`, 4, true, false},
			{`"cache_read_tokens":3`, 3, true, false},
			{`"cached_tokens":2`, 2, true, false},
			{`"prompt_cache_hit_tokens":0`, 0, true, false},
			{`"cache_read_input_tokens":0,"cached_tokens":5`, 5, true, false},
			{`"cached_tokens":"0"`, 0, true, false},
			{`"cached_tokens":"5"`, 5, true, false},
			{`"input_tokens_details":{"cached_tokens":"1.5"}`, 0, false, false},
			{`"input_tokens_details":{"cached_tokens":"5"}`, 5, true, true},
			{`"input_tokens_details":{"cached_tokens":5}`, 5, true, true},
		} {
			t.Run("stream="+stream+"/"+tc.fields, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":` + stream + `}`)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				event := `data: {"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":1,"cache_write_tokens":2,` + tc.fields + `}}}`
				svc, account, upstream := siwcForwardFixture(false)
				delete(account.Credentials, "auth_mode")
				upstream.Resp.Body = io.NopCloser(strings.NewReader(event + "\n\ndata: [DONE]\n\n"))
				result, err := svc.ForwardAsChatCompletions(t.Context(), c, account, body, "", "gpt-5.4")
				require.NoError(t, err)
				require.Equal(t, tc.present, result.Usage.CacheReadInputTokensPresent)
				require.Equal(t, domain.UsageTokens{
					InputTokens: 8 - tc.read, OutputTokens: 1, CacheReadTokens: tc.read, CacheCreationTokens: 2,
				}, result.Usage.BillingUsageTokens())
				if tc.clientRead {
					require.Contains(t, rec.Body.String(), `"cached_tokens":5`)
				} else {
					require.NotContains(t, rec.Body.String(), `"cached_tokens"`)
				}
			})
		}
	}
}

func TestHTTPCacheReadStringBilling(t *testing.T) {
	for _, read := range []int{0, 512} {
		payload := fmt.Sprintf(`{"usage":{"prompt_tokens":1024,"prompt_tokens_details":{"cached_tokens":"%d"}}}`, read)
		chat := ExtractCCStreamUsage(payload)
		require.NotNil(t, chat)
		for _, usage := range []domain.OpenAIUsage{*chat, extractOpenAIEmbeddingsUsage([]byte(payload))} {
			require.True(t, usage.CacheReadInputTokensPresent)
			require.Equal(t, domain.UsageTokens{InputTokens: 1024 - read, CacheReadTokens: read}, usage.BillingUsageTokens())
		}
	}
}

func TestUsageCacheObservation(t *testing.T) {
	snapshot := &domain.CacheObservation{Key: "wire-hash"}
	r := &domain.OpenAIForwardResult{CacheObservation: snapshot}
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
	in := &OpenAIRecordUsageInput{Account: account, Result: r, InboundEndpoint: "/v1/chat/completions"}
	obs := usageCacheObservation(in)
	require.Equal(t, "native_chat", obs.Route)
	require.Equal(t, "absent", obs.State)
	require.Equal(t, "http_http", obs.Transport)
	require.Empty(t, snapshot.Route)
	require.Equal(t, snapshot.Key, obs.Key)
	account.Credentials = map[string]any{"auth_mode": "siwc"}
	in.InboundEndpoint = "/v1/responses"
	r.Usage.CacheReadInputTokensPresent = true
	r.ClientProtocol, r.UpstreamProtocol = "http", "ws"
	obs = usageCacheObservation(in)
	require.Equal(t, "siwc_responses", obs.Route)
	require.Equal(t, "zero", obs.State)
	require.Equal(t, "http_ws", obs.Transport)
	r.ClientProtocol, r.OpenAIWSMode = "ws", true
	r.Usage.CacheReadInputTokens = 128
	obs = usageCacheObservation(in)
	require.Equal(t, "hit", obs.State)
	require.Equal(t, "ws_ws", obs.Transport)
	r.UpstreamProtocol = "http"
	require.Equal(t, "ws_http", usageCacheObservation(in).Transport)
	in.CyberBlocked = true
	require.Nil(t, usageCacheObservation(in))
	in.CyberBlocked = false
	in.InboundEndpoint = "/v1/images/generations"
	require.Nil(t, usageCacheObservation(in))
	in.InboundEndpoint = "/v1/responses"
	account.Type = domain.AccountTypeAPIKey
	require.Nil(t, usageCacheObservation(in))
}
