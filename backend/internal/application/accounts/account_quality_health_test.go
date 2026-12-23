//go:build unit

package accounts

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type probeHealthRepo struct {
	openAIAccountTestRepo
	authError, cooldown, limitedModel string
	reset, overloaded                 time.Time
}

func (r *probeHealthRepo) SetOpenAIOAuthErrorIfCredentialsUnchanged(_ context.Context, _ int64, _ map[string]any, _ *int64, msg string) (bool, error) {
	r.authError = msg
	return true, nil
}

func (r *probeHealthRepo) SetQualityProbeCooldown(_ context.Context, a *domain.Account, change scheduler.QualityProbeCooldown) (bool, error) {
	r.reset = change.Until
	switch {
	case change.Model != "":
		r.limitedModel = change.Model
	case change.Kind == scheduler.ProbeRateLimit:
		r.rateLimitedID = a.ID
	case change.Kind == scheduler.ProbeOverload:
		r.overloaded = change.Until
	default:
		r.cooldown = change.Reason
	}
	return true, nil
}

func probeHealthFixture(response *http.Response) (*AccountTestService, *domain.Account, *probeHealthRepo) {
	account := &domain.Account{
		ID: 7, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive,
		Credentials: map[string]any{"access_token": "test", "refresh_token": "refresh"},
	}
	repo := &probeHealthRepo{}
	repo.AccountsByID = map[int64]*domain.Account{account.ID: account}
	cfg := &config.Config{}
	cfg.RateLimit.OAuth401CooldownMinutes = 3
	return &AccountTestService{
		accountRepo: repo, cfg: cfg, httpUpstream: &queuedHTTPUpstream{responses: []*http.Response{response}},
		probeHealth: scheduler.NewQualityProbeHealth(scheduler.NewRateLimitService(repo, nil, cfg, nil, nil), repo),
	}, account, repo
}

func TestQualityProbeUpstreamHealth(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		label  string
		action string
	}{
		{"revoked", 401, `{"error":{"code":"token_revoked","message":"private"}}`, "401: token_revoked", "auth"},
		{"invalidated", 401, `{"detail":{"code":"token_invalidated"}}`, "401: token_invalidated", "auth"},
		{"workspace", 402, `{"error":{"code":"deactivated_workspace"}}`, "402: deactivated_workspace", "auth"},
		{"refresh", 401, `{"error":{"code":"token_expired","message":"private"}}`, "401: token_expired", "cooldown"},
		{"generic unauthorized", 401, `{"error":{"message":"private"}}`, "401", "cooldown"},
		{"ip denied", 401, `{"error":{"type":"ip_not_authorized"}}`, "401", ""},
		{"wrong scope", 401, `{"error":{"code":"insufficient_scope"}}`, "401: insufficient_scope", ""},
		{"billing", 402, `{"error":{"message":"private"}}`, "402", ""},
		{"invalid model", 400, `{"error":{"message":"The model 'private' is not supported"}}`, "400: model_not_supported", ""},
		{"unknown code", 500, `{"error":{"code":"private","message":"private"}}`, "500", ""},
		{"overload", 529, `{"error":{"message":"private"}}`, "529", "overload"},
		{"no reset", 429, `{"error":{"message":"private"}}`, "429", "model_limit"},
		{"no reset SSE", 200, "data: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\"}\n\n", "429: rate_limit_exceeded", "model_limit"},
		{"failed SSE", 200, "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"token_revoked\",\"message\":\"private\"}}}\n\n", "401: token_revoked", "auth"},
		{"done with error", 200, "data: {\"type\":\"response.done\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"token_expired\"}}}\n\n", "401: token_expired", "cooldown"},
		{"error SSE", 200, "data: {\"type\":\"error\",\"code\":\"deactivated_workspace\",\"message\":\"private\"}\n\n", "402: deactivated_workspace", "auth"},
		{"unknown SSE", 200, "data: {\"type\":\"error\",\"error\":{\"message\":\"401 token_revoked private\"}}\n\n", "stream error", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, account, repo := probeHealthFixture(newJSONResponse(tc.status, tc.body))
			result, err := svc.RunQualityTestBackground(t.Context(), account.ID, "gpt-5.4", "question", "default")
			require.NoError(t, err)
			require.Equal(t, "failed", result.Status)
			require.Contains(t, result.ErrorMessage, tc.label)
			require.NotContains(t, result.ErrorMessage+repo.authError+repo.cooldown, "private")
			require.Equal(t, tc.action == "auth", repo.authError != "")
			require.Equal(t, tc.action == "cooldown", repo.cooldown != "")
			if tc.action == "cooldown" {
				require.WithinDuration(t, time.Now().Add(3*time.Minute), repo.reset, 5*time.Second)
			}
			require.Zero(t, repo.rateLimitedID)
			if tc.action == "model_limit" {
				require.Equal(t, "gpt-5.4", repo.limitedModel)
				require.WithinDuration(t, time.Now().Add(scheduler.DefaultRateLimit429CooldownSeconds*time.Second), repo.reset, 2*time.Second)
			}
			require.Equal(t, tc.action == "overload", repo.overloaded.After(time.Now()))
			require.Zero(t, repo.setErrorID, "探针必须走条件写，不能覆盖并发重新授权")
			require.Zero(t, repo.clearedErrorID)
		})
	}
}

func TestQualityProbeUnauthorizedWithoutRefreshToken(t *testing.T) {
	for _, tc := range []struct {
		code   string
		reauth bool
	}{
		{"", true}, {"token_expired", true}, {"ip_not_authorized", false}, {"insufficient_scope", false},
	} {
		svc, account, repo := probeHealthFixture(newJSONResponse(401, `{"error":{"code":"`+tc.code+`","message":"private"}}`))
		account.Credentials["refresh_token"] = " "
		result, err := svc.RunQualityTestBackground(t.Context(), account.ID, "gpt-5.4", "question", "default")
		require.NoError(t, err)
		require.Equal(t, "failed", result.Status)
		require.Empty(t, repo.cooldown, tc.code)
		require.Equal(t, tc.reauth, repo.authError != "", tc.code)
		require.NotContains(t, repo.authError, "private")
	}
}

func TestQualityProbeGeminiRateLimitAcrossHTTPAndStream(t *testing.T) {
	const body = `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"private"}}`
	for _, response := range []*http.Response{newJSONResponse(429, body), newJSONResponse(200, "data: "+body+"\n\n")} {
		svc, account, repo := probeHealthFixture(response)
		account.Platform, account.Type = domain.PlatformGemini, domain.AccountTypeAPIKey
		account.Credentials = map[string]any{"api_key": "test", "base_url": "https://upstream.example"}
		result, err := svc.RunQualityTestBackground(t.Context(), account.ID, "gemini-3-flash", "question", "default")
		require.NoError(t, err)
		require.Equal(t, "API returned 429", result.ErrorMessage)
		require.Equal(t, account.ID, repo.rateLimitedID)
		require.Empty(t, repo.authError)
	}
}

func TestQualityProbeModelCooldownUsesMappedModelOnce(t *testing.T) {
	for _, route := range []string{"responses", "chat", "oauth", "chat-stream", "response-stream"} {
		t.Run(route, func(t *testing.T) {
			body := `{"error":{"type":"usage_limit_reached","resets_at":2147483647,"message":"private"}}`
			resp := newJSONResponse(429, body)
			if route == "chat-stream" {
				resp = newJSONResponse(200, "data: "+body+"\n\n")
			} else if route == "response-stream" {
				resp = newJSONResponse(200, `data: {"type":"error","code":"usage_limit_reached","resets_at":2147483647}`+"\n\n")
			}
			svc, account, repo := probeHealthFixture(resp)
			if route != "oauth" && route != "response-stream" {
				account.Type = domain.AccountTypeAPIKey
				account.Credentials = map[string]any{"api_key": "test", "base_url": "https://upstream.example"}
				account.Extra = map[string]any{openai_compat.ExtraKeyResponsesSupported: route == "responses"}
			}
			account.Credentials["model_mapping"] = map[string]any{"alias": "gpt-5.4", "gpt-5.4": "must-not-remap"}
			result, err := svc.RunQualityTestBackground(t.Context(), account.ID, "alias", "question", "default")
			require.NoError(t, err)
			require.Equal(t, "API returned 429: usage_limit_reached", result.ErrorMessage)
			require.Equal(t, "gpt-5.4", repo.limitedModel)
			require.Equal(t, int64(2147483647), repo.reset.Unix())
			require.Zero(t, repo.rateLimitedID)
			require.Zero(t, repo.clearedErrorID)
		})
	}
}

func TestQualityProbeHonorsExplicitTemporaryRuleWithoutSavingBody(t *testing.T) {
	svc, account, repo := probeHealthFixture(newJSONResponse(402, `{"error":{"message":"limit keyword private"}}`))
	account.Credentials["temp_unschedulable_enabled"] = true
	account.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
		"error_code": 402, "keywords": []any{"limit keyword"}, "scope": "model", "duration_minutes": 4,
	}}
	result, err := svc.RunQualityTestBackground(t.Context(), account.ID, "gpt-5.4", "question", "default")
	require.NoError(t, err)
	require.Equal(t, "API returned 402", result.ErrorMessage)
	require.Equal(t, "gpt-5.4", repo.limitedModel)
	require.WithinDuration(t, time.Now().Add(4*time.Minute), repo.reset, 5*time.Second)
	require.Empty(t, repo.authError)
}

func TestQualityProbeDefersWhenModelRemovedWhileQueued(t *testing.T) {
	svc, account, _ := probeHealthFixture(nil)
	account.Credentials["model_mapping"] = map[string]any{"only-remaining": "gpt-5.4"}
	result, err := svc.RunQualityTestBackground(t.Context(), account.ID, "removed", "question", "default")
	require.ErrorIs(t, err, errQualityProbeDeferred)
	require.Nil(t, result)
	require.Empty(t, svc.httpUpstream.(*queuedHTTPUpstream).requests)
}

func TestQualityProbeDefersWhenAccountReauthorizedWhileQueued(t *testing.T) {
	monitor, repo, _, settings := newProbeFixture()
	test, _, _ := probeHealthFixture(nil)
	monitor.accountTestSvc = test
	repo.accounts[0].Credentials = map[string]any{"access_token": "old"}
	rows := []appsettings.AccountInspectionAccountResult{{}}
	require.NoError(t, monitor.runQualityMonitoring(t.Context(), repo.accounts, rows, settings, time.Now()))
	require.Equal(t, "skipped", rows[0].QualityPhase)
	require.Empty(t, test.httpUpstream.(*queuedHTTPUpstream).requests)
	require.Empty(t, repo.accounts[0].Extra)
}

func TestQualityProbeCombinesPartialUsageFromBothStages(t *testing.T) {
	const body = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"21\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"
	first, second := newJSONResponse(200, body), newJSONResponse(200, body)
	first.Header.Set("x-codex-primary-window-minutes", "10080")
	first.Header.Set("x-codex-primary-used-percent", "88")
	second.Header.Set("x-codex-secondary-window-minutes", "300")
	second.Header.Set("x-codex-secondary-used-percent", "24")
	svc, account, _ := probeHealthFixture(first)
	upstream := svc.httpUpstream.(*queuedHTTPUpstream)
	upstream.responses = append(upstream.responses, second)
	target := &QualityProbeTarget{Account: *account, RequestedModel: "gpt-5.4", MappedModel: "gpt-5.4"}
	ctx := context.WithValue(t.Context(), qualityProbeTargetKey{}, target)
	for _, prompt := range []string{"question", "drawing"} {
		result, err := svc.RunQualityTestBackground(ctx, account.ID, target.RequestedModel, prompt, "default")
		require.NoError(t, err)
		require.Equal(t, "success", result.Status)
	}
	require.EqualValues(t, 88, target.UsageUpdates["codex_7d_used_percent"])
	require.EqualValues(t, 24, target.UsageUpdates["codex_5h_used_percent"])
}

func TestQualityDrawingFirstOutputRequiresVisibleContent(t *testing.T) {
	svc := &AccountTestService{}
	for _, tc := range []struct {
		name   string
		read   func(*gin.Context, io.Reader) error
		frame  string
		output bool
	}{
		{"chat role", svc.processOpenAIChatCompletionsStream, `{"choices":[{"delta":{"role":"assistant"}}]}`, false},
		{"chat reasoning", svc.processOpenAIChatCompletionsStream, `{"choices":[{"delta":{"reasoning_content":"thinking"}}]}`, false},
		{"chat content", svc.processOpenAIChatCompletionsStream, `{"choices":[{"delta":{"content":"<svg"}}]}`, true},
		{"response tool", svc.processOpenAIStream, `{"type":"response.function_call_arguments.delta","delta":"{}"}`, false},
		{"response whitespace", svc.processOpenAIStream, `{"type":"response.output_text.delta","delta":"\n"}`, false},
		{"response text", svc.processOpenAIStream, `{"type":"response.output_text.delta","delta":"<svg"}`, true},
		{"gemini thought", svc.processGeminiStream, `{"candidates":[{"content":{"parts":[{"text":"thinking","thought":true}]}}]}`, false},
		{"gemini output", svc.processGeminiStream, `{"candidates":[{"content":{"parts":[{"text":"<svg"}]}}]}`, true},
		{"gemini image", svc.processGeminiStream, `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"QUJD"}}]}}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cleanup := qualityStageContext(t.Context(), "stage2", 30)
				defer cleanup()
				c, _ := newTestContext()
				c.Request = c.Request.WithContext(withQualityProbe(ctx, "default"))
				// 只喂首帧。截断流会报错，但只有真正的答题内容才能解除无输出计时器。
				require.Error(t, tc.read(c, strings.NewReader("data: "+tc.frame+"\n\n")))
				time.Sleep(31 * time.Second)
				require.Equal(t, tc.output, ctx.Err() == nil)
				if !tc.output {
					require.ErrorIs(t, context.Cause(ctx), context.DeadlineExceeded)
					require.Equal(t, "Quality probe timeout", qualityProbeLocalError(ctx, "Stream read error: context canceled"))
				}
			})
		})
	}
}

func TestQualityProbeSkipsDeferredAndDoesNotRetryRequestFailureAsDrawing(t *testing.T) {
	for _, deferred := range []bool{true, false} {
		monitor, repo, _, settings := newProbeFixture()
		settings.Stage2Enabled = true
		test, account, _ := probeHealthFixture(newJSONResponse(401, `{"error":{"code":"token_revoked"}}`))
		monitor.accountTestSvc = test
		repo.accounts[0].Credentials = account.Credentials
		if deferred {
			until := time.Now().Add(time.Minute)
			account.OverloadUntil = &until
		}
		rows := []appsettings.AccountInspectionAccountResult{{}}
		require.NoError(t, monitor.runQualityMonitoring(t.Context(), repo.accounts, rows, settings, time.Now()))
		row := rows[0]
		require.Empty(t, repo.actions)
		require.Zero(t, row.QualityConsecutiveFailures)
		require.Zero(t, row.QualityConsecutivePasses)
		if deferred {
			require.Equal(t, "skipped", row.QualityPhase)
			require.Equal(t, "skipped", row.QualityStage2Status)
			state := appsettings.AccountQualityRunState{Results: rows}
			updateQualityProgress(&state)
			require.Equal(t, 1, state.Progress.Completed)
			require.Zero(t, state.Summary.Inspected)
			require.Empty(t, repo.accounts[0].Extra)
			require.Empty(t, test.httpUpstream.(*queuedHTTPUpstream).requests)
		} else {
			require.Equal(t, "error", row.QualityAnswerOutcome)
			require.Equal(t, "stage1: API returned 401: token_revoked", row.QualityError)
			require.Equal(t, "skipped", row.QualityStage2Status)
			require.Len(t, repo.accounts[0].Extra[accountQualityHistoryExtraKey], 1)
			require.Len(t, test.httpUpstream.(*queuedHTTPUpstream).requests, 1)
		}
	}
}

func TestQueuedQualityProbeRetriesNew429OnceAfterExistingHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, _, q := queuedProbeFixture(t)
		probe.responses = []string{"21"}
		_, err := svc.RunNow(t.Context(), "manual")
		require.NoError(t, err)
		time.Sleep(2 * time.Minute)
		limited := func() *http.Response {
			resp := newJSONResponse(429, `{"error":{"code":"rate_limit_exceeded"}}`)
			resp.Header.Set("Retry-After", "20")
			return resp
		}
		test, account, health := probeHealthFixture(limited())
		svc.accountTestSvc = test
		upstream := test.httpUpstream.(*queuedHTTPUpstream)
		upstream.responses = append(upstream.responses, limited())
		a := &repo.accounts[0]
		account.Credentials["_token_version"] = time.Now().UnixMilli()
		a.Credentials = account.Credentials
		ScheduleNewAccountProbe(t.Context(), q, a)
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, upstream.requests, 1)
		require.Equal(t, time.Now().Add(20*time.Second).UTC(), health.reset.UTC())
		ScheduleNewAccountProbe(t.Context(), q, a) // 授权同步重放，须保留原来的补测。
		require.Equal(t, health.reset.UTC(), q[a.ID])
		time.Sleep(19 * time.Second)
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, upstream.requests, 1)
		time.Sleep(time.Second)
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, upstream.requests, 2)
		require.Empty(t, q, "连续请求失败回到正常巡检，避免短周期循环")
		require.Empty(t, repo.actions)
		require.Equal(t, "error", latestQualityEntry(a.Extra)["answer_outcome"])
		failures, passes, _ := qualityCounters(a.Extra)
		require.Zero(t, failures)
		require.Equal(t, 1, passes)

		// 新授权第一次遇到 429 不继承旧凭据的连续请求错误。
		account.Credentials["_token_version"] = time.Now().UnixMilli()
		upstream.responses = append(upstream.responses, limited())
		ScheduleNewAccountProbe(t.Context(), q, a)
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, upstream.requests, 3)
		require.Equal(t, time.Now().Add(20*time.Second).UTC(), q[a.ID])
	})
}

func TestQueuedQualityProbeDoesNotCountTextAgainAfterDrawing429(t *testing.T) {
	svc, repo, _, settings, q := queuedProbeFixture(t)
	settings.Stage2Enabled = true
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	const answer = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"21\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"
	test, account, health := probeHealthFixture(newJSONResponse(200, answer))
	svc.accountTestSvc = test
	upstream := test.httpUpstream.(*queuedHTTPUpstream)
	upstream.responses = append(upstream.responses, newJSONResponse(429, "{}"))
	a := &repo.accounts[0]
	a.Credentials = account.Credentials
	ScheduleNewAccountProbe(t.Context(), q, a)
	require.NoError(t, svc.runQueuedProbes())
	require.Len(t, upstream.requests, 2)
	require.False(t, health.reset.IsZero())
	require.Empty(t, q)
	require.Equal(t, "passed", latestQualityEntry(a.Extra)["answer_outcome"])
}

func TestQueuedQualityProbeRechecksLateCooldownWithoutHistory(t *testing.T) {
	svc, repo, _, _, q := queuedProbeFixture(t)
	test, current, _ := probeHealthFixture(nil)
	svc.accountTestSvc = test
	a := &repo.accounts[0]
	a.Credentials = current.Credentials
	until := time.Now().UTC().Add(10 * time.Second)
	current.OverloadUntil = &until
	ScheduleNewAccountProbe(t.Context(), q, a)
	require.NoError(t, svc.runQueuedProbes())
	require.Empty(t, test.httpUpstream.(*queuedHTTPUpstream).requests)
	require.Empty(t, a.Extra)
	require.Equal(t, until, q[a.ID])
}
