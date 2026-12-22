package protocol

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAI429ResetTimeRespectsRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name, retry, body string
		want              time.Duration
	}{
		{"uncapped seconds", "120", "", 120 * time.Second},
		{"longer than body", "90", `{"error":{"type":"usage_limit_reached","resets_in_seconds":30}}`, 90 * time.Second},
		{"shorter than body", "10", `{"error":{"type":"usage_limit_reached","resets_in_seconds":120}}`, 120 * time.Second},
		{"stream hint", "", `{"response":{"error":{"headers":{"retry-after-ms":12500}}}}`, 12500 * time.Millisecond},
		{"invalid hint", "invalid", "", 0},
		{"expired hint", "Wed, 21 Oct 2015 07:28:00 GMT", "", 0},
		{"expired reset", "", `{"error":{"type":"rate_limit_exceeded","resets_at":1}}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{}
			headers.Set("Retry-After", tc.retry)
			headers.Set("x-codex-primary-used-percent", "20")
			headers.Set("x-codex-primary-reset-after-seconds", "86400")
			before := time.Now()
			got := OpenAI429ResetTime(headers, []byte(tc.body))
			if tc.want == 0 {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.False(t, got.Before(before.Add(tc.want)))
			require.False(t, got.After(time.Now().Add(tc.want)))
		})
	}
}

func TestOpenAI429ResetTimeUsesLatestActiveDeadline(t *testing.T) {
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "120")
	headers.Set("x-codex-primary-window-minutes", "10080")
	headers.Set("x-codex-secondary-used-percent", "100")
	headers.Set("x-codex-secondary-reset-after-seconds", "180")
	headers.Set("x-codex-secondary-window-minutes", "300")
	headers.Set("Retry-After", "10")
	got := OpenAI429ResetTime(headers, nil)
	require.NotNil(t, got)
	require.WithinDuration(t, time.Now().Add(180*time.Second), *got, time.Second)

	body := []byte(`{"error":{"type":"usage_limit_reached","resets_in_seconds":300}}`)
	got = OpenAI429ResetTime(headers, body)
	require.NotNil(t, got)
	require.WithinDuration(t, time.Now().Add(300*time.Second), *got, time.Second)

	until := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	headers.Set("Retry-After", until.Format(http.TimeFormat))
	got = OpenAI429ResetTime(headers, body)
	require.NotNil(t, got)
	require.False(t, got.Before(until))
	require.WithinDuration(t, until, *got, time.Second)
}

func TestOpenAIFailureCircuitRetryAfterOnlyExtendsConfirmedReset(t *testing.T) {
	headers := http.Header{"Retry-After": {"600"}}
	require.Nil(t, OpenAIFailureCircuitResetAt(nil, http.StatusTooManyRequests, headers, nil, time.Now()))
	body := []byte(`{"error":{"type":"usage_limit_reached","resets_in_seconds":120}}`)
	got := OpenAIFailureCircuitResetAt(nil, http.StatusTooManyRequests, headers, body, time.Now())
	require.NotNil(t, got)
	require.WithinDuration(t, time.Now().Add(600*time.Second), *got, time.Second)
}
