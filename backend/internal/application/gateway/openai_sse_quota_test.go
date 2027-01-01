//go:build unit

package gateway

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAIStreamTerminalQuotaClassification(t *testing.T) {
	for _, quota := range []string{"usage_limit_reached", "insufficient_quota", "quota_exceeded"} {
		for _, field := range []string{"type", "code"} {
			t.Run(field+"/"+quota, func(t *testing.T) {
				value := strings.ToUpper(quota)
				payload := []byte(`{"type":"response.failed","response":{"error":{"` + field + `":" ` + value + ` "}}}`)
				require.Equal(t, http.StatusTooManyRequests, OpenAIStreamFailedEventSemanticStatus(payload, "Quota exhausted"))
				require.Equal(t, quota, openAIStreamQuotaCode(payload))
			})
		}
	}
}

func TestOpenAIStreamQuotaClassificationKeepsExplicitCodePrecedence(t *testing.T) {
	for _, payload := range []string{
		`{"type":"response.failed","response":{"error":{"type":"insufficient_quota","code":"credit_balance_exhausted"}}}`,
		`{"type":"response.failed","response":{"error":{"type":"quota_exceeded","code":"server_error"}}}`,
		`{"type":"response.failed","response":{"error":{"code":"quota_exceeded","code":"unrelated"}}}`,
	} {
		require.Equal(t, http.StatusBadGateway, OpenAIStreamFailedEventSemanticStatus([]byte(payload), "Quota exhausted"))
		require.Empty(t, openAIStreamQuotaCode([]byte(payload)))
	}
	require.Equal(t, http.StatusTooManyRequests, OpenAIStreamFailedEventSemanticStatus(
		[]byte(`{"type":"response.failed","response":{"error":{"type":"server_error","code":"rate_limit_exceeded"}}}`), ""))
	require.Equal(t, http.StatusBadGateway,
		OpenAIStreamFailedEventSemanticStatus([]byte(`{"type":"response.failed","response":{"error":{"message":"rate_limit reached"}}}`), ""))
	require.False(t, openAIStreamFailedEventShouldFailover(
		[]byte(`{"type":"response.failed","response":{"error":{"message":"rate_limit reached"}}}`), "rate_limit reached"))
}

func runQuotaSSE(t *testing.T, passthrough, pool bool, events ...string) (*openAIWSRateLimitSignalRepo, string, error) {
	t.Helper()
	c, recorder := newOpenAIUpstreamErrorTestContext(t)
	repo := &openAIWSRateLimitSignalRepo{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, rateLimitService: scheduler.NewRateLimitService(repo, nil, nil, nil, nil)}
	account := &domain.Account{ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
	if pool {
		account.Credentials = map[string]any{"pool_mode": true, "pool_mode_retry_status_codes": []any{float64(429)}}
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + strings.Join(events, "\n\ndata: ") + "\n\n")),
	}
	var err error
	if passthrough {
		_, err = svc.handleStreamingResponsePassthrough(t.Context(), resp, c, account, time.Now(), "gpt-5", "gpt-5")
	} else {
		_, err = svc.handleStreamingResponse(t.Context(), resp, c, account, time.Now(), "gpt-5", "gpt-5")
	}
	return repo, recorder.Body.String(), err
}

func TestOpenAIStreamTerminalQuota(t *testing.T) {
	for _, pass := range []bool{false, true} {
		for _, quota := range []string{"usage_limit_reached", "insufficient_quota", "quota_exceeded"} {
			for _, field := range []string{"type", "code"} {
				t.Run(fmt.Sprintf("pass=%t/%s/%s", pass, field, quota), func(t *testing.T) {
					detail := `"type":"` + quota + `"`
					if field == "code" {
						detail = `"type":"server_error","code":" ` + strings.ToUpper(quota) + ` "`
					}
					failed := `{"type":"response.failed","response":{"status":"failed","error":{` + detail + `,"message":"Quota exhausted"}}}`
					repo, output, err := runQuotaSSE(t, pass, false, failed)
					var failure *domain.UpstreamFailoverError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, http.StatusTooManyRequests, failure.StatusCode)
					require.True(t, failure.StreamUsageLimitReached)
					require.Empty(t, output)
					require.Len(t, repo.rateLimitCalls, 1)
					require.Empty(t, repo.modelRateLimitCalls)

					_, _, err = runQuotaSSE(t, pass, true, failed)
					require.ErrorAs(t, err, &failure)
					require.False(t, failure.RetryableOnSameAccount)

					repo, output, err = runQuotaSSE(t, pass, false, `{"type":"response.output_text.delta","delta":"partial"}`, failed)
					require.Error(t, err)
					require.NotErrorAs(t, err, &failure)
					require.Contains(t, output, "partial")
					require.Len(t, repo.rateLimitCalls, 1)
				})
			}
		}
	}
}

func TestOpenAIStreamBareQuota(t *testing.T) {
	const bare = `{"type":"error","error":{"type":"quota_exceeded","resets_in_seconds":7200}}`
	const failed = `{"type":"response.failed","response":{"status":"failed","error":{"type":"insufficient_quota","resets_in_seconds":60}}}`
	for _, pass := range []bool{false, true} {
		for _, terminal := range []string{"response.completed", "response.done"} {
			t.Run(fmt.Sprintf("pass=%t/%s", pass, terminal), func(t *testing.T) {
				completed := `{"type":"` + terminal + `","response":{"id":"resp_ok","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":3}}}`
				repo, output, err := runQuotaSSE(t, pass, false, bare, completed)
				require.NoError(t, err)
				require.Contains(t, output, terminal)
				require.NotContains(t, output, "quota_exceeded")
				require.Empty(t, repo.rateLimitCalls)
				require.Empty(t, repo.modelRateLimitCalls)
			})
		}
		for _, events := range [][]string{{bare}, {bare, "[DONE]"}, {bare, failed}, {bare, `{"type":"response.failed","response":{"status":"failed"}}`}} {
			t.Run(fmt.Sprintf("pass=%t/failed", pass), func(t *testing.T) {
				repo, output, err := runQuotaSSE(t, pass, false, events...)
				var failure *domain.UpstreamFailoverError
				require.ErrorAs(t, err, &failure)
				require.Equal(t, http.StatusTooManyRequests, failure.StatusCode)
				require.True(t, failure.StreamUsageLimitReached)
				require.Empty(t, output)
				require.Empty(t, repo.rateLimitCalls)
				require.Equal(t, []string{"gpt-5"}, repo.modelRateLimitCalls)
				require.WithinDuration(t, time.Now().Add(2*time.Hour), repo.modelResetAt, 2*time.Second)
			})
		}
		for _, tc := range []struct{ name, preamble, ending string }{
			{"prior-usage", `{"type":"codex.response.metadata","usage":{"total_tokens":2}}`, failed},
			{"prior-tool-eof", `{"type":"response.in_progress","response":{"output":[{"type":"function_call","name":"f"}]}}`, bare},
		} {
			t.Run(fmt.Sprintf("pass=%t/%s", pass, tc.name), func(t *testing.T) {
				_, output, err := runQuotaSSE(t, pass, false, tc.preamble, tc.ending)
				var failure *domain.UpstreamFailoverError
				require.Error(t, err)
				require.NotErrorAs(t, err, &failure)
				require.Contains(t, output, "response.failed")
			})
		}
		t.Run(fmt.Sprintf("pass=%t/partial-eof", pass), func(t *testing.T) {
			repo, output, err := runQuotaSSE(t, pass, false, `{"type":"response.output_text.delta","delta":"partial"}`, bare)
			var failure *domain.UpstreamFailoverError
			require.Error(t, err)
			require.NotErrorAs(t, err, &failure)
			require.Contains(t, output, "partial")
			require.Contains(t, output, "response.failed")
			require.Contains(t, output, "quota_exceeded")
			require.Equal(t, []string{"gpt-5"}, repo.modelRateLimitCalls)
		})
		t.Run(fmt.Sprintf("pass=%t/metered", pass), func(t *testing.T) {
			metered := `{"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":4,"output_tokens":2},"error":{"code":"quota_exceeded"}}}`
			repo, output, err := runQuotaSSE(t, pass, false, metered)
			var failure *domain.UpstreamFailoverError
			require.Error(t, err)
			require.NotErrorAs(t, err, &failure)
			require.Contains(t, output, "response.failed")
			require.Len(t, repo.rateLimitCalls, 1)
		})
	}
}
