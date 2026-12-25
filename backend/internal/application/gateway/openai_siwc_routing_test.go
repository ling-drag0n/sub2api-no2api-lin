package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/nilcontract"
	"github.com/stretchr/testify/require"
)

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
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Len(t, upstream.Requests, 1, "the failed turn is never replayed to learn capabilities")
	require.NotContains(t, recorder.Body.String(), "private upstream detail")
	value, exists := c.Get(siwcCapabilityDispatchKey)
	require.True(t, exists)
	dispatch := value.(siwcCapabilityDispatch)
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
