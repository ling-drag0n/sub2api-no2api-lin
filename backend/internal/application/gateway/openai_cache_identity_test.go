package gateway

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func forwardChatCacheRequest(t *testing.T, kind, raw, session string, delegated bool) *testutil.HttpUpstreamRecorder {
	t.Helper()
	body := []byte(raw)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	if session != "" {
		c.Request.Header.Set("session_id", session)
	}
	c.Set("api_key", &domain.APIKey{ID: 99})
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + `{"type":"response.completed","response":{"id":"resp_test","status":"completed","output":[],"usage":{"input_tokens":2048,"input_tokens_details":{"cached_tokens":1024}}}}` + "\n\n")),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &domain.Account{
		ID: 2, Platform: domain.PlatformOpenAI, Type: kind,
		Credentials: map[string]any{"api_key": "test", "access_token": "test", "chatgpt_account_id": "account"},
	}
	if kind == "siwc" {
		account.Type = domain.AccountTypeOAuth
		account.Credentials["auth_mode"] = "siwc"
	}
	var hint string
	if !delegated {
		hint = svc.ExtractSessionID(c, body)
	}
	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, hint, "")
	require.NoError(t, err)
	require.Equal(t, 1024, result.Usage.CacheReadInputTokens)
	return upstream
}

func TestChatCacheKeyIndependentOfClientSession(t *testing.T) {
	const plain = `{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}]}`
	const keyed = `{"model":"gpt-5.4","prompt_cache_key":"workspace","messages":[{"role":"user","content":"hello"}]}`
	for _, kind := range []string{domain.AccountTypeAPIKey, domain.AccountTypeOAuth} {
		for _, tc := range []struct{ name, body, header, key, session string }{
			{"both", keyed, "room-a", "workspace", "room-a"},
			{"shared key", keyed, "room-b", "workspace", "room-b"},
			{"only header", plain, "room-a", "room-a", "room-a"},
			{"only key", keyed, "", "workspace", "workspace"},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				for _, delegated := range []bool{false, true} {
					upstream := forwardChatCacheRequest(t, kind, tc.body, tc.header, delegated)
					require.Equal(t, tc.key, gjson.GetBytes(upstream.LastBody, "prompt_cache_key").Str)
					want := gatewayprotocol.InternalGenerateSessionUUID(isolateOpenAISessionID(99, tc.session))
					require.Equal(t, want, upstream.LastReq.Header.Get("session_id"), "delegated=%v", delegated)
				}
			})
		}
	}
}

func TestSIWCChatKeepsExplicitCacheKeyAndScopesExplicitSession(t *testing.T) {
	const plain = `{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}]}`
	const keyed = `{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"prompt_cache_key":"workspace"}`
	forward := func(body, header, want string, delegated bool) string {
		t.Helper()
		up := forwardChatCacheRequest(t, "siwc", body, header, delegated)
		key := gjson.GetBytes(up.LastBody, "prompt_cache_key")
		require.Equal(t, want != "", key.Exists())
		require.Equal(t, want, key.Str)
		session := up.LastReq.Header.Get("session_id")
		require.NotEmpty(t, session)
		return session
	}
	a := forward(keyed, "thread-a", "workspace", false)
	require.Equal(t, a, forward(plain, "thread-a", "", true))
	require.NotEqual(t, a, forward(keyed, "thread-b", "workspace", true))
	require.Equal(t, forward(keyed, "", "workspace", true), forward(plain, "workspace", "", false))
}

func TestChatExplicitEmptyCacheKeyPreventsInjection(t *testing.T) {
	const body = `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"prompt_cache_key":""}`
	for _, kind := range []string{domain.AccountTypeAPIKey, domain.AccountTypeOAuth, "siwc"} {
		for _, session := range []string{"", "conversation"} {
			upstream := forwardChatCacheRequest(t, kind, body, session, false)
			require.Empty(t, gjson.GetBytes(upstream.LastBody, "prompt_cache_key").Str, kind)
		}
	}
}
