//go:build unit

package accounts

import (
	bytes "bytes"
	context "context"
	fmt "fmt"
	io "io"
	http "net/http"
	httptest "net/http/httptest"
	strings "strings"
	testing "testing"
	time "time"

	accounttransport "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounttransport"
	gatewaycore "github.com/DR-lin-eng/sub2api-no2api/internal/application/gateway"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	domain "github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	config "github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	openai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	openai_compat "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai_compat"
	tlsfingerprint "github.com/DR-lin-eng/sub2api-no2api/internal/shared/tlsfingerprint"
	testutil "github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	gin "github.com/gin-gonic/gin"
	require "github.com/stretchr/testify/require"
	gjson "github.com/tidwall/gjson"
)

type queuedHTTPUpstream struct {
	responses []*http.Response
	requests  []*http.Request
	bodies    [][]byte
	tlsFlags  []bool
}

func (u *queuedHTTPUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return nil, fmt.Errorf("unexpected Do call")
}

func (u *queuedHTTPUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	u.requests = append(u.requests, req)
	if req != nil && req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		u.bodies = append(u.bodies, body)
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	u.tlsFlags = append(u.tlsFlags, profile != nil)
	if len(u.responses) == 0 {
		return nil, fmt.Errorf("no mocked response")
	}
	resp := u.responses[0]
	u.responses = u.responses[1:]
	return resp, nil
}

func newJSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestCreateOpenAITestPayloadUsesModelSpecificCodexInstructions(t *testing.T) {
	oauthPayload := createOpenAITestPayload("gpt-6-astra", true, "quality")
	require.Equal(t, openai.CodexBaseInstructionsForModel("gpt-6-astra"), oauthPayload["instructions"])
	require.NotEqual(t, openai.DefaultInstructions, oauthPayload["instructions"])

	apiKeyPayload := createOpenAITestPayload("gpt-6-astra", false, "quality")
	require.Equal(t, openai.DefaultInstructions, apiKeyPayload["instructions"])
}

func newTestContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/1/test", nil)
	return c, rec
}

type openAIAccountTestRepo struct {
	testutil.MockAccountRepoForGemini
	updatedExtra       map[string]any
	bulkUpdatedIDs     []int64
	bulkUpdatedPayload domain.AccountBulkUpdate
	rateLimitedID      int64
	rateLimitedAt      *time.Time
	clearedErrorID     int64
	setErrorID         int64
	setErrorMsg        string
}

func (r *openAIAccountTestRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.updatedExtra = updates
	return nil
}

func (r *openAIAccountTestRepo) BulkUpdate(_ context.Context, ids []int64, updates domain.AccountBulkUpdate) (int64, error) {
	r.bulkUpdatedIDs = append([]int64(nil), ids...)
	r.bulkUpdatedPayload = updates
	return int64(len(ids)), nil
}

func (r *openAIAccountTestRepo) SetRateLimited(_ context.Context, id int64, resetAt time.Time) error {
	r.rateLimitedID = id
	r.rateLimitedAt = &resetAt
	return nil
}

func (r *openAIAccountTestRepo) ClearError(_ context.Context, id int64) error {
	r.clearedErrorID = id
	return nil
}

func (r *openAIAccountTestRepo) SetError(_ context.Context, id int64, errorMsg string) error {
	r.setErrorID = id
	r.setErrorMsg = errorMsg
	return nil
}

func TestSIWCTestConnectionStopsBeforeQuotaReconciliation(t *testing.T) {
	for _, mode := range []string{"manual", "quality"} {
		t.Run(mode, func(t *testing.T) {
			c, _ := newTestContext()
			if mode == "quality" {
				c.Request = c.Request.WithContext(withQualityProbe(c.Request.Context(), "default"))
			}
			repo := &accountTestSIWCPauseRepo{}
			upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusTooManyRequests, testSIWCSharingLimitEvent)}}
			service := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
			account := testAccountTestSIWCAccount()
			account.Credentials["access_token"] = "fixture-token"
			err := service.TestOpenAIAccountConnection(c, account, "gpt-5.4", "", "")
			require.EqualError(t, err, siwcUsageLimitProbeError)
			require.Equal(t, []int64{account.ID}, repo.paused)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, "/v1/responses", upstream.requests[0].URL.Path)
		})
	}
}

func TestAccountTestService_OpenAISuccessPersistsSnapshotFromHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	resp := newJSONResponse(http.StatusOK, "")
	resp.Body = io.NopCloser(strings.NewReader(`data: {"type":"response.completed","response":{"output_text":"pong"}}

`))
	resp.Header.Set("x-codex-primary-used-percent", "88")
	resp.Header.Set("x-codex-primary-reset-after-seconds", "604800")
	resp.Header.Set("x-codex-primary-window-minutes", "10080")
	resp.Header.Set("x-codex-secondary-used-percent", "42")
	resp.Header.Set("x-codex-secondary-reset-after-seconds", "18000")
	resp.Header.Set("x-codex-secondary-window-minutes", "300")

	repo := &openAIAccountTestRepo{}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	account := &domain.Account{
		ID:          89,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, accounttransport.HTTPUpstreamProfileOpenAI, accounttransport.HTTPUpstreamProfileFromContext(upstream.requests[0].Context()))
	require.False(t, gjson.GetBytes(upstream.bodies[0], "reasoning").Exists())
	require.NotEmpty(t, repo.updatedExtra)
	require.Equal(t, 42.0, repo.updatedExtra["codex_5h_used_percent"])
	require.Equal(t, 88.0, repo.updatedExtra["codex_7d_used_percent"])
	require.Contains(t, recorder.Body.String(), "test_complete")
}

func TestAccountTestService_QualityProbeInjectsAndCapturesTurnState(t *testing.T) {
	resp := newJSONResponse(http.StatusOK, "")
	resp.Body = io.NopCloser(strings.NewReader(`data: {"type":"response.output_text.delta","delta":"21"}

data: {"type":"response.completed","response":{"usage":{"output_tokens_details":{"reasoning_tokens":120}}}}

`))
	resp.Header.Set(gatewayprotocol.OpenAICodexTurnStateHeader, "captured-state")
	account := &domain.Account{
		ID:          91,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token"},
	}
	repo := &openAIAccountTestRepo{MockAccountRepoForGemini: testutil.MockAccountRepoForGemini{AccountsByID: map[int64]*domain.Account{account.ID: account}}}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	ctx := withAccountTestTurnState(context.Background(), "injected-state")

	result, err := svc.RunQualityTestBackground(ctx, account.ID, "gpt-5.4", "quality prompt", "high")

	require.NoError(t, err)
	require.Equal(t, "success", result.Status)
	require.Equal(t, "21", result.ResponseText)
	require.Equal(t, "injected-state", result.InjectedTurnState)
	require.Equal(t, "captured-state", result.TurnState)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "injected-state", upstream.requests[0].Header.Get(gatewayprotocol.OpenAICodexTurnStateHeader))
	require.Equal(t, "high", gjson.GetBytes(upstream.bodies[0], "reasoning.effort").String())
	require.Equal(t, strings.TrimSpace(gatewaycore.DefaultCodexSynthInstructions("gpt-5.4")), strings.TrimSpace(gjson.GetBytes(upstream.bodies[0], "instructions").String()))
}

func TestQualityProbeRechecksAccountBeforeDispatch(t *testing.T) {
	expired := time.Now().Add(-time.Minute)
	future := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		status        string
		expiresAt     *time.Time
		cooldownUntil *time.Time
	}{
		{domain.StatusError, nil, nil},
		{domain.StatusDisabled, nil, nil},
		{domain.StatusActive, &expired, nil},
		{domain.StatusActive, nil, &future},
	} {
		account := &domain.Account{
			ID: 91, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
			Status: tc.status, ExpiresAt: tc.expiresAt, Credentials: map[string]any{"access_token": "test-token"},
			TempUnschedulableUntil: tc.cooldownUntil,
		}
		repo := &openAIAccountTestRepo{MockAccountRepoForGemini: testutil.MockAccountRepoForGemini{AccountsByID: map[int64]*domain.Account{account.ID: account}}}
		upstream := &queuedHTTPUpstream{}
		svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
		result, err := svc.RunQualityTestBackground(t.Context(), account.ID, "gpt-5.4", "question", "default")
		require.ErrorIs(t, err, errQualityProbeDeferred)
		require.Nil(t, result)
		require.Empty(t, upstream.requests, "status=%s", tc.status)
	}
}

func TestQualityProbeDefaultEffortPreservesUsageWithoutChangingScheduledTests(t *testing.T) {
	const stream = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"21\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"output_tokens_details\":{\"reasoning_tokens\":123}}}}\n\n"
	account := &domain.Account{
		ID: 91, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive,
		Credentials: map[string]any{"access_token": "test-token"},
	}
	repo := &openAIAccountTestRepo{MockAccountRepoForGemini: testutil.MockAccountRepoForGemini{AccountsByID: map[int64]*domain.Account{account.ID: account}}}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK, stream), newJSONResponse(http.StatusOK, stream)}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	ctx := context.Background()
	result, err := svc.RunQualityTestBackground(ctx, account.ID, "gpt-5.4", "probe question", "default")
	require.NoError(t, err)
	require.Equal(t, "success", result.Status)
	require.NotNil(t, result.ReasoningTokens)
	require.Equal(t, int64(123), *result.ReasoningTokens)
	scheduled, err := svc.RunTestBackground(ctx, account.ID, "gpt-5.4")
	require.NoError(t, err)
	require.Equal(t, "success", scheduled.Status)
	require.Len(t, upstream.bodies, 2)
	for _, body := range upstream.bodies {
		require.False(t, gjson.GetBytes(body, "reasoning").Exists())
		require.False(t, gjson.GetBytes(body, "reasoning_effort").Exists())
	}
	require.Contains(t, string(upstream.bodies[0]), "probe question")
	require.NotContains(t, string(upstream.bodies[1]), "probe question")
}

func TestQualityProbeEffortOnMappedModel(t *testing.T) {
	const responses = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"21\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"
	const chat = "data: {\"choices\":[{\"delta\":{\"content\":\"21\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	const gemini = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"21\"}]},\"finishReason\":\"STOP\"}]}\n\n"
	const level = "generationConfig.thinkingConfig.thinkingLevel"
	const budget = "generationConfig.thinkingConfig.thinkingBudget"
	for _, tc := range []struct {
		platform, target, stream, effort, path, want string
	}{
		{domain.PlatformOpenAI, "gpt-5.4", responses, "default", "", ""},
		{domain.PlatformOpenAI, "gpt-5.4", chat, "default", "", ""},
		{domain.PlatformOpenAI, "gpt-5.4", responses, "max", "reasoning.effort", "xhigh"},
		{domain.PlatformOpenAI, "gpt-5.4", responses, "minimal", "reasoning.effort", "none"},
		{domain.PlatformOpenAI, "gpt-6-astra", responses, "minimal", "reasoning.effort", "low"},
		{domain.PlatformOpenAI, "gpt-6.1-terra", responses, "minimal", "reasoning.effort", "none"},
		{domain.PlatformOpenAI, "custom-text", chat, "xhigh", "reasoning_effort", "xhigh"},
		{domain.PlatformOpenAI, "gpt-4o", chat, "high", "", ""},
		{domain.PlatformGemini, "gemini-3-flash", gemini, "default", "", ""},
		{domain.PlatformGemini, "gemini-3-flash", gemini, "medium", level, "medium"},
		{domain.PlatformGemini, "gemini-3-pro", gemini, "xhigh", level, "high"},
		{domain.PlatformGemini, "gemini-2.5-flash", gemini, "minimal", budget, "0"},
		{domain.PlatformGemini, "gemini-2.5-pro", gemini, "medium", budget, "8192"},
		{domain.PlatformGemini, "gemini-2.0-flash", gemini, "high", "", ""},
		{domain.PlatformGemini, "gemini-3-pro-low", gemini, "high", "", ""},
		{domain.PlatformAntigravity, "gemini-3-flash", gemini, "low", level, "low"},
		{domain.PlatformDeepseek, "deepseek-v4-pro", chat, "xhigh", "reasoning_effort", "max"},
		{domain.PlatformDeepseek, "deepseek-v4-pro", chat, "medium", "reasoning_effort", "high"},
		{domain.PlatformZhipu, "glm-5.3", chat, "medium", "reasoning_effort", "high"},
		{domain.PlatformZhipu, "glm-5.3", chat, "low", "reasoning_effort", "low"},
		{domain.PlatformZhipu, "glm-5.2", chat, "low", "reasoning_effort", "high"},
		{domain.PlatformKimi, "kimi-k3", chat, "high", "", ""},
		{domain.PlatformMiniMax, "MiniMax-M3", chat, "high", "", ""},
		{domain.PlatformOllamaCloud, "local-text", chat, "max", "", ""},
	} {
		t.Run(tc.platform+"/"+tc.target+"/"+tc.effort, func(t *testing.T) {
			alias := "probe-alias"
			if tc.platform == domain.PlatformAntigravity {
				alias = "gemini-probe-alias"
			}
			account := &domain.Account{
				ID: 100, Platform: tc.platform, Type: domain.AccountTypeAPIKey, Status: domain.StatusActive, Schedulable: true,
				Credentials: map[string]any{
					"api_key": "test", "base_url": "https://upstream.example",
					"model_mapping": map[string]any{alias: tc.target},
				},
				Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: tc.stream == responses},
			}
			repo := &openAIAccountTestRepo{MockAccountRepoForGemini: testutil.MockAccountRepoForGemini{AccountsByID: map[int64]*domain.Account{account.ID: account}}}
			upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK, tc.stream)}}
			svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, cfg: &config.Config{}}
			result, err := svc.RunQualityTestBackground(context.Background(), account.ID, alias, "question", tc.effort)
			require.NoError(t, err)
			require.Equal(t, "success", result.Status, result.ErrorMessage)
			require.Equal(t, "21", result.ResponseText)
			require.Len(t, upstream.bodies, 1)
			body := upstream.bodies[0]
			for _, path := range []string{"reasoning.effort", "reasoning_effort", level, budget} {
				value := gjson.GetBytes(body, path)
				if path == tc.path {
					require.Equal(t, tc.want, value.String(), path)
				} else {
					require.False(t, value.Exists(), path)
				}
			}
			if tc.stream == chat {
				require.True(t, gjson.GetBytes(body, "stream_options.include_usage").Bool())
			}
			require.False(t, gjson.GetBytes(body, "generationConfig.thinkingConfig.includeThoughts").Exists())
		})
	}
}

func TestAccountTestService_QualityProbeAPIKeyRoutes(t *testing.T) {
	for _, tc := range []struct {
		route, platform, target, promptPath, stream string
	}{
		{"responses", domain.PlatformOpenAI, "gpt-5.4", "input.0.content.0.text",
			`data: {"type":"response.output_text.delta","delta":"True"}` + "\n\ndata: {\"type\":\"response.completed\"}"},
		{"chat", domain.PlatformOpenAI, "gpt-5.4", "messages.0.content",
			`data: {"choices":[{"delta":{"content":"True"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]"},
		{"gemini", domain.PlatformGemini, "gemini-3-flash", "contents.0.parts.0.text",
			`data: {"candidates":[{"content":{"parts":[{"text":"True"}]},"finishReason":"STOP"}]}`},
	} {
		t.Run(tc.route, func(t *testing.T) {
			account := &domain.Account{
				ID: 99, Platform: tc.platform, Type: domain.AccountTypeAPIKey, Status: domain.StatusActive, Schedulable: true,
				Credentials: map[string]any{
					"api_key":       "test",
					"base_url":      "https://upstream.example",
					"model_mapping": map[string]any{"alias": tc.target, tc.target: "must-not-remap"},
				},
				Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: tc.route == "responses"},
			}
			repo := &openAIAccountTestRepo{MockAccountRepoForGemini: testutil.MockAccountRepoForGemini{AccountsByID: map[int64]*domain.Account{account.ID: account}}}
			upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK, tc.stream+"\n\n")}}
			svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, cfg: &config.Config{}}

			result, err := svc.RunQualityTestBackground(context.Background(), account.ID, "alias", "custom question", "medium")
			require.NoError(t, err)
			require.Equal(t, "success", result.Status, "%s", result.ErrorMessage)
			require.Equal(t, "True", result.ResponseText)
			require.Len(t, upstream.bodies, 1)
			require.Equal(t, "custom question", gjson.GetBytes(upstream.bodies[0], tc.promptPath).String())
			if tc.platform == domain.PlatformGemini {
				require.Contains(t, upstream.requests[0].URL.Path, tc.target)
			} else {
				require.Equal(t, tc.target, gjson.GetBytes(upstream.bodies[0], "model").String())
			}
		})
	}
}

func TestAccountTestService_QualityAgentIdentityErrorsPreserveRecoveryEligibility(t *testing.T) {
	key, privateKey := newTestAgentIdentityKey(t)
	for _, tc := range []struct{ name, secret, message string }{
		{"missing key", "", "Failed to build Agent Identity authentication"},
		{"forbidden", privateKey, "403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &domain.Account{
				ID: 23, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive,
				Credentials: map[string]any{
					"auth_mode": domain.OpenAIAuthModeAgentIdentity, "agent_runtime_id": key.runtimeID,
					"agent_private_key": tc.secret, "task_id": key.taskID, "chatgpt_account_id": "account-agent-test",
				},
				Extra: map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceQualityProbe},
			}
			repo := &accountTestAgentIdentityRepo{account: account}
			invalidator := &agentIdentityWSInvalidationRecorder{}
			upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusForbidden, `{"error":"forbidden"}`)}}
			svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, agentIdentityWS: invalidator}
			result, err := svc.RunQualityTestBackground(context.Background(), account.ID, "gpt-5.4", "test", "medium")
			require.NoError(t, err)
			require.Equal(t, "failed", result.Status)
			require.Contains(t, result.ErrorMessage, tc.message)
			require.Zero(t, repo.setErrorCalls)
			require.Empty(t, invalidator.accountIDs)
			require.True(t, account.IsActive())
			require.True(t, account.QualityAutoPaused())
		})
	}
}

func TestAccountTestService_ManualChatErrorsStillChangeAccountHealth(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			ctx, _ := newTestContext()
			account := &domain.Account{
				ID: 99, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Status: domain.StatusActive, Schedulable: true,
				Credentials: map[string]any{"api_key": "test", "base_url": "https://upstream.example"},
			}
			repo := &openAIAccountTestRepo{}
			resp := newJSONResponse(code, `{"error":{"type":"usage_limit_reached","resets_at":2147483647}}`)
			svc := &AccountTestService{accountRepo: repo, httpUpstream: &queuedHTTPUpstream{responses: []*http.Response{resp}}, cfg: &config.Config{}}
			err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", gatewaycore.AccountTestModeChatCompletions)
			require.ErrorContains(t, err, fmt.Sprint(code))
			if code == http.StatusUnauthorized {
				require.Equal(t, account.ID, repo.setErrorID)
			} else {
				require.Equal(t, account.ID, repo.rateLimitedID)
			}
		})
	}
}

func TestAccountTestService_OpenAIOAuthTestNormalizesGPT56Alias(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := newTestContext()

	resp := newJSONResponse(http.StatusOK, "")
	resp.Body = io.NopCloser(strings.NewReader(`data: {"type":"response.completed","response":{"output_text":"pong"}}

`))

	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{httpUpstream: upstream}
	account := &domain.Account{
		ID:          90,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.6", "", "")
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)

	body, err := io.ReadAll(upstream.requests[0].Body)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6-sol", gjson.GetBytes(body, "model").String())
}

func TestAccountTestService_OpenAIShadowUsesParentCredentialsAndShadowModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	resp := newJSONResponse(http.StatusOK, "")
	resp.Body = io.NopCloser(strings.NewReader(`data: {"type":"response.completed","response":{"output_text":"pong"}}

`))

	parentID := int64(100)
	parent := &domain.Account{
		ID:       parentID,
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Status:   domain.StatusActive,
		Credentials: map[string]any{
			"access_token":       "parent-token",
			"chatgpt_account_id": "org-parent",
		},
	}
	shadow := &domain.Account{
		ID:              200,
		Platform:        domain.PlatformOpenAI,
		Type:            domain.AccountTypeOAuth,
		Status:          domain.StatusActive,
		ParentAccountID: &parentID,
		QuotaDimension:  domain.QuotaDimensionSpark,
		Concurrency:     2,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"gpt-5.3-codex-spark": "gpt-5.3-codex-spark",
			},
		},
	}

	repo := &openAIAccountTestRepo{
		MockAccountRepoForGemini: testutil.MockAccountRepoForGemini{
			AccountsByID: map[int64]*domain.Account{
				parentID: parent,
				200:      shadow,
			},
		},
	}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}

	err := svc.TestAccountConnection(ctx, shadow.ID, "gpt-5.3-codex-spark", "", "")
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	req := upstream.requests[0]
	require.Equal(t, "Bearer parent-token", req.Header.Get("Authorization"))
	require.Equal(t, "org-parent", req.Header.Get("chatgpt-account-id"))
	body, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.3-codex-spark", gjson.GetBytes(body, "model").String())
	require.Contains(t, recorder.Body.String(), `"success":true`)
}

func TestAccountTestService_OpenAIStreamEOFBeforeCompletedFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	resp := newJSONResponse(http.StatusOK, "")
	resp.Body = io.NopCloser(strings.NewReader(`data: {"type":"response.output_text.delta","delta":"hi"}

`))

	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{httpUpstream: upstream}
	account := &domain.Account{
		ID:          90,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Contains(t, recorder.Body.String(), "response.completed")
	require.NotContains(t, recorder.Body.String(), `"success":true`)
}

func TestAccountTestService_OpenAI429PersistsSnapshotAndRateLimitState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := newTestContext()

	resp := newJSONResponse(http.StatusTooManyRequests, `{"error":{"type":"usage_limit_reached","message":"limit reached","resets_in_seconds":3600}}`)
	resp.Header.Set("x-codex-primary-used-percent", "100")
	resp.Header.Set("x-codex-primary-reset-after-seconds", "604800")
	resp.Header.Set("x-codex-primary-window-minutes", "10080")
	resp.Header.Set("x-codex-secondary-used-percent", "100")
	resp.Header.Set("x-codex-secondary-reset-after-seconds", "18000")
	resp.Header.Set("x-codex-secondary-window-minutes", "300")

	repo := &openAIAccountTestRepo{}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	account := &domain.Account{
		ID:          88,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusError,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.NotEmpty(t, repo.updatedExtra)
	require.Equal(t, 100.0, repo.updatedExtra["codex_5h_used_percent"])
	require.Equal(t, account.ID, repo.rateLimitedID)
	require.NotNil(t, repo.rateLimitedAt)
	require.Equal(t, account.ID, repo.clearedErrorID)
	require.Equal(t, domain.StatusActive, account.Status)
	require.Empty(t, account.ErrorMessage)
	require.NotNil(t, account.RateLimitResetAt)
}

func TestAccountTestService_OpenAI429BodyOnlyPersistsRateLimitAndClearsStaleError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := newTestContext()

	resetUnix := time.Now().Add(time.Hour).Unix()
	resp := newJSONResponse(http.StatusTooManyRequests, fmt.Sprintf(`{"error":{"type":"usage_limit_reached","message":"limit reached","resets_at":"%d"}}`, resetUnix))

	repo := &openAIAccountTestRepo{}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	account := &domain.Account{
		ID:           77,
		Platform:     domain.PlatformOpenAI,
		Type:         domain.AccountTypeOAuth,
		Status:       domain.StatusError,
		ErrorMessage: "Access forbidden (403): account may be suspended or lack permissions",
		Concurrency:  1,
		Credentials:  map[string]any{"access_token": "test-token"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Equal(t, account.ID, repo.rateLimitedID)
	require.NotNil(t, repo.rateLimitedAt)
	require.Equal(t, account.ID, repo.clearedErrorID)
	require.Equal(t, domain.StatusActive, account.Status)
	require.Empty(t, account.ErrorMessage)
	require.NotNil(t, account.RateLimitResetAt)
	require.Equal(t, resetUnix, account.RateLimitResetAt.Unix())
	require.Empty(t, repo.updatedExtra)
}

func TestAccountTestService_OpenAI429APIKeyKeepsItsOwnState(t *testing.T) {
	repo := &openAIAccountTestRepo{}
	svc := &AccountTestService{accountRepo: repo}
	account := &domain.Account{ID: 82, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Status: domain.StatusError}
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "7200")
	headers.Set("x-codex-primary-window-minutes", "300")
	svc.reconcileOpenAI429State(t.Context(), account, headers, []byte(`{"error":{"type":"usage_limit_reached","plan_type":"free"}}`))
	require.Empty(t, account.GetCredential("plan_type"))
	require.Nil(t, account.RateLimitResetAt)
	require.Zero(t, repo.rateLimitedID)
	require.Zero(t, repo.clearedErrorID)
	require.Equal(t, domain.StatusError, account.Status)
}

func TestAccountTestService_OpenAI429RetryAfterAlonePreservesError(t *testing.T) {
	repo := &openAIAccountTestRepo{}
	svc := &AccountTestService{accountRepo: repo}
	account := &domain.Account{ID: 82, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusError, ErrorMessage: "stale 403"}
	svc.reconcileOpenAI429State(t.Context(), account, http.Header{"Retry-After": {"120"}}, nil)

	require.Equal(t, account.ID, repo.rateLimitedID)
	require.NotNil(t, account.RateLimitResetAt)
	require.WithinDuration(t, time.Now().Add(120*time.Second), *account.RateLimitResetAt, time.Second)
	require.Zero(t, repo.clearedErrorID)
	require.Equal(t, domain.StatusError, account.Status)
	require.Equal(t, "stale 403", account.ErrorMessage)
}

func TestAccountTestService_OpenAI429SyncsObservedPlanType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := newTestContext()

	resetUnix := time.Now().Add(time.Hour).Unix()
	resp := newJSONResponse(http.StatusTooManyRequests, fmt.Sprintf(`{"error":{"type":"usage_limit_reached","message":"limit reached","plan_type":"free","resets_at":%d}}`, resetUnix))

	repo := &openAIAccountTestRepo{}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	account := &domain.Account{
		ID:          81,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token", "plan_type": "plus"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Equal(t, []int64{account.ID}, repo.bulkUpdatedIDs)
	require.Equal(t, "free", repo.bulkUpdatedPayload.Credentials["plan_type"])
	require.Equal(t, "free", account.Credentials["plan_type"])
	require.Equal(t, account.ID, repo.rateLimitedID)
	require.NotNil(t, account.RateLimitResetAt)
	require.Equal(t, resetUnix, account.RateLimitResetAt.Unix())
}

func TestAccountTestService_OpenAI429ActiveAccountDoesNotClearError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := newTestContext()

	resp := newJSONResponse(http.StatusTooManyRequests, `{"error":{"type":"usage_limit_reached","message":"limit reached","resets_in_seconds":3600}}`)

	repo := &openAIAccountTestRepo{}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	account := &domain.Account{
		ID:          78,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Equal(t, account.ID, repo.rateLimitedID)
	require.NotNil(t, repo.rateLimitedAt)
	require.Zero(t, repo.clearedErrorID)
	require.Equal(t, domain.StatusActive, account.Status)
	require.NotNil(t, account.RateLimitResetAt)
}

func TestAccountTestService_OpenAI429WithoutResetSignalDoesNotMutateRuntimeState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := newTestContext()

	resp := newJSONResponse(http.StatusTooManyRequests, `{"error":{"type":"usage_limit_reached","message":"limit reached"}}`)

	repo := &openAIAccountTestRepo{}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	account := &domain.Account{
		ID:           79,
		Platform:     domain.PlatformOpenAI,
		Type:         domain.AccountTypeOAuth,
		Status:       domain.StatusError,
		ErrorMessage: "stale 403",
		Concurrency:  1,
		Credentials:  map[string]any{"access_token": "test-token"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Zero(t, repo.rateLimitedID)
	require.Nil(t, repo.rateLimitedAt)
	require.Zero(t, repo.clearedErrorID)
	require.Equal(t, domain.StatusError, account.Status)
	require.Equal(t, "stale 403", account.ErrorMessage)
	require.Nil(t, account.RateLimitResetAt)
}

func TestAccountTestService_OpenAI401SetsPermanentErrorOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := newTestContext()

	resp := newJSONResponse(http.StatusUnauthorized, `{"error":"bad token"}`)

	repo := &openAIAccountTestRepo{}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}
	account := &domain.Account{
		ID:          80,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token"},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Equal(t, account.ID, repo.setErrorID)
	require.Contains(t, repo.setErrorMsg, "Authentication failed (401)")
	require.Zero(t, repo.rateLimitedID)
	require.Zero(t, repo.clearedErrorID)
	require.Nil(t, account.RateLimitResetAt)
}

func TestAccountTestService_OpenAIAPIKeyResponsesUsesCodexProbeHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := newTestContext()

	resp := newJSONResponse(http.StatusOK, "")
	resp.Body = io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"output_text\":\"pong\"}}\n\n"))
	upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
	svc := &AccountTestService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &domain.Account{
		ID:          95,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://compat-upstream.example/v1",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: true},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	req := upstream.requests[0]
	require.Equal(t, "https://compat-upstream.example/v1/responses", req.URL.String())
	requireOpenAICodexProbeHeaders(t, req.Header)
}

func TestAccountTestService_OpenAIAPIKeyResponsesUnsupportedUsesChatCompletionsPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	upstreamBody := strings.Join([]string{
		`data: {"id":"chatcmpl_test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"pong"},"finish_reason":null}]}`,
		"",
		`data: {"id":"chatcmpl_test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &AccountTestService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &domain.Account{
		ID:          91,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://compat-upstream.example/v1",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: false},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "hello", "")
	require.NoError(t, err)
	require.NotNil(t, upstream.LastReq)
	require.Equal(t, accounttransport.HTTPUpstreamProfileOpenAI, accounttransport.HTTPUpstreamProfileFromContext(upstream.LastReq.Context()))
	require.Equal(t, "https://compat-upstream.example/v1/chat/completions", upstream.LastReq.URL.String())
	require.Equal(t, "Bearer sk-test", upstream.LastReq.Header.Get("Authorization"))
	require.Equal(t, "text/event-stream", upstream.LastReq.Header.Get("Accept"))
	require.Equal(t, "gpt-5.4", gjson.GetBytes(upstream.LastBody, "model").String())
	require.True(t, gjson.GetBytes(upstream.LastBody, "stream").Bool())
	require.Equal(t, "hello", gjson.GetBytes(upstream.LastBody, "messages.0.content").String())
	require.False(t, gjson.GetBytes(upstream.LastBody, "input").Exists())
	body := recorder.Body.String()
	require.Contains(t, body, "pong")
	require.Contains(t, body, "已通过 /v1/chat/completions 验证")
	require.Contains(t, body, `"success":true`)
	require.NotContains(t, body, "当前测试接口仅支持 Responses API 路径")
}

func TestAccountTestService_OpenAIAPIKeyExplicitResponsesUsesCustomPrompt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	upstreamBody := strings.Join([]string{
		`data: {"type":"response.output_text.delta","delta":"pong"}`,
		"",
		`data: {"type":"response.completed"}`,
		"",
	}, "\n")
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &AccountTestService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &domain.Account{
		ID:          95,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://compat-upstream.example/v1",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: false},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "custom responses prompt", gatewaycore.AccountTestModeResponses)
	require.NoError(t, err)
	require.Equal(t, "https://compat-upstream.example/v1/responses", upstream.LastReq.URL.String())
	require.Equal(t, "custom responses prompt", gjson.GetBytes(upstream.LastBody, "input.0.content.0.text").String())
	require.False(t, gjson.GetBytes(upstream.LastBody, "messages").Exists())
	require.Contains(t, recorder.Body.String(), "pong")
	require.Contains(t, recorder.Body.String(), `"success":true`)
}

func TestAccountTestService_OpenAIAPIKeyExplicitChatCompletionsUsesCustomPrompt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	upstreamBody := strings.Join([]string{
		`data: {"id":"chatcmpl_test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"pong"},"finish_reason":null}]}`,
		"",
		`data: {"id":"chatcmpl_test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &AccountTestService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &domain.Account{
		ID:          96,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://compat-upstream.example/v1",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: true},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "custom chat prompt", gatewaycore.AccountTestModeChatCompletions)
	require.NoError(t, err)
	require.Equal(t, "https://compat-upstream.example/v1/chat/completions", upstream.LastReq.URL.String())
	require.Equal(t, "custom chat prompt", gjson.GetBytes(upstream.LastBody, "messages.0.content").String())
	require.False(t, gjson.GetBytes(upstream.LastBody, "input").Exists())
	require.Contains(t, recorder.Body.String(), "pong")
	require.Contains(t, recorder.Body.String(), `"success":true`)
}

func TestAccountTestService_OpenAIChatCompletionsPathReturns4xx(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	upstream := &testutil.HttpUpstreamRecorder{Resp: newJSONResponse(http.StatusBadRequest, `{"error":{"message":"bad request"}}`)}
	svc := &AccountTestService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &domain.Account{
		ID:          92,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://compat-upstream.example",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: false},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Equal(t, "https://compat-upstream.example/v1/chat/completions", upstream.LastReq.URL.String())
	require.Contains(t, err.Error(), "Chat Completions API (/v1/chat/completions) returned 400")
	require.Contains(t, recorder.Body.String(), "/v1/chat/completions")
	require.NotContains(t, recorder.Body.String(), `"success":true`)
}

func TestAccountTestService_OpenAIChatCompletionsPathTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	upstream := &testutil.HttpUpstreamRecorder{Err: context.DeadlineExceeded}
	svc := &AccountTestService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &domain.Account{
		ID:          93,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://compat-upstream.example",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: false},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Equal(t, "https://compat-upstream.example/v1/chat/completions", upstream.LastReq.URL.String())
	require.Contains(t, err.Error(), "Chat Completions API (/v1/chat/completions) request failed")
	require.Contains(t, err.Error(), context.DeadlineExceeded.Error())
	require.Contains(t, recorder.Body.String(), "/v1/chat/completions")
	require.NotContains(t, recorder.Body.String(), `"success":true`)
}

func TestAccountTestService_OpenAIChatCompletionsPathRejectsNonJSONStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, recorder := newTestContext()

	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: not-json\n\n")),
	}}
	svc := &AccountTestService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &domain.Account{
		ID:          94,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://compat-upstream.example",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: false},
	}

	err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
	require.Error(t, err)
	require.Equal(t, "https://compat-upstream.example/v1/chat/completions", upstream.LastReq.URL.String())
	require.Contains(t, err.Error(), "Invalid Chat Completions response from /v1/chat/completions")
	require.Contains(t, recorder.Body.String(), "/v1/chat/completions")
	require.NotContains(t, recorder.Body.String(), `"success":true`)
}

func TestAccountTestService_OfficialOpenAIAPIKeyResponsesUsesStandardRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, baseURL := range []string{"", "https://api.openai.com/v1"} {
		t.Run(baseURL, func(t *testing.T) {
			ctx, _ := newTestContext()
			resp := newJSONResponse(http.StatusOK, "data: {\"type\":\"response.completed\",\"response\":{\"output_text\":\"pong\"}}\n\n")
			upstream := &queuedHTTPUpstream{responses: []*http.Response{resp}}
			svc := &AccountTestService{httpUpstream: upstream, cfg: &config.Config{}}
			account := &domain.Account{
				Platform:    domain.PlatformOpenAI,
				Type:        domain.AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test", "base_url": baseURL},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesSupported: true},
			}

			require.NoError(t, svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", ""))
			require.Len(t, upstream.requests, 1)
			req := upstream.requests[0]
			require.Equal(t, "https://api.openai.com/v1/responses", req.URL.String())
			require.Equal(t, "Bearer sk-test", req.Header.Get("Authorization"))
			require.NotContains(t, strings.ToLower(req.UserAgent()), "codex")
			for _, key := range []string{"Originator", "Version", "OpenAI-Beta", "X-Codex-Window-ID"} {
				require.Empty(t, req.Header.Get(key), key)
			}
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.Equal(t, "gpt-5.4", gjson.GetBytes(body, "model").String())
			require.True(t, gjson.GetBytes(body, "stream").Bool())
			require.False(t, gjson.GetBytes(body, "instructions").Exists())
		})
	}
}

func TestAccountTestService_OpenAITextProbeRequiresVisibleOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const completed = `data: {"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"pong"}]}]}}`
	const delta = `data: {"type":"response.output_text.delta","delta":"pong"}` + "\n\n"
	const finalText = `data: {"type":"response.output_text.done","text":"pong"}` + "\n\n"
	const empty = `data: {"type":"response.completed","response":{"output":[]}}` + "\n\n"
	for _, tc := range []struct {
		name      string
		responses bool
		body      string
		success   bool
	}{
		{"empty completion", true, empty, false},
		{"empty done", true, `data: {"type":"response.done"}` + "\n\n", false},
		{"only whitespace", true, `data: {"type":"response.output_text.delta","delta":" "}` + "\n\n" + empty, false},
		{"terminal output", true, completed + "\n\n", true},
		{"terminal without newline", true, completed, true},
		{"output text done", true, finalText + empty, true},
		{"output item done", true, `data: {"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_text","text":"pong"}]}}` + "\n\n" + empty, true},
		{"blank done followed by visible item", true, `data: {"type":"response.output_text.done","text":" "}` + "\n\n" + `data: {"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_text","text":"pong"}]}}` + "\n\n" + empty, true},
		{"visible response done", true, delta + `data: {"type":"response.done","response":{"output_text":"pong"}}` + "\n\n", true},
		{"incomplete after content", true, delta + `data: {"type":"response.incomplete"}`, false},
		{"failed done after content", true, delta + `data: {"type":"response.done","response":{"status":"failed"}}` + "\n\n", false},
		{"stream and terminal", true, delta + finalText + completed + "\n\n", true},
		{"failure after content", true, delta + `data: {"type":"response.failed","response":{"error":{"message":"failed"}}}` + "\n\n", false},
		{"chat bare done", false, "data: [DONE]\n\n", false},
		{"chat role only", false, `data: {"choices":[{"delta":{"role":"assistant"},"finish_reason":"stop"}]}` + "\n\n", false},
		{"chat terminal message", false, `data: {"choices":[{"message":{"content":"pong"},"finish_reason":"stop"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, rec := newTestContext()
			upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK, tc.body)}}
			svc := &AccountTestService{httpUpstream: upstream, cfg: &config.Config{}}
			account := &domain.Account{ID: 95, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Concurrency: 1,
				Credentials: map[string]any{"api_key": "test-key", "base_url": "https://compat-upstream.example/v1"},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesSupported: tc.responses},
			}
			err := svc.TestOpenAIAccountConnection(ctx, account, "gpt-5.4", "", "")
			require.Len(t, upstream.requests, 1)
			if tc.success {
				require.NoError(t, err)
				require.Equal(t, 1, strings.Count(rec.Body.String(), `"text":"pong"`), rec.Body.String())
				require.Contains(t, rec.Body.String(), `"success":true`)
			} else {
				require.Error(t, err)
				require.Contains(t, rec.Body.String(), `"type":"error"`)
				require.NotContains(t, rec.Body.String(), `"success":true`)
			}
		})
	}
}
