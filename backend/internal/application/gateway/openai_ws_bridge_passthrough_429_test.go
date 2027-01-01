package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func runWSHTTPBridge429Case(t *testing.T, turn int, stream string, writeErr func([]byte) error) (*openAIWSRateLimitSignalRepo, [][]byte, error) {
	t.Helper()
	const request = `{"type":"response.create","model":"gpt-5","input":"hi"}`
	svc, account, _, upstream := newHTTPWSSessionFlowFixture(t)
	c, _ := newHTTPWSSessionFlowContext()
	upstream.Resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}
	repo := &openAIWSRateLimitSignalRepo{}
	svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	writes := make([][]byte, 0, 3)
	_, err := svc.proxyOpenAIWSHTTPBridgeTurn(t.Context(), c, account, "fixture", []byte(request), len(request),
		"gpt-5", "", "", "", "", turn, func(frame []byte) error {
			writes = append(writes, append([]byte(nil), frame...))
			if writeErr != nil {
				return writeErr(frame)
			}
			return nil
		})
	return repo, writes, err
}

func TestWSHTTPBridge429RecordedBeforeAndAfterOutput(t *testing.T) {
	const delta = `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
	const bare = `data: {"type":"error","error":{"code":"rate_limit_exceeded"}}` + "\n\n"
	const failed = `data: {"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}}` + "\n\n"
	const bareWithReset = `data: {"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}` + "\n\n"
	const failedWithoutReset = `data: {"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded"}}}` + "\n\n"
	for _, tc := range []struct {
		name       string
		stream     string
		wantFail   bool
		wantReset  bool
		wantWrites int
	}{
		{"before_output", failed, true, true, 0},
		{"after_output", delta + bare + failed, false, true, 2},
		{"bare_reset_then_terminal", delta + bareWithReset + failedWithoutReset, false, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, writes, err := runWSHTTPBridge429Case(t, 1, tc.stream, nil)
			var failure *domain.UpstreamFailoverError
			if tc.wantFail {
				require.ErrorAs(t, err, &failure)
			} else {
				require.NotErrorAs(t, err, &failure)
			}
			require.Len(t, writes, tc.wantWrites)
			if tc.wantWrites > 0 {
				require.Equal(t, "response.output_text.delta", gjson.GetBytes(writes[0], "type").String())
				require.Equal(t, "response.failed", gjson.GetBytes(writes[1], "type").String())
				require.Equal(t, "resp_limit", gjson.GetBytes(writes[1], "response.id").String())
				require.Equal(t, tc.wantReset, gjson.GetBytes(writes[1], "response.error.resets_in_seconds").Exists())
			}
			require.Empty(t, repo.rateLimitCalls)
			require.Equal(t, []string{"gpt-5"}, repo.modelRateLimitCalls)
			require.WithinDuration(t, time.Now().Add(2*time.Hour), repo.modelResetAt, 2*time.Second)
		})
	}
}

func TestWSHTTPBridge429NoMessageOnlyReplay(t *testing.T) {
	const message = `{"type":"error","error":{"message":"rate_limit"}}`
	repo, writes, err := runWSHTTPBridge429Case(t, 2, "data: "+message+"\n\n", nil)
	var failure *domain.UpstreamFailoverError
	require.NotErrorAs(t, err, &failure)
	require.NotEmpty(t, writes)
	require.Empty(t, repo.rateLimitCalls)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestWSHTTPBridge429AfterMeteredMetadata(t *testing.T) {
	const stream = "data: " + `{"type":"codex.response.metadata","usage":{"total_tokens":2}}` + "\n\n" +
		"data: " + `{"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"quota_exceeded"}}}` + "\n\n"
	_, writes, err := runWSHTTPBridge429Case(t, 1, stream, nil)
	var failure *domain.UpstreamFailoverError
	require.NotErrorAs(t, err, &failure)
	require.Len(t, writes, 2)
}

func TestWSPassthrough429AfterMeteredMetadata(t *testing.T) {
	upstream := newStagedPassthroughConn()
	cfg := passthroughLifecycleConfig()
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	svc := newPassthroughLifecycleService(cfg, upstream)
	account := passthroughLifecycleAccount()
	account.Type = domain.AccountTypeOAuth
	account.Credentials = map[string]any{"access_token": "oauth-token"}
	account.Extra = map[string]any{"openai_oauth_responses_websockets_v2_mode": domain.OpenAIWSIngressModePassthrough}
	server, _ := startPassthroughLifecycleServer(t, t.Context(), svc, account)
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	requirePassthroughUpstreamWrite(t, upstream, time.Second)
	const metadata = `{"type":"codex.response.metadata","usage":{"total_tokens":2}}`
	const failure = `{"type":"error","error":{"code":"quota_exceeded"}}`
	upstream.Send(metadata)
	upstream.Send(failure)
	for _, want := range []string{metadata, failure} {
		frame, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
		require.NoError(t, err)
		require.JSONEq(t, want, string(frame))
	}
}

func TestWSPassthrough429PairedErrorsOncePerTurn(t *testing.T) {
	upstream := newStagedPassthroughConn()
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
	repo := &openAIWSRateLimitSignalRepo{}
	svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server, done := startPassthroughLifecycleServer(t, ctx, svc, passthroughLifecycleAccount())
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	for i, id := range []string{"resp_first", "resp_second"} {
		if i > 0 {
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"again"}`)))
		}
		requirePassthroughUpstreamWrite(t, upstream, time.Second)
		for _, frame := range []string{
			`{"type":"response.output_text.delta","response_id":"` + id + `","delta":"partial"}`,
			`{"type":"error","error":{"code":"rate_limit_exceeded"}}`,
			`{"type":"response.failed","response":{"id":"` + id + `","error":{"code":"rate_limit_exceeded"}}}`,
		} {
			upstream.Send(frame)
			_, _, err := client.Read(ctx)
			require.NoError(t, err)
		}
	}
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.Len(t, repo.rateLimitCalls, 2)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestWSPassthroughBareStatus429BeforeOutputFailsOverOnce(t *testing.T) {
	upstream := newStagedPassthroughConn()
	repo := &openAIWSRateLimitSignalRepo{}
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
	svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server, done := startPassthroughLifecycleServer(t, ctx, svc, passthroughLifecycleAccount())
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	requirePassthroughUpstreamWrite(t, upstream, time.Second)

	upstream.Send(`{"type":"error","error":{"status_code":429}}`)
	select {
	case err := <-done:
		var failure *domain.UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, http.StatusTooManyRequests, failure.StatusCode)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.Len(t, repo.rateLimitCalls, 1)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestWSHTTPBridge429KeepsLongestModelResetAcrossOutput(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","response_id":"resp_limit","delta":"partial"}`
	const bare60 = `{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":60}}`
	const bare7200 = `{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}`
	const failedRetry60 = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded","headers":{"retry-after":"60"}}}}`
	const failedRetry7200 = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded","headers":{"retry-after":"7200"}}}}`
	for _, tc := range []struct {
		name   string
		stream string
	}{
		{"reset60_then_retry7200", "data: " + delta + "\n\ndata: " + bare60 + "\n\ndata: " + failedRetry7200 + "\n\n"},
		{"reset7200_then_retry60", "data: " + delta + "\n\ndata: " + bare7200 + "\n\ndata: " + failedRetry60 + "\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, writes, err := runWSHTTPBridge429Case(t, 1, tc.stream, nil)
			require.NoError(t, err)
			require.Len(t, writes, 2)
			require.Equal(t, "response.output_text.delta", gjson.GetBytes(writes[0], "type").String())
			require.Equal(t, "partial", gjson.GetBytes(writes[0], "delta").String())
			require.Equal(t, "response.failed", gjson.GetBytes(writes[1], "type").String())
			require.Equal(t, "resp_limit", gjson.GetBytes(writes[1], "response.id").String())
			require.Empty(t, repo.rateLimitCalls)
			require.Equal(t, []string{"gpt-5"}, repo.modelRateLimitCalls)
			require.WithinDuration(t, time.Now().Add(2*time.Hour), repo.modelResetAt, 2*time.Second)
		})
	}
}

func TestWSPassthrough429ClearsPendingLimitOnSuccessTerminal(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","response_id":"resp_limit","delta":"partial"}`
	const bare = `{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}`
	for _, tc := range []struct {
		name     string
		terminal string
	}{
		{"completed", "response.completed"},
		{"done", "response.done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := newStagedPassthroughConn()
			repo := &openAIWSRateLimitSignalRepo{}
			svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
			svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			server, done := startPassthroughLifecycleServer(t, ctx, svc, passthroughLifecycleAccount())
			defer server.Close()
			client := dialPassthroughLifecycleClient(t, server)
			defer func() { _ = client.CloseNow() }()
			requirePassthroughUpstreamWrite(t, upstream, time.Second)

			terminal := `{"type":"` + tc.terminal + `","response":{"id":"resp_limit","status":"completed"}}`
			for _, want := range []string{delta, bare, terminal} {
				upstream.Send(want)
				_, got, err := client.Read(ctx)
				require.NoError(t, err)
				require.JSONEq(t, want, string(got))
			}
			require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.Empty(t, repo.rateLimitCalls)
			require.Empty(t, repo.modelRateLimitCalls)
		})
	}
}

func TestWSHTTPBridge429RetainsPendingModelResetOnTerminalEdgeCases(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","response_id":"resp_limit","delta":"partial"}`
	const bare7200 = `{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}`
	const bareNoReset = `{"type":"error","error":{"code":"rate_limit_exceeded"}}`
	const failedNoReset = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded"}}}`
	const failedEmpty = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed"}}`
	for _, tc := range []struct {
		name       string
		streamTail string
		writeError bool
	}{
		{"continuous_bare_then_failed", bare7200 + "\n\ndata: " + bareNoReset + "\n\ndata: " + failedNoReset + "\n\n", false},
		{"empty_failed_terminal", bare7200 + "\n\ndata: " + failedEmpty + "\n\n", false},
		{"client_write_timeout", bare7200 + "\n\ndata: " + failedNoReset + "\n\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := "data: " + delta + "\n\ndata: " + tc.streamTail
			repo, writes, err := runWSHTTPBridge429Case(t, 1, stream, func(frame []byte) error {
				if tc.writeError && gjson.GetBytes(frame, "type").String() == "response.failed" {
					return context.DeadlineExceeded
				}
				return nil
			})
			if tc.writeError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.NotEmpty(t, writes)
			require.Equal(t, "response.output_text.delta", gjson.GetBytes(writes[0], "type").String())
			require.Equal(t, "partial", gjson.GetBytes(writes[0], "delta").String())
			require.Len(t, repo.modelRateLimitCalls, 1)
			require.Equal(t, "gpt-5", repo.modelRateLimitCalls[0])
			require.Empty(t, repo.rateLimitCalls)
			require.WithinDuration(t, time.Now().Add(2*time.Hour), repo.modelResetAt, 2*time.Second)
		})
	}
}

func TestWSHTTPBridgeSecondTurnNumeric429FailoverOnly(t *testing.T) {
	const event = `{"type":"error","status":429,"error":{"message":"limited"}}`
	const requestTurn = 2
	repo, writes, err := runWSHTTPBridge429Case(t, requestTurn, "data: "+event+"\n\n", nil)
	var failoverErr *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	require.Empty(t, writes)
	require.Len(t, repo.rateLimitCalls, 1)
	require.Empty(t, repo.modelRateLimitCalls)
}
