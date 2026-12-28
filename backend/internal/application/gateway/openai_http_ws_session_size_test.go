package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Size admission must be evaluated against the actual WS frame after a
// proven checkpoint delta is planned, not against the client's repeated full
// history. This pure regression keeps the intended transport invariant small
// and does not allocate the production 128 MiB OAuth budget in a test.
func TestHTTPWSSessionDeltaFrameCanStaySmallWhenHistoryIsLarge(t *testing.T) {
	largeText := strings.Repeat("history-", 128*1024)
	firstBody := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"` + largeText + `"}]}`)
	first, err := PlanHTTPWSSessionTurn(firstBody, "scope-size", 7, nil)
	require.NoError(t, err)
	checkpoint, ok, err := CompleteHTTPWSSessionTurn(first, "resp_size_one", json.RawMessage(`[{"type":"message","role":"assistant","content":"ok"}]`))
	require.NoError(t, err)
	require.True(t, ok)

	secondBody := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"` + largeText + `"},{"type":"message","role":"assistant","content":"ok"},{"type":"message","role":"user","content":"next"}]}`)
	plan, err := PlanHTTPWSSessionTurn(secondBody, "scope-size", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	require.Equal(t, "resp_size_one", plan.PreviousResponseID)
	require.Len(t, gjsonInputItems(t, plan.Payload), 1)
	// The planned WS frame is the delta, not the repeated full history.
	require.Less(t, int64(len(plan.Payload)), int64(len(secondBody)/100))
	require.True(t, openaiws.OpenAIWSHTTPFullInputBody(secondBody))
}

// The full-session path must measure the planned outbound frame, not the
// client's repeated history. A large completed response can make the next
// HTTP request exceed the effective upstream budget while its delta remains
// small; only a genuinely large new item should fall back to HTTP.
func TestHTTPWSSessionForwardUsesDeltaSizeForRouting(t *testing.T) {
	const effectiveLimit = int64(900 * 1024)
	const announcedLimit = effectiveLimit + openaiws.OpenAIWSUpstreamMessageLimitMargin
	const seedBytes = 700 * 1024
	const answerBytes = 250 * 1024
	const nextBytes = 950 * 1024

	largeSeed := `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("s", seedBytes) + `"}]}`
	largeAnswer := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + strings.Repeat("a", answerBytes) + `"}]}`
	smallNext := `{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}`
	largeNext := `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("n", nextBytes) + `"}]}`

	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_size_forward_1", "["+largeAnswer+"]"),
		httpWSSessionFlowCompleted("resp_size_forward_2", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	dialer.results[0].headers = openAIWSSizeLimitHeader(announcedLimit)
	openaiws.RecordOpenAIWSUpstreamMessageLimit(account.ID, openAIWSSizeLimitHeader(announcedLimit))
	t.Cleanup(func() { openaiws.RecordOpenAIWSUpstreamMessageLimit(account.ID, nil) })
	httpUpstream.Resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_size_forward_http\",\"model\":\"gpt-5.6\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n",
		)),
	}

	firstBody := httpWSSessionFlowRequest("["+largeSeed+"]", "")
	secondBody := httpWSSessionFlowRequest("["+largeSeed+","+largeAnswer+","+smallNext+"]", "")
	thirdBody := httpWSSessionFlowRequest("["+largeSeed+","+largeAnswer+","+smallNext+","+largeNext+"]", "")
	require.Less(t, int64(len(firstBody)), effectiveLimit)
	require.Greater(t, int64(len(secondBody)), effectiveLimit)
	require.Greater(t, int64(len(largeNext)), effectiveLimit)

	first, _ := forwardHTTPWSSessionFlowTurn(t, svc, account, firstBody)
	second, _ := forwardHTTPWSSessionFlowTurn(t, svc, account, secondBody)
	require.True(t, first.OpenAIWSMode)
	require.True(t, second.OpenAIWSMode)
	require.Empty(t, httpUpstream.Requests, "a large repeated history must not force HTTP when its delta is small")

	payloads := conn.payloads()
	require.Len(t, payloads, 2)
	require.Equal(t, "resp_size_forward_1", gjson.GetBytes(payloads[1], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 1)
	require.JSONEq(t, smallNext, gjson.GetBytes(payloads[1], "input.0").Raw)

	thirdCtx, thirdRecorder := newHTTPWSSessionFlowContext()
	third, err := svc.Forward(t.Context(), thirdCtx, account, thirdBody)
	require.NoError(t, err)
	require.NotNil(t, third)
	require.False(t, third.OpenAIWSMode)
	require.Contains(t, thirdRecorder.Body.String(), "resp_size_forward_http")
	require.Len(t, httpUpstream.Requests, 1, "only the oversized delta should fall back to HTTP")
	require.Greater(t, len(httpUpstream.LastBody), int(effectiveLimit))
	require.Equal(t, 1, dialer.callCount(), "size fallback must not evict or redial the healthy session socket")
}

func openAIWSSizeLimitHeader(limit int64) http.Header {
	header := http.Header{}
	header.Set(openaiws.OpenAIWSMaxMessageBytesHeader, strconv.FormatInt(limit, 10))
	return header
}

func gjsonInputItems(t *testing.T, payload []byte) []json.RawMessage {
	t.Helper()
	var body struct {
		Input []json.RawMessage `json:"input"`
	}
	require.NoError(t, json.Unmarshal(payload, &body))
	return body.Input
}
