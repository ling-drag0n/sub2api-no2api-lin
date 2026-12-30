//go:build unit

package gateway

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCResponsesCacheSession(t *testing.T) {
	const first = `{"model":"gpt-5.4","input":[{"role":"user","content":"first"}]}`
	const next = `{"model":"gpt-5.4","input":[{"role":"user","content":"first"},{"role":"assistant","content":"answer"},{"role":"user","content":"next"}],"stream":true}`
	const other = `{"model":"gpt-5.4","input":[{"role":"user","content":"other"}]}`
	const keyed = `{"model":"gpt-5.4","prompt_cache_key":"shared","input":"first"}`
	const shared = `{"model":"gpt-5.4","prompt_cache_key":"shared","input":"other"}`
	for _, passthrough := range []bool{false, true} {
		send := func(raw string, keyID, accountID int64, headers ...string) http.Header {
			t.Helper()
			svc, account, upstream := siwcForwardFixture(passthrough)
			account.ID = accountID
			c := responsesAffinityContext(keyID)
			for i := 0; i < len(headers); i += 2 {
				c.Request.Header.Add(headers[i], headers[i+1])
			}
			before := c.Request.Header.Clone()
			body := []byte(raw)
			hash, _ := svc.GenerateResponsesSessionHashForRequest(c, nil, body)
			defer svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, hash)
			_, err := svc.Forward(c.Request.Context(), c, account, body)
			require.NoError(t, err)
			require.Len(t, upstream.Requests, 1)
			require.Equal(t, before, c.Request.Header)
			require.Equal(t, gjson.Get(raw, "prompt_cache_key").Raw, gjson.GetBytes(upstream.LastBody, "prompt_cache_key").Raw)
			return upstream.LastReq.Header
		}
		a, b := send(first, 1, 10), send(next, 1, 10)
		session := a.Get("session_id")
		require.NoError(t, uuid.Validate(session))
		require.Equal(t, session, b.Get("session_id"))
		require.NotEqual(t, a.Get("X-Client-Request-Id"), b.Get("X-Client-Request-Id"))
		require.NotEqual(t, session, send(first, 2, 10).Get("session_id"))
		require.NotEqual(t, session, send(first, 1, 11).Get("session_id"))
		require.NotEqual(t, session, send(other, 1, 10).Get("session_id"))
		keyedSession := send(keyed, 1, 10).Get("session_id")
		require.NotEmpty(t, keyedSession)
		require.NotEqual(t, keyedSession, send(shared, 1, 10).Get("session_id"))
		require.NotEqual(t, session, keyedSession)
		require.Empty(t, send(`{"model":"gpt-5.4","prompt_cache_key":"shared","input":[]}`, 1, 10).Get("session_id"))
		alias := send(keyed, 1, 10, "conversation_id", "thread-a").Get("session_id")
		require.NotEmpty(t, alias)
		require.Equal(t, alias, send(other, 1, 10, "X-Session-ID", "thread-a").Get("session_id"))
		require.NotEqual(t, alias, send(keyed, 1, 10, "conversation_id", "thread-b").Get("session_id"))
		thread := send(first, 1, 10, "thread-id", "room-a").Get("session_id")
		require.NotEmpty(t, thread)
		require.Equal(t, thread, send(`{"model":"gpt-5.4","client_metadata":{"thread_id":"room-a","turn_id":"2"},"input":"other"}`, 1, 10).Get("session_id"))
		require.NotEqual(t, thread, send(first, 1, 10, "thread-id", "room-b").Get("session_id"))
		explicit := send(first, 1, 10, "session-id", "client").Get("session_id")
		require.NotEmpty(t, explicit)
		require.Equal(t, explicit, send(other, 1, 10, "session_id", "client", "conversation_id", "ignored").Get("session_id"))
		require.Empty(t, send(first, 1, 10, "conversation_id", "one", "conversation_id", "two").Get("session_id"))
		require.Empty(t, send(first, 1, 10, "conversation_id", "one", "X-Session-Id", "two").Get("session_id"))
		require.Empty(t, send(first, 1, 10, "session-id", "a", "session_id", "b").Get("session_id"))
		require.Empty(t, send(first, 1, 10, "session-id", "has space").Get("session_id"))
		require.Empty(t, send(first, 1, 10, "session-id", " ").Get("session_id"))
		require.Empty(t, send(first, 1, 10, "session-id", "", "X-Session-ID", "alias").Get("session_id"))
		require.Empty(t, send(first, 0, 10).Get("session_id"))
		require.Empty(t, send(`{"model":"gpt-5.4","input":[{"role":"developer","content":"policy"}]}`, 1, 10).Get("session_id"))
		meta := send(`{"model":"gpt-5.4","metadata":{"session_id":"abc"},"input":"first"}`, 1, 10).Get("session_id")
		require.NotEmpty(t, meta)
		require.Equal(t, meta, send(`{"model":"gpt-5.4","metadata":{"session_id":"abc"},"input":"next"}`, 1, 10).Get("session_id"))
		require.Equal(t, meta, send(`{"model":"gpt-5.4","metadata":{"session_id":"abc"},"prompt_cache_key":"shared","input":"other"}`, 1, 10).Get("session_id"))
	}
}
