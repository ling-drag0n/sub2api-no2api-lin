package gateway

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 使用真实 Responses 选号入口和出站编码，只有网络两端由 fixture 代替。
func forwardSIWCAnonymous(t *testing.T, svc *OpenAIGatewayService, account *domain.Account, key int64, body []byte) *domain.OpenAIForwardResult {
	t.Helper()
	c, _ := newHTTPWSSessionFlowContext()
	c.Request.Header.Del("session_id")
	c.Set("api_key", &domain.APIKey{ID: key, UserID: 19})
	hash, _ := svc.GenerateResponsesSessionHashForRequest(c, nil, body)
	defer svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, hash)
	result, err := svc.Forward(c.Request.Context(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	return result
}

func TestSIWCHTTPWSImplicitAffinityRequiresExtendedHistory(t *testing.T) {
	for _, extra := range []string{`,"instructions":"stable"`, `,"prompt_cache_key":"shared"`, `,"metadata":{"session_id":"meta"}`} {
		t.Run(extra, func(t *testing.T) {
			const answer = `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"first answer"}]}`
			conn := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_first", "[]"),
				httpWSSessionFlowCompleted("resp_retry", "["+answer+"]"),
				httpWSSessionFlowCompleted("resp_next", "[]"),
				httpWSSessionFlowCompleted("resp_changed", "[]"),
			)
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
			account.Credentials["auth_mode"] = "siwc"
			history := httpWSSessionFlowUserOne + "," + answer + "," + httpWSSessionFlowUserTwo
			for _, input := range []string{httpWSSessionFlowUserOne, httpWSSessionFlowUserOne, history, strings.Replace(history, "first answer", "edited", 1)} {
				result := forwardSIWCAnonymous(t, svc, account, 12, httpWSSessionFlowRequest("["+input+"]", extra))
				require.True(t, result.OpenAIWSMode)
				require.Equal(t, 4, result.Usage.InputTokens)
			}
			require.Empty(t, upstream.Requests)
			require.Equal(t, 1, dialer.callCount())
			require.NotEmpty(t, dialer.headers[0].Get("session_id"))
			require.Empty(t, dialer.headers[0].Get("chatgpt-account-id"))
			frames := conn.payloads()
			require.Len(t, frames, 4)
			for _, frame := range frames {
				require.Equal(t, "response.create", gjson.GetBytes(frame, "type").Str)
				require.Equal(t, gjson.False, gjson.GetBytes(frame, "store").Type)
				require.False(t, gjson.GetBytes(frame, "stream").Exists())
				require.False(t, gjson.GetBytes(frame, "client_metadata").Exists())
				require.Equal(t, gjson.Get("{"+extra[1:]+"}", "prompt_cache_key").Str, gjson.GetBytes(frame, "prompt_cache_key").Str)
			}
			require.False(t, gjson.GetBytes(frames[1], "previous_response_id").Exists())
			require.Equal(t, "resp_retry", gjson.GetBytes(frames[2], "previous_response_id").Str)
			require.JSONEq(t, "["+httpWSSessionFlowUserTwo+"]", gjson.GetBytes(frames[2], "input").Raw)
			require.False(t, gjson.GetBytes(frames[3], "previous_response_id").Exists())
			require.Equal(t, int64(3), gjson.GetBytes(frames[3], "input.#").Int())
		})
	}
}

func TestSIWCHTTPWSSameSessionAcrossTransports(t *testing.T) {
	const user = `{"type":"message","role":"user","content":"question"}`
	const developer = `{"type":"message","role":"developer","content":"policy"},`
	const tools = `,"tools":[{"type":"function","name":"lookup"}]`
	for _, tc := range []struct{ name, mode, input, extra string }{
		{"first_turn", domain.OpenAIHTTPWSSessionModeFirstTurn, user, `,"instructions":"policy","prompt_cache_key":"chosen"`},
		{"instructions", domain.OpenAIHTTPWSSessionModeFullSession, user, `,"instructions":"policy"`},
		{"key_and_tools", domain.OpenAIHTTPWSSessionModeFullSession, developer + user, `,"prompt_cache_key":"chosen"` + tools},
		{"tools_only", domain.OpenAIHTTPWSSessionModeFullSession, user, tools},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_ws", "[]"))
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
			account.Credentials["auth_mode"] = "siwc"
			body := httpWSSessionFlowRequest("["+tc.input+"]", tc.extra)
			account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = domain.OpenAIHTTPWSSessionModeOff
			upstream.Resp = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_http", "[]") + "\n\n")),
			}
			require.False(t, forwardSIWCAnonymous(t, svc, account, 7, body).OpenAIWSMode)
			httpSession := upstream.LastReq.Header.Get("session_id")
			require.NotEmpty(t, httpSession)
			account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = tc.mode
			require.True(t, forwardSIWCAnonymous(t, svc, account, 7, body).OpenAIWSMode)
			require.Len(t, dialer.headers, 1)
			require.Equal(t, httpSession, dialer.headers[0].Get("session_id"))
			frame := conn.payloads()[0]
			require.JSONEq(t, gjson.GetBytes(upstream.LastBody, "input").Raw, gjson.GetBytes(frame, "input").Raw)
			for _, sent := range [][]byte{upstream.LastBody, frame} {
				require.Equal(t, gjson.GetBytes(body, "prompt_cache_key").Raw, gjson.GetBytes(sent, "prompt_cache_key").Raw)
			}
		})
	}
}

func TestSIWCHTTPWSIsolatesConversationsWithSharedPrefix(t *testing.T) {
	for _, mode := range []string{domain.OpenAIHTTPWSSessionModeFullSession, domain.OpenAIHTTPWSSessionModeFirstTurn} {
		t.Run(mode, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_a", "[]"))
			other := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_b", "[]"))
			foreign := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_c", "[]"))
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn, other, foreign)
			account.Credentials["auth_mode"] = "siwc"
			account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = mode
			extra := `,"instructions":"shared template"`
			if mode == domain.OpenAIHTTPWSSessionModeFirstTurn {
				extra += `,"prompt_cache_key":"shared"`
			}
			for i, key := range []int64{1, 1, 2} {
				user := []string{httpWSSessionFlowUserOne, httpWSSessionFlowUserTwo, httpWSSessionFlowUserTwo}[i]
				require.True(t, forwardSIWCAnonymous(t, svc, account, key, httpWSSessionFlowRequest("["+user+"]", extra)).OpenAIWSMode)
			}
			require.Empty(t, upstream.Requests)
			require.Equal(t, 3, dialer.callCount())
			a, b, c := dialer.headers[0], dialer.headers[1], dialer.headers[2]
			require.NotEmpty(t, a.Get("session_id"))
			require.NotEqual(t, a.Get("session_id"), b.Get("session_id"))
			require.NotEqual(t, b.Get("session_id"), c.Get("session_id"))
			require.NotEqual(t, a.Get("X-Client-Request-Id"), b.Get("X-Client-Request-Id"))
			require.False(t, gjson.GetBytes(other.payloads()[0], "previous_response_id").Exists())
		})
	}
}

func TestSIWCHTTPWSExplicitParentRequiresOriginalLease(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_owned", "[]"), httpWSSessionFlowCompleted("resp_next", "[]"))
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
	account.Credentials["auth_mode"] = "siwc"
	account.Credentials["siwc_subject"] = "owner"
	svc.accountRepo = stubOpenAIAccountRepo{accounts: []domain.Account{*account}}
	key := &domain.APIKey{ID: 21, UserID: 8}
	c, _ := newHTTPWSSessionFlowContext()
	c.Set("api_key", key)
	_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	require.NoError(t, err)
	_, foreign := svc.PrepareHTTPWSSessionContinuation(t.Context(), &domain.APIKey{ID: key.ID + 1, UserID: key.UserID}, "resp_owned")
	require.False(t, foreign)
	next := func(id string, caller *domain.APIKey) error {
		ctx, ok := svc.PrepareHTTPWSSessionContinuation(t.Context(), caller, id)
		require.True(t, ok)
		c, _ := newHTTPWSSessionFlowContext()
		c.Request.Header.Del("session_id")
		c.Set("api_key", caller)
		body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"`+id+`"`)
		_, err := svc.Forward(ctx, c, account, body)
		return err
	}
	require.NoError(t, next("resp_owned", key))
	require.Equal(t, "resp_owned", gjson.GetBytes(conn.payloads()[1], "previous_response_id").Str)
	require.Error(t, next("resp_owned", key), "stale checkpoint")
	connID, ok := svc.getOpenAIWSStateStore().GetResponseConn("resp_next")
	require.True(t, ok)
	svc.openaiWSPool.EvictConn(account.ID, connID)
	require.Error(t, next("resp_next", key), "lost socket")
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.payloads(), 2)
	require.Empty(t, upstream.Requests)
	account.Credentials["siwc_subject"] = "replacement"
	_, ok = svc.PrepareHTTPWSSessionContinuation(t.Context(), key, "resp_next")
	require.False(t, ok)
}

func TestSIWCResponsesAffinityWithSharedCacheKey(t *testing.T) {
	derive := func(raw string, key int64) string {
		c := newHTTPWSSessionIdentityContext()
		c.Set("api_key", &domain.APIKey{ID: key})
		return siwcResponsesAffinity(c, []byte(raw))
	}
	const first = `{"model":"model-a","prompt_cache_key":"shared","instructions":"policy","tools":[{"type":"function","name":"cost"}],"input":"question A"}`
	want := derive(first, 7)
	require.NotEmpty(t, want)
	require.Equal(t, want, derive(strings.Replace(first, `"question A"`, `{"role":"user","content":"question A"}`, 1), 7))
	const history = `[{"role":"user","content":"question A"},{"role":"assistant","content":"answer"},{"role":"user","content":"next"}]`
	require.Equal(t, want, derive(strings.Replace(first, `"question A"`, history, 1), 7))
	for _, part := range []string{"question A", "policy", "shared", "cost", "model-a"} {
		changed := derive(strings.Replace(first, part, "changed", 1), 7)
		require.NotEmpty(t, changed)
		require.NotEqual(t, want, changed, part)
	}
	require.NotEqual(t, want, derive(first, 8))
	require.Empty(t, derive(`{"model":"m","prompt_cache_key":"shared","instructions":"policy","input":[]}`, 7))
}

func TestSIWCHTTPWSLostSoftBindingNeverBorrowsAnotherKeysHandshake(t *testing.T) {
	first := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_a", "["+httpWSSessionFlowAnswerOne+"]"))
	other := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_b", "[]"))
	fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_c", "[]"))
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, other, fresh)
	account.Credentials["auth_mode"] = "siwc"
	const extra = `,"prompt_cache_key":"shared"`
	for _, key := range []int64{7, 8} {
		forwardSIWCAnonymous(t, svc, account, key, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", extra))
	}
	history := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
	result := forwardSIWCAnonymous(t, svc, account, 7, httpWSSessionFlowRequest(history, extra))
	require.True(t, result.OpenAIWSMode)
	require.Equal(t, 3, dialer.callCount())
	require.Equal(t, dialer.headers[0].Get("session_id"), dialer.headers[2].Get("session_id"))
	require.NotEqual(t, dialer.headers[1].Get("session_id"), dialer.headers[2].Get("session_id"))
	require.Empty(t, upstream.Requests)
	require.Len(t, other.payloads(), 1)
	frame := fresh.payloads()[0]
	require.JSONEq(t, history, gjson.GetBytes(frame, "input").Raw)
	require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
}

func TestSIWCHTTPWSHandshakeFallbackPreservesHTTPContract(t *testing.T) {
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t)
	account.Credentials["auth_mode"] = "siwc"
	svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	dialer.results = []accelerationDialResult{{status: http.StatusUpgradeRequired, err: errors.New("upgrade required")}}
	body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"instructions":"tpl","tools":[{"type":"function","name":"lookup"}]`)
	for range 2 {
		upstream.Resp = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_fallback", "[]") + "\n\n")),
		}
		require.False(t, forwardSIWCAnonymous(t, svc, account, 6, body).OpenAIWSMode)
		require.Equal(t, 1, dialer.callCount())
		require.NotEmpty(t, dialer.headers[0].Get("session_id"))
		require.Equal(t, dialer.headers[0].Get("session_id"), upstream.LastReq.Header.Get("session_id"))
		require.Equal(t, "additional_tools", gjson.GetBytes(upstream.LastBody, "input.0.type").Str)
		require.Equal(t, gjson.True, gjson.GetBytes(upstream.LastBody, "stream").Type)
		require.Equal(t, gjson.False, gjson.GetBytes(upstream.LastBody, "store").Type)
		require.False(t, gjson.GetBytes(upstream.LastBody, "previous_response_id").Exists())
	}
}

func TestSIWCHTTPWSDisabledKeepsHTTPPlan(t *testing.T) {
	svc, account, _, _ := newHTTPWSSessionFlowFixture(t)
	account.Credentials["auth_mode"] = "siwc"
	body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"instructions":"tpl","tools":[{"type":"function","name":"lookup"}]`)
	plan := func(mode string) (string, string) {
		t.Helper()
		account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = mode
		c, _ := newHTTPWSSessionFlowContext()
		c.Request.Header.Del("session_id")
		c.Set("api_key", &domain.APIKey{ID: 6, UserID: 19})
		_, route, err := svc.prepareOpenAIResponsesRoute(t.Context(), c, account, body)
		require.NoError(t, err)
		require.Equal(t, domain.OpenAIUpstreamTransportHTTPSSE, route.wsDecision.Transport)
		return stagedSIWCHTTPPlan(c, account).cacheSession, gjson.GetBytes(route.body, "input").Raw
	}
	cache, input := plan(domain.OpenAIHTTPWSSessionModeOff)
	require.NotEmpty(t, cache)
	require.Equal(t, "additional_tools", gjson.Get(input, "0.type").Str)
	require.Equal(t, "message", gjson.Get(input, "1.type").Str)
	for _, disable := range []string{"global", "forced", "passthrough"} {
		svc.cfg.Gateway.OpenAIWS.Enabled = disable != "global"
		svc.cfg.Gateway.OpenAIWS.ForceHTTP = disable == "forced"
		account.Extra["openai_passthrough"] = disable == "passthrough"
		gotCache, gotInput := plan(domain.OpenAIHTTPWSSessionModeFullSession)
		require.Equal(t, cache, gotCache, disable)
		require.JSONEq(t, input, gotInput, disable)
	}
}

func TestSIWCHTTPWSLostConnectionPreservesSiblingCheckpoint(t *testing.T) {
	first := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_a", "[]"))
	sibling := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_b", "[]"), httpWSSessionFlowCompleted("resp_b2", "[]"))
	fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_a2", "[]"))
	svc, account, dialer, _ := newHTTPWSSessionFlowFixture(t, first, sibling, fresh)
	account.Credentials["auth_mode"] = "siwc"
	account.Concurrency = 2
	svc.cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
	svc.cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
	const extra = `,"instructions":"shared template"`
	for _, user := range []string{httpWSSessionFlowUserOne, httpWSSessionFlowUserTwo} {
		forwardSIWCAnonymous(t, svc, account, 7, httpWSSessionFlowRequest("["+user+"]", extra))
	}
	id, ok := svc.getOpenAIWSStateStore().GetResponseConn("resp_a")
	require.True(t, ok)
	svc.openaiWSPool.EvictConn(account.ID, id)
	forwardSIWCAnonymous(t, svc, account, 7, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+","+httpWSSessionFlowUserThree+"]", extra))
	require.Equal(t, 3, dialer.callCount())
	require.Len(t, sibling.payloads(), 1)
	forwardSIWCAnonymous(t, svc, account, 7, httpWSSessionFlowRequest("["+httpWSSessionFlowUserThree+"]", `,"previous_response_id":"resp_b"`))
	require.Len(t, sibling.payloads(), 2)
	require.Equal(t, "resp_b", gjson.GetBytes(sibling.payloads()[1], "previous_response_id").Str)
}

func TestSIWCHTTPWSRejectionReplayUsesClientParent(t *testing.T) {
	const rejected = `{"type":"error","status":400,"error":{"code":"subscription_sharing_unsupported_capability"}}`
	for _, parent := range []string{"automatic", "explicit"} {
		t.Run(parent, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_first", "["+httpWSSessionFlowAnswerOne+"]"), rejected)
			svc, account, _, upstream := newHTTPWSSessionFlowFixture(t, conn)
			account.Credentials["auth_mode"] = "siwc"
			_, _, err := forwardSIWCHTTPWSToolTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
			require.NoError(t, err)
			body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+","+httpWSSessionFlowAnswerOne+","+httpWSSessionFlowUserTwo+"]", "")
			if parent == "explicit" {
				body = httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_first"`)
			}
			_, reply, err := forwardSIWCHTTPWSToolTurn(t, svc, account, body)
			require.Error(t, err)
			require.Empty(t, upstream.Requests)
			frames := conn.payloads()
			require.Len(t, frames, 2)
			require.Equal(t, "resp_first", gjson.GetBytes(frames[1], "previous_response_id").Str)
			var failover *domain.UpstreamFailoverError
			require.Equal(t, parent == "automatic", errors.As(err, &failover))
			require.Equal(t, parent == "automatic", reply == "")
		})
	}
}

func TestSIWCHTTPWSRejectionsAreNotTransportFallback(t *testing.T) {
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t)
	account.Credentials["auth_mode"] = "siwc"
	svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	dialer.results = []accelerationDialResult{{status: http.StatusForbidden, err: errors.New("forbidden"),
		body: []byte(`{"error":{"code":"subscription_sharing_user_not_eligible"}}`)}}
	c, recorder := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.Contains(t, recorder.Body.String(), openAISIWCPermissionCode)
	require.Empty(t, upstream.Requests)
	require.Equal(t, 1, dialer.callCount())
}
