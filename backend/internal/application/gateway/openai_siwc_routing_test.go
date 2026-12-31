package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/nilcontract"
	"github.com/stretchr/testify/require"
)

func TestSIWCLegacyPreviousResponseVetoFallsBackToHealthyAccount(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest()
	groupID := int64(70701)
	accounts := []domain.Account{
		{ID: 7071, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "legacy"}},
		{ID: 7072, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Status: domain.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, GroupIDs: []int64{groupID}, Credentials: map[string]any{"api_key": "backup"}},
	}
	cache := &schedulerTestGatewayCache{}
	svc := &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: accounts},
		cache:              cache,
		cfg:                &config.Config{},
		concurrencyService: nilcontract.Normalize[GatewayConcurrency](scheduler.NewConcurrencyService(schedulerTestConcurrencyCache{})),
	}
	store := svc.getOpenAIWSStateStore()
	ctx := WithSIWCCapabilityRequirements(context.Background(), []byte(`{"model":"gpt-5.4","tools":[{"type":"web_search"}]}`))
	require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_legacy_siwc", accounts[0].ID, time.Hour))
	putSIWCCapabilities(siwcCapabilityKey{accounts[0].ID, "gpt-5.4", "http", siwcCredentialHash(&accounts[0])}, SIWCCapabilityHostedTools)

	selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "resp_legacy_siwc", "", "gpt-5.4", nil, domain.OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, accounts[1].ID, selection.Account.ID)
	require.Equal(t, "load_balance", decision.Layer)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestSIWCStickySessionVetoClearsBindingBeforeReschedule(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest()
	groupID := int64(70703)
	accounts := []domain.Account{
		{ID: 7091, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "sticky-veto"}, Extra: map[string]any{"openai_oauth_responses_websockets_v2_enabled": true}},
		{ID: 7092, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Status: domain.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, GroupIDs: []int64{groupID}, Credentials: map[string]any{"api_key": "sticky-backup"}},
	}
	svc := newOpenAICompactionSchedulerTestService(accounts, true)
	cache, ok := svc.cache.(*schedulerTestGatewayCache)
	require.True(t, ok)
	require.NoError(t, svc.BindStickySession(context.Background(), &groupID, "siwc-sticky", accounts[0].ID))
	ctx := WithSIWCCapabilityRequirements(context.Background(), []byte(`{"model":"gpt-5.4","tools":[{"type":"web_search"}]}`))
	putSIWCCapabilities(siwcCapabilityKey{accounts[0].ID, "gpt-5.4", "http", siwcCredentialHash(&accounts[0])}, SIWCCapabilityHostedTools)

	selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "siwc-sticky", "gpt-5.4", nil, domain.OpenAIUpstreamTransportHTTPSSE, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, accounts[1].ID, selection.Account.ID)
	require.Equal(t, accounts[1].ID, cache.sessionBindings["openai:siwc-sticky"], "sticky binding must move off the vetoed account")
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestSIWCAdvancedPreviousResponseVetoFallsBackToHealthyAccount(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest()
	groupID := int64(70702)
	accounts := []domain.Account{
		{ID: 7081, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "advanced"}, Extra: map[string]any{"openai_oauth_responses_websockets_v2_enabled": true}},
		{ID: 7082, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Status: domain.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, GroupIDs: []int64{groupID}, Credentials: map[string]any{"api_key": "backup"}},
	}
	svc := newOpenAICompactionSchedulerTestService(accounts, true)
	svc.cfg = newSchedulerTestOpenAIWSV2Config()
	store := svc.getOpenAIWSStateStore()
	ctx := WithSIWCCapabilityRequirements(context.Background(), []byte(`{"model":"gpt-5.4","tools":[{"type":"web_search"}]}`))
	require.True(t, svc.isOpenAIAdvancedSchedulerEnabled(ctx))
	require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_advanced_siwc", accounts[0].ID, time.Hour))
	putSIWCCapabilities(siwcCapabilityKey{accounts[0].ID, "gpt-5.4", "http", siwcCredentialHash(&accounts[0])}, SIWCCapabilityHostedTools)

	selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "resp_advanced_siwc", "", "gpt-5.4", nil, domain.OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, accounts[1].ID, selection.Account.ID)
	require.Equal(t, "load_balance", decision.Layer)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestSIWCCapabilityForwardLearningChangesNextSelection(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest()
	forward, rejected, upstream := siwcForwardFixture(false)
	const request = `{"model":"gpt-5.4","tools":[{"type":"web_search"}],"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/fixture.png"}]}]}`
	upstream.Resp = &http.Response{
		StatusCode: http.StatusBadRequest, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_unsupported_capability","param":"tools","message":"private upstream detail"}}`)),
	}
	c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	_, err := forward.Forward(context.Background(), c, rejected, []byte(request))
	require.Error(t, err)
	var failover *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, domain.GatewayFailureScopeRequest, failover.Scope)
	require.Empty(t, recorder.Body.String())
	require.Len(t, upstream.Requests, 1, "the failed turn is never replayed to learn capabilities")
	require.NotContains(t, recorder.Body.String(), "private upstream detail")
	value, exists := c.Get(siwcCapabilityDispatchKey)
	require.True(t, exists)
	dispatch, ok := value.(siwcCapabilityDispatch)
	require.True(t, ok)
	mask, exists := getSIWCCapabilities(siwcCapabilityKey{rejected.ID, dispatch.model, "http", dispatch.credHash})
	require.True(t, exists)
	require.Equal(t, SIWCCapabilityHostedTools, mask, "the image in the same request must not be blamed")

	backup := *rejected
	backup.ID++
	backup.Priority = 5
	rejected.Priority = 0
	svc := &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: []domain.Account{*rejected, backup}},
		cfg:         forward.cfg, cache: &schedulerTestGatewayCache{},
		concurrencyService: nilcontract.Normalize[GatewayConcurrency](scheduler.NewConcurrencyService(schedulerTestConcurrencyCache{})),
	}
	ctx := WithSIWCCapabilityRequirements(context.Background(), []byte(request))
	selection, _, err := svc.SelectAccountWithScheduler(ctx, nil, "", "", "gpt-5.4", nil, domain.OpenAIUpstreamTransportHTTPSSE, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, backup.ID, selection.Account.ID)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}

	// 全部已知不兼容时，参考实现允许绕过短期缓存重新探测；排除集仍生效。
	backupKey := siwcCapabilityKey{backup.ID, dispatch.model, "http", siwcCredentialHash(&backup)}
	putSIWCCapabilities(backupKey, SIWCCapabilityHostedTools)
	selection, _, err = svc.SelectAccountWithScheduler(ctx, nil, "", "", "gpt-5.4", map[int64]struct{}{rejected.ID: {}}, domain.OpenAIUpstreamTransportHTTPSSE, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, backup.ID, selection.Account.ID)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
	// 完整成功且下行已还原后，同一快照只清除实际发送的能力。
	putSIWCCapabilities(backupKey, SIWCCapabilityHostedTools|SIWCCapabilityMultimodal)
	successBody := []byte(`{"model":"gpt-5.4","tools":[{"type":"web_search"}],"input":"hello"}`)
	successService, _, successUpstream := siwcForwardFixture(false)
	successContext, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	_, err = successService.Forward(context.Background(), successContext, &backup, successBody)
	require.NoError(t, err)
	require.Len(t, successUpstream.Requests, 1)
	remaining, exists := getSIWCCapabilities(backupKey)
	require.True(t, exists)
	require.Equal(t, SIWCCapabilityMultimodal, remaining)
	_, _, err = svc.SelectAccountWithScheduler(ctx, nil, "", "", "gpt-5.4", map[int64]struct{}{rejected.ID: {}, backup.ID: {}}, domain.OpenAIUpstreamTransportHTTPSSE, false)
	require.Error(t, err, "fail-open must retain caller exclusions")
}

func TestSIWCCompactSelectionUsesSupportedAccounts(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "advanced"}[advanced], func(t *testing.T) {
			scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest()
			_, siwc, _ := siwcForwardFixture(false)
			siwc.Priority = 0
			siwc.Extra = map[string]any{"openai_compact_supported": true}
			backup := *siwc
			backup.ID++
			backup.Type = domain.AccountTypeAPIKey
			backup.Credentials = map[string]any{"api_key": "fixture"}
			backup.Priority = 5
			svc := newOpenAICompactionSchedulerTestService([]domain.Account{*siwc, backup}, advanced)
			selection, err := selectOpenAICompactionSchedulerTestAccount(t, svc, 91008, true)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, backup.ID, selection.Account.ID)
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}

			svc = newOpenAICompactionSchedulerTestService([]domain.Account{*siwc}, advanced)
			selection, err = selectOpenAICompactionSchedulerTestAccount(t, svc, 91008, true)
			require.ErrorIs(t, err, scheduler.ErrNoAvailableCompactAccounts)
			require.Nil(t, selection)
			selection, err = selectOpenAICompactionSchedulerTestAccount(t, svc, 91008, false)
			require.NoError(t, err, "ordinary Responses requests still use SIWC")
			require.NotNil(t, selection)
			require.Equal(t, siwc.ID, selection.Account.ID)
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}

func TestSIWCResponsesCapabilityFollowsBridge(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	conn := newHTTPWSSessionFlowConn(`{"type":"error","status":400,"error":{"code":"subscription_sharing_unsupported_capability","param":"tools"}}`)
	svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
	account.Credentials["auth_mode"] = "siwc"
	svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"tools":[{"type":"web_search"}]`)
	_, _, err := forwardSIWCHTTPWSToolTurn(t, svc, account, body)
	var failure *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failure)
	c, _ := newHTTPWSSessionFlowContext()
	ctx := WithSIWCCapabilityRequirements(c.Request.Context(), body)
	require.True(t, siwcCapabilityVetoed(WithSIWCCapabilityTransport(ctx, "ws"), account, "gpt-5.6", false))
	require.False(t, siwcCapabilityVetoed(ctx, account, "gpt-5.6", false), "other HTTP endpoints")
	selection := WithSIWCCapabilityTransport(svc.WithSIWCResponsesTransport(ctx, c, body), "any")
	veto := func() bool { return siwcCapabilityVetoed(selection, account, "gpt-5.6", false) }
	require.True(t, veto(), "WS rejection must affect the next bridged HTTP request")
	require.True(t, siwcCapabilityVetoed(WithOpenAIForwardModel(selection, "gpt-5.6", false), account, "public", false))
	account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = domain.OpenAIHTTPWSSessionModeFirstTurn
	require.False(t, veto(), "first_turn does not bridge tools")
	account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = domain.OpenAIHTTPWSSessionModeFullSession
	account.Extra["openai_ws_force_http"] = true
	require.False(t, veto(), "account forces HTTP")
	account.Extra["openai_ws_force_http"] = false
	svc.cfg.Gateway.OpenAIWS.Enabled = false
	require.False(t, veto(), "global WS disabled")
	svc.cfg.Gateway.OpenAIWS.Enabled = true
	now := time.Now()
	svc.httpWSSessions.disable(openAIHTTPWSSessionScope(c, account, httpWSSessionIdentity(c, body)), "upgrade_required", now, now, 0)
	require.False(t, veto(), "session already fell back to HTTP")
	require.Empty(t, currentHTTPWSSession(c).originalBody, "selection must not stage a dispatch")

	t.Run("candidate group owns fallback and transport policy", func(t *testing.T) {
		candidate := &domain.Group{ID: 12, Platform: domain.PlatformOpenAI, Status: domain.StatusActive, Hydrated: true}
		next := domain.WithAPIKeyGroupRoutingAttempt(ctx, domain.APIKeyRuntimeGroupBinding{
			APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: candidate.ID}, Group: candidate,
		})
		attempt := svc.WithSIWCResponsesTransport(next, c, body)
		require.True(t, siwcCapabilityVetoed(attempt, account, "gpt-5.6", false), "do not inherit the old group's fallback")
		key := httpWSSessionScopeForGroup(candidate.ID, 0, account, httpWSSessionIdentity(c, body))
		svc.httpWSSessions.disable(key, "upgrade_required", now, now, 0)
		require.False(t, siwcCapabilityVetoed(attempt, account, "gpt-5.6", false), "candidate group is on HTTP")
		candidate.IsDistillationGroup = true
		require.True(t, siwcCapabilityVetoed(attempt, account, "gpt-5.6", false), "candidate group disallows HTTP fallback")
	})

	for _, extra := range []string{"", `,"previous_response_id":null`, `,"previous_response_id":""`} {
		c, _ := newHTTPWSSessionFlowContext()
		c.Request.Header.Del("session_id")
		c.Set("api_key", &domain.APIKey{ID: 73})
		mapped := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"tools":[{"type":"web_search"}],"prompt_cache_key":"shared"`+extra)
		original := svc.ReplaceModelInBody(mapped, "public")
		hash, _ := svc.GenerateResponsesSessionHashForRequest(c, nil, original)
		svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, hash)
		conversation, _ := siwcResponsesAffinity(c, mapped, true)
		require.NotEmpty(t, conversation)
		svc.httpWSSessions.disable(openAIHTTPWSSessionScope(c, account, "siwc:"+conversation), "upgrade_required", now, now, 0)
		attempt := WithOpenAIForwardModel(WithSIWCCapabilityRequirements(c.Request.Context(), original), "gpt-5.6", false)
		require.False(t, siwcCapabilityVetoed(svc.WithSIWCResponsesTransport(attempt, c, mapped), account, "public", false),
			"mapped request should use its HTTP fallback: %s", extra)
	}
}
