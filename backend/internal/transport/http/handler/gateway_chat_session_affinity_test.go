//go:build unit

package handler

import (
	"context"
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/routing"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/stretchr/testify/require"
)

func TestGatewayChatSessionHashUsesOpenAISignalsForOpenAITarget(t *testing.T) {
	h := newCompositePoolMessagesHarness(t, nil)
	c, _ := h.newRequest(t, "/v1/chat/completions", poolChatCompletionsBody(), service.PlatformAnthropic, service.PlatformOpenAI)
	c.Request.Header.Set("session-id", "shared-chat-session")
	c.Request = c.Request.WithContext(routing.WithResolvedTargetPlatform(context.Background(), service.PlatformOpenAI))

	apiKey := &service.APIKey{GroupID: &h.group.ID, Group: h.group}
	parsed := &gatewayprotocol.ParsedRequest{}
	got, openAIIdentity := h.handler.generateChatCompletionsSessionHash(c, apiKey, []byte(poolChatCompletionsBody()), parsed)
	want, _ := gatewayprotocol.DeriveOpenAISessionHashes("shared-chat-session")

	require.True(t, openAIIdentity)
	require.Equal(t, want, got)
}

func TestGatewayChatSessionHashKeepsGenericIdentityForNonOpenAITarget(t *testing.T) {
	h := newCompositePoolMessagesHarness(t, nil)
	c, _ := h.newRequest(t, "/v1/chat/completions", poolChatCompletionsBody(), service.PlatformAnthropic)
	c.Request = c.Request.WithContext(routing.WithResolvedTargetPlatform(context.Background(), service.PlatformAnthropic))

	apiKey := &service.APIKey{GroupID: &h.group.ID, Group: h.group}
	parsed := &gatewayprotocol.ParsedRequest{
		SessionContext: &gatewayprotocol.SessionContext{APIKeyID: apiKey.ID},
	}
	got, openAIIdentity := h.handler.generateChatCompletionsSessionHash(c, apiKey, []byte(poolChatCompletionsBody()), parsed)

	require.False(t, openAIIdentity)
	require.NotEmpty(t, got)
}
