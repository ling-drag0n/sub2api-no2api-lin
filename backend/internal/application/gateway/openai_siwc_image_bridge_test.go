package gateway

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCDisablesAutomaticImageBridgeOverride(t *testing.T) {
	for _, mode := range []string{"siwc", " SIWC "} {
		t.Run(mode, func(t *testing.T) {
			svc := newOpenAIImageGenerationControlTestService(&testutil.HttpUpstreamRecorder{})
			svc.cfg.Gateway.CodexImageGenerationBridgeEnabled = true
			account := &domain.Account{
				Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Credentials: map[string]any{"auth_mode": mode},
				Extra:       map[string]any{domain.FeatureKeyCodexImageGenerationBridge: true},
			}
			require.True(t, account.IsOpenAISIWC())
			require.False(t, svc.isCodexImageGenerationBridgeEnabled(context.Background(), account, nil),
				"SIWC must skip automatic hosted-image injection even when global/account overrides enable it")
		})
	}
}

func TestSIWCHTTPPreservesImageInputWithoutInjectingHostedTool(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	svc.cfg.Gateway.CodexImageGenerationBridgeEnabled = true
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Describe this picture"},{"type":"input_image","image_url":"data:image/png;base64,fixture"}]}],"stream":false}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, upstream.LastReq)
	require.False(t, gjson.GetBytes(upstream.LastBody, `tools.#(type=="image_generation")`).Exists())
	require.False(t, gjson.GetBytes(upstream.LastBody, "tool_choice").Exists())
	require.NotContains(t, gjson.GetBytes(upstream.LastBody, "instructions").String(), "image_generation")
	require.Equal(t, "data:image/png;base64,fixture", gjson.GetBytes(upstream.LastBody, "input.0.content.1.image_url").String())
}

func TestSIWCWebSocketPreservesImageInputWithoutImageTool(t *testing.T) {
	svc, account, _ := siwcForwardFixture(false)
	svc.cfg.Gateway.CodexImageGenerationBridgeEnabled = true
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	session := &openAIWSIngressSession{
		ctx: context.Background(), c: c, account: account, service: svc,
		codexCLI: true, originalModel: "gpt-5.4",
	}
	frame := []byte(`{"type":"response.create","model":"gpt-5.4","input":[{"role":"user","content":[{"type":"input_text","text":"Describe this picture"},{"type":"input_image","image_url":"data:image/png;base64,fixture"}]}]}`)
	parsed, err := session.parseClientPayload(1, frame)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(parsed.payloadRaw, `tools.#(type=="image_generation")`).Exists())
	require.False(t, gjson.GetBytes(parsed.payloadRaw, "tool_choice").Exists())
	require.NotContains(t, gjson.GetBytes(parsed.payloadRaw, "instructions").String(), "image_generation")
	require.Equal(t, "data:image/png;base64,fixture", gjson.GetBytes(parsed.payloadRaw, "input.0.content.1.image_url").String())
}
