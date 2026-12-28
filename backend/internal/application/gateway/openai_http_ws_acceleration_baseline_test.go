package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// This is the pre-full-session baseline: the existing HTTP→WS acceleration
// intentionally accepts only the first turn. A request carrying
// previous_response_id remains on HTTP/SSE, so a second HTTP request does not
// reuse the first upstream WebSocket connection.
func TestHTTPWSSSEAccelerationBaselineOnlyFirstTurn(t *testing.T) {
	conn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.completed","response":{"id":"resp_baseline_1","model":"gpt-5.6","usage":{"input_tokens":4,"output_tokens":2}}}`),
	}}
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{conn: conn, status: http.StatusSwitchingProtocols}}}
	httpUpstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_baseline_2\",\"model\":\"gpt-5.6\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n",
		)),
	}}
	svc, account, firstCtx, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)

	first, err := svc.Forward(context.Background(), firstCtx, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"first"}`))
	require.NoError(t, err)
	require.NotNil(t, first)
	require.True(t, first.OpenAIWSMode)
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.writes, 1)

	secondRecorder := httptest.NewRecorder()
	secondCtx, _ := gin.CreateTestContext(secondRecorder)
	secondCtx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	secondCtx.Request.Header.Set("User-Agent", "http-ws-acceleration-fixture/1.0")
	SetOpenAIClientTransport(secondCtx, OpenAIClientTransportHTTP)

	second, err := svc.Forward(context.Background(), secondCtx, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"previous_response_id":"resp_baseline_1","input":"second"}`))
	require.NoError(t, err)
	require.NotNil(t, second)
	require.False(t, second.OpenAIWSMode)
	require.Equal(t, 1, dialer.callCount(), "the baseline must not open another or reuse the first WS for a continuation turn")
	require.Len(t, httpUpstream.Requests, 1, "the continuation turn currently goes through HTTP/SSE")
}
