package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newHTTPWSSessionIdentityContext() *gin.Context {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	return c
}

func TestHTTPWSSessionIdentityUsesExplicitSessionAndThreadNamespaces(t *testing.T) {
	c := newHTTPWSSessionIdentityContext()
	c.Request.Header.Set("session_id", "same-session")
	session := httpWSSessionIdentity(c, []byte(`{"prompt_cache_key":"cache-a"}`))
	require.NotEmpty(t, session)
	require.Equal(t, session, httpWSSessionIdentity(c, []byte(`{"prompt_cache_key":"cache-b"}`)))

	c.Request.Header.Set("thread-id", "thread-a")
	threadA := httpWSSessionIdentity(c, []byte(`{"prompt_cache_key":"cache-a"}`))
	c.Request.Header.Set("thread-id", "thread-b")
	threadB := httpWSSessionIdentity(c, []byte(`{"prompt_cache_key":"cache-a"}`))
	require.NotEqual(t, session, threadA)
	require.NotEqual(t, threadA, threadB)
}

func TestHTTPWSSessionIdentityDoesNotUsePromptCacheOnly(t *testing.T) {
	c := newHTTPWSSessionIdentityContext()
	require.Empty(t, httpWSSessionIdentity(c, []byte(`{"prompt_cache_key":"cache-only"}`)))
}

func TestHTTPWSSessionIdentitySeparatesTurnMetadataLanes(t *testing.T) {
	c := newHTTPWSSessionIdentityContext()
	c.Request.Header.Set("x-codex-turn-metadata", `{"thread_id":"thread-a","request_kind":"turn"}`)
	turn := httpWSSessionIdentity(c, []byte(`{"prompt_cache_key":"cache"}`))
	c.Request.Header.Set("x-codex-turn-metadata", `{"thread_id":"thread-a","request_kind":"memory"}`)
	memory := httpWSSessionIdentity(c, []byte(`{"prompt_cache_key":"cache"}`))
	require.NotEmpty(t, turn)
	require.NotEmpty(t, memory)
	require.NotEqual(t, turn, memory)
}

func TestHTTPWSSessionExplicitParentOwnership(t *testing.T) {
	for _, lost := range []bool{false, true} {
		first := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_owned", "[]"), httpWSSessionFlowCompleted("resp_next", "[]"), httpWSSessionFlowCompleted("resp_branch", "[]"))
		fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_new_socket", "[]"))
		svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, first, fresh)
		svc.accountRepo = stubOpenAIAccountRepo{accounts: []domain.Account{*account}}
		group, otherGroup := int64(3), int64(4)
		key := &domain.APIKey{ID: 21, UserID: 8, GroupID: &group}
		c, _ := newHTTPWSSessionFlowContext()
		c.Set("api_key", key)
		_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
		require.NoError(t, err)
		for _, foreign := range []*domain.APIKey{
			{ID: 22, UserID: 9, GroupID: &group},
			{ID: 22, UserID: 8, GroupID: &otherGroup},
			{ID: 22, GroupID: &group},
		} {
			_, allowed := svc.PrepareHTTPWSSessionContinuation(t.Context(), foreign, "resp_owned")
			require.False(t, allowed)
		}
		next := &domain.APIKey{ID: 22, UserID: 8, GroupID: &group}
		_, allowed := svc.PrepareHTTPWSSessionContinuation(t.Context(), next, "resp_unknown")
		require.False(t, allowed)
		ctx, allowed := svc.PrepareHTTPWSSessionContinuation(t.Context(), next, "resp_owned")
		require.True(t, allowed)
		connID, ok := svc.getOpenAIWSStateStore().GetResponseConn("resp_owned")
		require.True(t, ok)
		if lost {
			svc.openaiWSPool.EvictConn(account.ID, connID)
		}
		body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_owned"`)
		c, _ = newHTTPWSSessionFlowContext()
		c.Set("api_key", next)
		_, err = svc.Forward(ctx, c, account, body)
		require.NoError(t, err)
		require.Empty(t, httpUpstream.Requests)
		if lost {
			require.Equal(t, 2, dialer.callCount())
			require.Equal(t, "resp_owned", gjson.GetBytes(fresh.payloads()[0], "previous_response_id").Str)
		} else {
			c, _ = newHTTPWSSessionFlowContext()
			c.Set("api_key", next)
			_, err = svc.Forward(ctx, c, account, body)
			require.NoError(t, err)
			require.Equal(t, 1, dialer.callCount())
			require.Equal(t, "resp_owned", gjson.GetBytes(first.payloads()[2], "previous_response_id").Str)
		}
		account.Credentials["chatgpt_account_id"] = "replacement"
		_, allowed = svc.PrepareHTTPWSSessionContinuation(t.Context(), next, "resp_owned")
		require.False(t, allowed)
		c, _ = newHTTPWSSessionFlowContext()
		c.Set("api_key", next)
		dials := dialer.callCount()
		_, err = svc.Forward(ctx, c, account, body)
		require.Error(t, err)
		require.Equal(t, dials, dialer.callCount(), "a grant cannot outlive a credential rebind")
	}
}

func TestHTTPWSSessionDifferentThreadOrTaskSendsFullInput(t *testing.T) {
	for _, second := range []string{`{"thread_id":"b"}`, `{"thread_id":"a","request_kind":"memory"}`} {
		one := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_first", "["+httpWSSessionFlowAnswerOne+"]"))
		two := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_second", "[]"))
		svc, account, dialer, _ := newHTTPWSSessionFlowFixture(t, one, two)
		full := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
		for i, metadata := range []string{`{"thread_id":"a"}`, second} {
			c, _ := newHTTPWSSessionFlowContext()
			c.Request.Header.Set("x-codex-turn-metadata", metadata)
			input := "[" + httpWSSessionFlowUserOne + "]"
			if i == 1 {
				input = full
			}
			_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest(input, ""))
			require.NoError(t, err)
		}
		require.Equal(t, 2, dialer.callCount())
		require.JSONEq(t, full, gjson.GetBytes(two.payloads()[0], "input").Raw)
		require.False(t, gjson.GetBytes(two.payloads()[0], "previous_response_id").Exists())
	}
}
