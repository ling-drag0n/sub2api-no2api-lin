//go:build unit

package handler

import (
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/routing"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/stretchr/testify/require"
)

func TestGatewayChatSessionHash(t *testing.T) {
	h := newCompositePoolMessagesHarness(t, nil)
	const later = `{"model":"my-model","messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"continue"}]}`
	first := poolChatCompletionsBody()
	hash := func(body, header, resolved string, keyID int64, platforms ...string) string {
		t.Helper()
		c, _ := h.newRequest(t, "/v1/chat/completions", body, platforms...)
		if resolved != "" {
			c.Request = c.Request.WithContext(routing.WithResolvedTargetPlatform(c.Request.Context(), resolved))
		}
		c.Request.Header.Set("session-id", header)
		apiKey := gatewayprotocol.GetAPIKeyFromContext(c)
		apiKey.ID = keyID
		parsed, err := gatewayprotocol.ParseGatewayRequestValidated(gatewayprotocol.NewRequestBodyRef([]byte(body)), "chat_completions")
		require.NoError(t, err)
		parsed.SessionContext = &gatewayprotocol.SessionContext{APIKeyID: keyID}
		return h.handler.generateChatCompletionsSessionHash(c, effectiveAPIKeyPlatform(c, apiKey), []byte(body), parsed)
	}
	mixed := []string{service.PlatformAnthropic, service.PlatformOpenAI}
	a := hash(first, "thread-a", "", 1, mixed...)
	require.NotEmpty(t, a)
	require.Equal(t, a, hash(later, "thread-a", "", 1, mixed...))
	require.NotEqual(t, a, hash(first, "thread-b", "", 1, mixed...))
	require.NotEqual(t, a, hash(first, "thread-a", "", 2, mixed...))
	prefix := hash(first, "", "", 1, mixed...)
	require.NotEmpty(t, prefix)
	require.Equal(t, prefix, hash(later, "", "", 1, mixed...))
	require.NotEqual(t, prefix, hash(first, "", "", 2, mixed...))

	require.Equal(t, a, hash(first, "thread-a", service.PlatformOpenAI, 1, mixed...))
	generic := hash(first, "thread-a", service.PlatformAnthropic, 1, mixed...)
	require.NotEmpty(t, generic)
	require.Equal(t, generic, hash(first, "thread-b", "", 1, service.PlatformAnthropic, service.PlatformKimi))
}
