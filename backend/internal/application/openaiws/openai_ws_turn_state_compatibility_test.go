package openaiws

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIWSHandshakeAllowsOnlyOwnMintedTurnState(t *testing.T) {
	headers := http.Header{"User-Agent": {"fixture-client"}, "Authorization": {"Bearer fixture-token"}}
	conn := NewOpenAIWSConn("turn-state", 1, &openAIWSFakeConn{}, http.Header{
		http.CanonicalHeaderKey(OpenAIWSTurnStateHeader): {"minted-fixture-state"},
	})
	conn.handshakeCompatibility = NormalizeOpenAIWSHandshakeCompatibility(headers)
	require.True(t, conn.matchesHandshakeCompatibility(NormalizeOpenAIWSHandshakeCompatibility(headers)))
	headers.Set(OpenAIWSTurnStateHeader, "minted-fixture-state")
	require.True(t, conn.matchesHandshakeCompatibility(NormalizeOpenAIWSHandshakeCompatibility(headers)))
	headers.Set(OpenAIWSTurnStateHeader, "another-socket-state")
	require.False(t, conn.matchesHandshakeCompatibility(NormalizeOpenAIWSHandshakeCompatibility(headers)))
	headers.Set(OpenAIWSTurnStateHeader, "minted-fixture-state")
	headers.Set("User-Agent", "different-client")
	require.False(t, conn.matchesHandshakeCompatibility(NormalizeOpenAIWSHandshakeCompatibility(headers)))

	request := conn.handshakeCompatibility
	request.turnStateHash = openAIWSTurnStateCompatibilityHash(conn.handshakeHeaders)
	request.authHash[0] = 1
	require.False(t, conn.matchesHandshakeCompatibility(request), "turn state cannot bypass credential compatibility")
}
