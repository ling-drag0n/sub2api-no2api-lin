package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSHTTPBridgeLocalWarmup(t *testing.T) {
	cfg := passthroughLifecycleConfig()
	cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 5
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_real", "[]") + "\n\n")),
	}}
	svc := newPassthroughLifecycleService(cfg, nil)
	svc.httpUpstream = upstream
	svc.openaiWSStateStore = openaiws.NewOpenAIWSStateStore(nil)
	account := passthroughLifecycleAccount()
	account.Extra["openai_apikey_responses_websockets_v2_mode"] = domain.OpenAIWSIngressModeHTTPBridge
	var results []*domain.OpenAIForwardResult
	var models []string
	var checked []byte
	hooks := &openaiws.OpenAIWSIngressHooks{
		MapRequestModel: func(_ int, model string) (string, error) {
			models = append(models, model)
			return "gpt-5.6", nil
		},
		BeforeRequest: func(_ int, body []byte, _ string) error {
			checked = body
			return nil
		},
		AfterTurn: func(_ int, result *domain.OpenAIForwardResult, _ error) {
			results = append(results, result)
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	server, serverErr := startPassthroughLifecycleServer(t, ctx, svc, account, hooks)
	defer server.Close()
	client := dialPassthroughLifecycleClientWithPayload(t, server, []byte(`{"type":"response.create","model":"public-model","generate":false,"input":[],"instructions":"retain"}`))
	defer func() { _ = client.CloseNow() }()

	created := mustReadPassthroughFrame(t, client, ctx)
	completed := mustReadPassthroughFrame(t, client, ctx)
	id := gjson.GetBytes(created, "response.id").Str
	require.True(t, strings.HasPrefix(id, "resp_sub2api_prewarm_"))
	require.Equal(t, "response.created", gjson.GetBytes(created, "type").Str)
	require.Equal(t, "in_progress", gjson.GetBytes(created, "response.status").Str)
	require.Equal(t, "public-model", gjson.GetBytes(created, "response.model").Str)
	require.Equal(t, "response.completed", gjson.GetBytes(completed, "type").Str)
	require.Equal(t, id, gjson.GetBytes(completed, "response.id").Str)
	require.Equal(t, "completed", gjson.GetBytes(completed, "response.status").Str)
	require.JSONEq(t, `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`, gjson.GetBytes(completed, "response.usage").Raw)

	writeWSFrame(t, client, []byte(fmt.Sprintf(`{"type":"response.create","input":"hello","previous_response_id":%q}`, id)))
	require.Equal(t, "resp_real", gjson.GetBytes(mustReadPassthroughFrame(t, client, ctx), "response.id").Str)
	_ = client.Close(coderws.StatusNormalClosure, "done")
	select {
	case err := <-serverErr:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.Len(t, results, 2)
	require.Nil(t, results[0])
	require.NotNil(t, results[1])
	require.Equal(t, "resp_real", results[1].RequestID)
	require.Equal(t, []string{"public-model", "public-model"}, models)
	require.Equal(t, "retain", gjson.GetBytes(checked, "instructions").Str)
	require.False(t, gjson.GetBytes(checked, "previous_response_id").Exists())
	require.Len(t, upstream.Requests, 1)
	require.Equal(t, "hello", gjson.GetBytes(upstream.LastBody, "input").Str)
	require.Equal(t, "gpt-5.6", gjson.GetBytes(upstream.LastBody, "model").Str)
	require.False(t, gjson.GetBytes(upstream.LastBody, "generate").Exists())
	owner, err := svc.openaiWSStateStore.GetResponseAccount(ctx, 0, id)
	require.NoError(t, err)
	require.Zero(t, owner)
}

func TestOpenAIWSHTTPWarmupGuards(t *testing.T) {
	var w openAIWSHTTPWarmup
	for _, raw := range []string{
		`{"generate":true,"generate":false}`,
		`{"generate":"false"}`,
		`{"generate":false,"input":[null]}`,
		`{"generate":false,"input":[],"input":[1]}`,
		`{"generate":false,"previous_response_id":"resp_foreign"}`,
		`{"generate":false,"conversation":"conv_foreign"}`,
		`{"generate":false,"prompt":{"id":"test"}}`,
		`{"generate":false,"tools":[{"type":"a","type":"b"}]}`,
	} {
		handled, err := w.accept([]byte(raw), "model", 1, nil)
		require.True(t, handled, raw)
		require.ErrorIs(t, err, ErrOpenAIWSUnsupportedWarmup, raw)
	}
	handled, err := w.accept([]byte(`{"generate":false}`), "model", 2, nil)
	require.True(t, handled)
	require.ErrorIs(t, err, ErrOpenAIWSUnsupportedWarmup)
	handled, err = w.accept([]byte(`{"generate":true}`), "model", 1, nil)
	require.False(t, handled)
	require.NoError(t, err)
	_, err = w.accept([]byte(`{"generate":false}`), "model", 1, func([]byte) error { return io.ErrClosedPipe })
	require.ErrorIs(t, err, io.ErrClosedPipe)
}

func TestOpenAIWSHTTPWarmupDefaultsOneFrameOnly(t *testing.T) {
	var w openAIWSHTTPWarmup
	source := []byte(`{"generate":false,"input":null,"prompt":null,"instructions":"old","metadata":{"n":9007199254740993}}`)
	handled, err := w.accept(source, "model", 1, func([]byte) error { return nil })
	require.True(t, handled)
	require.NoError(t, err)
	_, err = w.nextFrame([]byte(`{"input":[],"input":[1]}`), 0)
	require.ErrorIs(t, err, ErrOpenAIWSUnsupportedWarmup)
	_, err = w.nextFrame([]byte(`{}`), 10)
	var closeErr *openaiws.OpenAIWSClientCloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusMessageTooBig, closeErr.StatusCode())
	next, err := w.nextFrame([]byte(`{"instructions":"new","previous_response_id":"resp_foreign"}`), 1024)
	require.NoError(t, err)
	require.Equal(t, "new", gjson.GetBytes(next, "instructions").Str)
	require.Equal(t, "resp_foreign", gjson.GetBytes(next, "previous_response_id").Str)
	require.Equal(t, "9007199254740993", gjson.GetBytes(next, "metadata.n").Raw)
	for _, field := range []string{"generate", "input", "prompt"} {
		require.False(t, gjson.GetBytes(next, field).Exists(), field)
	}
	next, err = w.nextFrame([]byte(`{}`), 1024)
	require.NoError(t, err)
	require.Equal(t, "{}", string(next))
}
