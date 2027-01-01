package gateway

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPWSTurnMetadataMatchesHTTP(t *testing.T) {
	const bodyIDs = `,"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"room\",\"thread_id\":\"thread-a\",\"thread_source\":\"cli\"}"}`
	const headerIDs = `{"session_id":"room","thread_id":"thread-a","sandbox":"untrusted","turn_id":"raw-turn"}`
	for _, tc := range []struct{ name, header, extra string }{
		{"body", "", bodyIDs},
		{"header", headerIDs, ""},
		{"header_ids", headerIDs, `,"client_metadata":{"x-codex-turn-metadata":"{\"turn_id\":\"raw-turn\"}"}`},
		{"body_ids", `{"turn_id":"raw-turn","thread_source":"other"}`, bodyIDs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want [3]string
			for _, path := range []struct{ fingerprint, mode string }{
				{"off", "off"}, {"off", "first_turn"}, {"off", "full_session"},
				{"device", "off"}, {"device", "first_turn"}, {"device", "full_session"},
			} {
				mode := path.mode
				conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_ws", "[]"))
				svc, account, dialer, up := newHTTPWSSessionFlowFixture(t, conn)
				account.Extra[domain.CodexFingerprintModeExtraKey] = path.fingerprint
				account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = mode
				up.Resp = &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_http", "[]") + "\n\n")),
				}
				c, _ := newHTTPWSSessionFlowContext()
				c.Request.Header.Del("session_id")
				c.Request.Header.Set(openaiws.OpenAIWSTurnMetadataHeader, tc.header)
				body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", tc.extra)
				result, err := svc.Forward(t.Context(), c, account, body)
				require.NoError(t, err)
				require.Equal(t, mode != "off", result.OpenAIWSMode)
				require.Equal(t, "http", openAIUsageIngress(result), mode)
				var h http.Header
				var frame []byte
				if mode == "off" {
					h, frame = up.LastReq.Header, up.LastBody
				} else {
					require.Equal(t, "ws", result.UpstreamProtocol)
					h, frame = dialer.headers[0], conn.payloads()[0]
				}
				got := [3]string{h.Get("session-id"), h.Get("thread-id"), gjson.GetBytes(frame, "prompt_cache_key").Str}
				if path.fingerprint == "off" && mode == "off" {
					want = got
					require.NotEmpty(t, want[0])
					require.NotEmpty(t, want[1])
					require.NotEqual(t, "room", want[0])
					require.NotEqual(t, "thread-a", want[1])
				}
				require.Equal(t, want, got, path)
				meta := h.Get(openaiws.OpenAIWSTurnMetadataHeader)
				if mode != "off" {
					meta = gjson.GetBytes(frame, "client_metadata."+openaiws.OpenAIWSTurnMetadataHeader).Str
				}
				require.Equal(t, want[0], gjson.Get(meta, "session_id").Str, mode)
				require.Equal(t, want[1], gjson.Get(meta, "thread_id").Str, mode)
				require.False(t, gjson.Get(meta, "sandbox").Exists())
				require.NotContains(t, meta, "raw-turn")
				if tc.extra == bodyIDs {
					require.Equal(t, "cli", gjson.Get(meta, "thread_source").Str)
				}
			}
		})
	}
}

func TestWSHTTPBridgeUsesSingleSessionProjection(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		t.Run(mode, func(t *testing.T) { testWSHTTPBridgeProjection(t, mode) })
	}
}

func testWSHTTPBridgeProjection(t *testing.T, mode string) {
	c := newHTTPWSSessionIdentityContext()
	SetOpenAIClientTransport(c, OpenAIClientTransportWS)
	svc, account, _, _ := newHTTPWSSessionFlowFixture(t)
	account.Extra[domain.CodexFingerprintModeExtraKey] = mode
	plan := ResolveCodexFingerprintIDsFromRequest(account, c.Request.Header)
	for _, header := range []string{"", `{"thread_id":"initial","session_id":"fallback"}`} {
		c.Request.Header.Set(openaiws.OpenAIWSTurnMetadataHeader, header)
		session := openAIWSIngressSession{ctx: t.Context(), c: c, account: account, service: svc, activeTurnMetadata: header, fingerprintIDs: plan}
		raw := []byte(`{"type":"response.create","model":"gpt-5.1","input":"hello","client_metadata":{"session-id":"room","thread-id":"current"}}`)
		ids := resolveCodexOutboundSessionIDs(c, account, raw, "")
		frame, err := session.parseClientPayload(1, raw)
		require.NoError(t, err)
		body, err := openaiws.PrepareOpenAIWSHTTPBridgeSessionBody(frame.payloadRaw, "")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(body, "client_metadata.thread-id").Exists())
		require.False(t, gjson.GetBytes(body, "client_metadata.session-id").Exists())
		req, err := svc.buildUpstreamRequestOpenAIPassthroughWithFingerprint(t.Context(), c, account, body, "test", plan)
		require.NoError(t, err)
		require.Equal(t, ids.threadID, req.Header.Get("thread-id"))
		require.Equal(t, ids.sessionID, req.Header.Get("session-id"))
		require.Equal(t, ids.threadID, gjson.GetBytes(body, "client_metadata.thread_id").Str)
		require.Equal(t, ids.sessionID, gjson.GetBytes(body, "client_metadata.session_id").Str)
	}
	// 上帧有线程和会话，本帧只覆盖线程；未声明的会话继续继承。
	session := openAIWSIngressSession{ctx: t.Context(), c: c, account: account, service: svc, fingerprintIDs: plan,
		activeTurnMetadata: `{"thread_id":"previous","session_id":"kept"}`}
	frame, err := session.parseClientPayload(2, []byte(`{"type":"response.create","model":"gpt-5.1","input":"hello","client_metadata":{"thread_id":"next"}}`))
	require.NoError(t, err)
	want := resolveCodexOutboundSessionIDs(c, account, []byte(`{"client_metadata":{"thread_id":"next","session_id":"kept"}}`), "")
	require.Equal(t, want.threadID, gjson.GetBytes(frame.payloadRaw, "client_metadata.thread_id").Str)
	require.Equal(t, want.sessionID, gjson.GetBytes(frame.payloadRaw, "client_metadata.session_id").Str)
}

func TestHTTPWSMetadataRetryUsesOriginalIDs(t *testing.T) {
	c, _ := newHTTPWSSessionFlowContext()
	c.Request.Header.Del("session_id")
	account := &domain.Account{ID: 1, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
	const original = `{"session_id":"room","thread_id":"thread","turn_id":"caller"}`
	source := map[string]any{openaiws.OpenAIWSTurnMetadataHeader: original}
	project := func() string {
		payload := map[string]any{"client_metadata": source}
		return projectOpenAIWSClientMetadata(c, account, payload, "", "")
	}
	first := project()
	require.NotEmpty(t, gjson.Get(first, "thread_id").Str)
	require.NotEqual(t, original, first)
	require.Equal(t, first, project())
	require.Equal(t, original, source[openaiws.OpenAIWSTurnMetadataHeader])
}
