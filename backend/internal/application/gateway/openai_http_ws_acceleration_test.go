package gateway

import (
	"errors"
	"net/http"
	"testing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/stretchr/testify/require"
)

func TestResolveOpenAIWSDecisionForHTTPAcceleration(t *testing.T) {
	account := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Extra:       map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true},
	}
	decision := domain.OpenAIWSProtocolDecision{
		Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2,
		Reason:    "ws_v2_mode_ctx_pool",
	}

	got := resolveOpenAIWSDecisionForHTTPAcceleration(
		nil,
		account,
		[]byte(`{"model":"gpt-5.6-sol","input":"hello","stream":true,"store":false}`),
		false,
		OpenAIClientTransportHTTP,
		decision,
		config.GatewayOpenAIWSConfig{Enabled: true, OAuthEnabled: true, ResponsesWebsocketsV2: true},
	)
	require.Equal(t, domain.OpenAIUpstreamTransportResponsesWebsocketV2, got.Transport)
	require.Equal(t, openAIHTTPWSSSEAccelerationReason, got.Reason)
}

func TestCanFallbackOpenAIHTTPWSSSEAccelerationOnlyForDialFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "upgrade required", err: &openaiws.OpenAIWSDialError{StatusCode: http.StatusUpgradeRequired, Err: errors.New("upgrade required")}, want: true},
		{name: "gateway failure", err: &openaiws.OpenAIWSDialError{StatusCode: http.StatusBadGateway, Err: errors.New("bad gateway")}, want: true},
		{name: "server failure", err: &openaiws.OpenAIWSDialError{StatusCode: http.StatusInternalServerError, Err: errors.New("server failure")}, want: true},
		{name: "unauthorized", err: &openaiws.OpenAIWSDialError{StatusCode: http.StatusUnauthorized, Err: errors.New("unauthorized")}, want: false},
		{name: "rate limited", err: &openaiws.OpenAIWSDialError{StatusCode: http.StatusTooManyRequests, Err: errors.New("rate limited")}, want: false},
		{name: "write failure", err: openaiws.WrapOpenAIWSFallback("write_request", errors.New("write failed")), want: false},
		{name: "read failure", err: openaiws.WrapOpenAIWSFallback("read_event", errors.New("read failed")), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, canFallbackOpenAIHTTPWSSSEAcceleration(tc.err))
		})
	}
}

func TestResolveOpenAIWSDecisionForHTTPAccelerationKeepsHTTPBoundaries(t *testing.T) {
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Concurrency: 1, Extra: map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true}}
	decision := domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2, Reason: "ws_v2_mode_ctx_pool"}

	for _, tc := range []struct {
		name      string
		body      string
		compact   bool
		transport OpenAIClientTransport
		account   *domain.Account
		decision  domain.OpenAIWSProtocolDecision
		wantWS    bool
	}{
		{name: "account opt in disabled", body: `{"input":"hello","stream":true}`, transport: OpenAIClientTransportHTTP, account: &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Concurrency: 1}, decision: decision},
		{name: "non streaming", body: `{"input":"hello","stream":false}`, transport: OpenAIClientTransportHTTP, account: account, decision: decision},
		{name: "continuation", body: `{"input":"next","stream":true,"previous_response_id":"resp_1"}`, transport: OpenAIClientTransportHTTP, account: account, decision: decision},
		{name: "compact", body: `{"input":"hello","stream":true}`, compact: true, transport: OpenAIClientTransportHTTP, account: account, decision: decision},
		{name: "http bridge mode remains independent", body: `{"input":"hello","stream":true}`, transport: OpenAIClientTransportHTTP, account: account, decision: domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportHTTPSSE, Reason: "ws_v2_mode_http_bridge"}, wantWS: true},
		{name: "passthrough mode remains independent", body: `{"input":"hello","stream":true}`, transport: OpenAIClientTransportHTTP, account: account, decision: domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2, Reason: "ws_v2_mode_passthrough"}, wantWS: true},
		{name: "passthrough account", body: `{"input":"hello","stream":true}`, transport: OpenAIClientTransportHTTP, account: &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Concurrency: 1, Extra: map[string]any{"openai_passthrough": true}}, decision: decision},
		{name: "account force http", body: `{"input":"hello","stream":true}`, transport: OpenAIClientTransportHTTP, account: &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Concurrency: 1, Extra: map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true, "openai_ws_force_http": true}}, decision: decision},
		{name: "api key", body: `{"input":"hello","stream":true}`, transport: OpenAIClientTransportHTTP, account: &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Concurrency: 1, Extra: map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true}}, decision: decision},
		{name: "siwc oauth", body: `{"input":"hello","stream":true}`, transport: OpenAIClientTransportHTTP, account: &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"auth_mode": "siwc"}, Extra: map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true}}, decision: decision},
		{name: "non openai", body: `{"input":"hello","stream":true}`, transport: OpenAIClientTransportHTTP, account: &domain.Account{Platform: domain.PlatformAnthropic, Type: domain.AccountTypeOAuth, Concurrency: 1}, decision: decision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveOpenAIWSDecisionForHTTPAcceleration(nil, tc.account, []byte(tc.body), tc.compact, tc.transport, tc.decision, config.GatewayOpenAIWSConfig{Enabled: true, OAuthEnabled: true, ResponsesWebsocketsV2: true})
			if tc.wantWS {
				require.Equal(t, domain.OpenAIUpstreamTransportResponsesWebsocketV2, got.Transport)
			} else {
				require.Equal(t, domain.OpenAIUpstreamTransportHTTPSSE, got.Transport)
				require.NotEqual(t, openAIHTTPWSSSEAccelerationReason, got.Reason)
			}
		})
	}
	got := resolveOpenAIWSDecisionForHTTPAcceleration(nil, account, []byte(`{"input":"hello","stream":true}`), false, OpenAIClientTransportWS, decision, config.GatewayOpenAIWSConfig{Enabled: true, OAuthEnabled: true, ResponsesWebsocketsV2: true})
	require.Equal(t, decision, got, "client WebSocket transport must remain on the existing WS decision")
}

func TestResolveOpenAIWSDecisionForHTTPAccelerationIsIndependentOfAccountWSMode(t *testing.T) {
	account := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Extra:       map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true},
	}
	baseConfig := config.GatewayOpenAIWSConfig{Enabled: true, OAuthEnabled: true, ResponsesWebsocketsV2: true}

	for _, tc := range []struct {
		name   string
		cfg    config.GatewayOpenAIWSConfig
		wantWS bool
	}{
		{name: "ws mode off does not disable acceleration", cfg: baseConfig, wantWS: true},
		{name: "global disabled", cfg: config.GatewayOpenAIWSConfig{OAuthEnabled: true, ResponsesWebsocketsV2: true}, wantWS: false},
		{name: "oauth disabled", cfg: config.GatewayOpenAIWSConfig{Enabled: true, ResponsesWebsocketsV2: true}, wantWS: false},
		{name: "ws v2 disabled", cfg: config.GatewayOpenAIWSConfig{Enabled: true, OAuthEnabled: true}, wantWS: false},
		{name: "force http", cfg: config.GatewayOpenAIWSConfig{Enabled: true, OAuthEnabled: true, ResponsesWebsocketsV2: true, ForceHTTP: true}, wantWS: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveOpenAIWSDecisionForHTTPAcceleration(
				nil,
				account,
				[]byte(`{"input":"hello","stream":true}`),
				false,
				OpenAIClientTransportHTTP,
				domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportHTTPSSE, Reason: "account_mode_off"},
				tc.cfg,
			)
			if tc.wantWS {
				require.Equal(t, domain.OpenAIUpstreamTransportResponsesWebsocketV2, got.Transport)
			} else {
				require.Equal(t, domain.OpenAIUpstreamTransportHTTPSSE, got.Transport)
			}
		})
	}
}

func TestResolveOpenAIWSDecisionForHTTPAccelerationRequiresPositiveConcurrency(t *testing.T) {
	account := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 0,
		Extra:       map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true},
	}
	got := resolveOpenAIWSDecisionForHTTPAcceleration(
		nil, account, []byte(`{"input":"hello","stream":true}`), false,
		OpenAIClientTransportHTTP,
		domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportHTTPSSE, Reason: "account_mode_off"},
		config.GatewayOpenAIWSConfig{Enabled: true, OAuthEnabled: true, ResponsesWebsocketsV2: true},
	)
	require.Equal(t, domain.OpenAIUpstreamTransportHTTPSSE, got.Transport)
}

func TestResolveOpenAIWSDecisionForHTTPAccelerationKeepsToolTurnsOnHTTP(t *testing.T) {
	account := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Extra:       map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true},
	}
	got := resolveOpenAIWSDecisionForHTTPAcceleration(
		nil, account,
		[]byte(`{"input":"hello","stream":true,"tools":[{"type":"function","name":"lookup"}]}`),
		false, OpenAIClientTransportHTTP,
		domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportHTTPSSE, Reason: "account_mode_off"},
		config.GatewayOpenAIWSConfig{Enabled: true, OAuthEnabled: true, ResponsesWebsocketsV2: true},
	)
	require.Equal(t, domain.OpenAIUpstreamTransportHTTPSSE, got.Transport)
}
