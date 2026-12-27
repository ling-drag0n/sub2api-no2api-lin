package gateway

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestClassifySIWCRequestRouteBeforeAccountSelection(t *testing.T) {
	tests := []struct {
		name                        string
		body                        string
		wantClass                   siwcRequestRouteClass
		wantPlaintextCompatFallback bool
	}{
		{
			name:      "ordinary function stays native SIWC",
			body:      `{"model":"gpt-5.4","tools":[{"type":"function","name":"lookup"}],"input":"hello"}`,
			wantClass: siwcRequestRouteNative,
		},
		{
			name:      "supported web search stays native SIWC",
			body:      `{"model":"gpt-5.4","tools":[{"type":"web_search"}],"input":"hello"}`,
			wantClass: siwcRequestRouteNative,
		},
		{
			name:      "hosted tool requires Codex track",
			body:      `{"model":"gpt-5.4","tools":[{"type":"image_generation"}],"input":"hello"}`,
			wantClass: siwcRequestRouteCodexRequired,
		},
		{
			name:      "dynamic tool search requires Codex track",
			body:      `{"model":"gpt-5.4","tools":[{"type":"tool_search"}],"input":"hello"}`,
			wantClass: siwcRequestRouteCodexRequired,
		},
		{
			name:      "tool choice is not skipped by the text fast path",
			body:      `{"model":"gpt-5.4","tool_choice":{"type":"tool_search"},"input":"hello"}`,
			wantClass: siwcRequestRouteCodexRequired,
		},
		{
			name:      "allowed tool search choice is not skipped",
			body:      `{"model":"gpt-5.4","tool_choice":{"type":"allowed_tools","tools":[{"type":"tool_search"}]},"input":"hello"}`,
			wantClass: siwcRequestRouteCodexRequired,
		},
		{
			name:                        "opaque agent history allows explicit plaintext mode only",
			body:                        `{"model":"gpt-5.4","input":[{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"opaque"}]}]}`,
			wantClass:                   siwcRequestRouteCodexRequired,
			wantPlaintextCompatFallback: true,
		},
		{
			name:      "opaque regular message does not use agent plaintext mode",
			body:      `{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"encrypted_content","encrypted_content":"opaque"}]}]}`,
			wantClass: siwcRequestRouteCodexRequired,
		},
		{
			name:      "regular opaque content wins over unrelated agent history",
			body:      `{"model":"gpt-5.4","input":[{"type":"agent_message","content":"visible"},{"type":"message","role":"user","content":[{"type":"encrypted_content","encrypted_content":"opaque"}]}]}`,
			wantClass: siwcRequestRouteCodexRequired,
		},
		{
			name:      "background request uses Codex track",
			body:      `{"model":"gpt-5.4","background":true}`,
			wantClass: siwcRequestRouteCodexRequired,
		},
		{
			name:      "malformed tool array remains request invalid",
			body:      `{"model":"gpt-5.4","tools":{},"input":"hello"}`,
			wantClass: siwcRequestRouteInvalid,
		},
		{
			name:      "malformed tool declaration remains request invalid",
			body:      `{"model":"gpt-5.4","tools":[{}],"input":"hello"}`,
			wantClass: siwcRequestRouteInvalid,
		},
		{
			name:      "non object input item remains request invalid",
			body:      `{"model":"gpt-5.4","input":[1]}`,
			wantClass: siwcRequestRouteInvalid,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			route := classifySIWCRequestRoute([]byte(tt.body))
			require.Equal(t, tt.wantClass, route.class)
			require.Equal(t, tt.wantPlaintextCompatFallback, route.requiresAgentPlaintextMode)
		})
	}
}

func TestSIWCRequestRouteFiltersOnlyIncompatibleSIWCCandidates(t *testing.T) {
	ctx := context.WithValue(context.Background(), siwcRequestRouteContextKey{}, siwcRequestRoute{
		class: siwcRequestRouteCodexRequired,
	})
	siwc := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": "siwc"},
	}
	codex := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": "codex"},
	}
	require.False(t, siwcAccountAllowedByRequestRoute(ctx, siwc))
	require.True(t, siwcAccountAllowedByRequestRoute(ctx, codex))
	invalidCtx := context.WithValue(context.Background(), siwcRequestRouteContextKey{}, siwcRequestRoute{class: siwcRequestRouteInvalid})
	require.True(t, siwcAccountAllowedByRequestRoute(invalidCtx, siwc), "malformed requests are not solved by account switching")

	plaintextCtx := context.WithValue(context.Background(), siwcRequestRouteContextKey{}, siwcRequestRoute{
		class:                      siwcRequestRouteCodexRequired,
		requiresAgentPlaintextMode: true,
	})
	siwc.Extra = map[string]any{siwcAgentPlaintextCompatExtraKey: true}
	require.True(t, siwcAccountAllowedByRequestRoute(plaintextCtx, siwc))
}
