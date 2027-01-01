package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/tlsfingerprint"
	"github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const wsOverloadedMessage = "Our servers are currently overloaded. Please try again later."

type wsReplayFailoverUpstream struct {
	mu       sync.Mutex
	calls    map[int64]int
	bodies   map[int64][][]byte
	overload bool
	usage    chan *service.UsageLog
}

func (u *wsReplayFailoverUpstream) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var source io.Reader = req.Body
	if req.Header.Get("Content-Encoding") == "zstd" {
		decoder, err := zstd.NewReader(req.Body)
		if err != nil {
			return nil, err
		}
		defer decoder.Close()
		source = decoder
	}
	body, err := io.ReadAll(source)
	if err != nil {
		return nil, err
	}
	u.calls[accountID]++
	u.bodies[accountID] = append(u.bodies[accountID], body)
	n := u.calls[accountID]
	sse := func(id string) *http.Response {
		output := `[{"id":"msg_` + id + `","type":"message","role":"assistant","content":[{"type":"output_text","text":"ok-` + id + `"}]}]`
		if id == "resp_stored_2" {
			output = `[{"type":"function_call","name":"check","call_id":"call_stored","arguments":"{}"}]`
		}
		if gjson.GetBytes(body, "input.1.type").Str == "compaction_trigger" {
			output = `[{"type":"compaction","encrypted_content":"` + strings.Repeat("x", 2<<20) + `"}]`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				`data: {"type":"response.completed","response":{"id":"` + id + `","output":` + output + `,"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n",
			)),
		}
	}
	if accountID == 9921 {
		switch n {
		case 1:
			return sse("resp_f1_seed"), nil
		case 2:
			return sse("resp_f1_turn1"), nil
		default:
			if u.overload && n == 3 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}, "Retry-After-Ms": {"1600"}},
					Body: io.NopCloser(strings.NewReader(
						"event: keepalive\ndata: {\"type\":\"keepalive\"}\n\n" +
							"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_rejected\"}}\n\n" +
							"event: error\ndata: {\"error\":{\"message\":\"" + wsOverloadedMessage + "\"}}\n\n")),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "Retry-After": []string{"600"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached"}}`)),
			}, nil
		}
	}
	if accountID == 9934 {
		return sse("resp_stored_" + strconv.Itoa(n)), nil
	}
	return sse("resp_f1_replayed"), nil
}

func (u *wsReplayFailoverUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestOpenAIResponsesWebSocket_CurrentTurnReplayAfterContinuationIsNotRejected(t *testing.T) {
	runWSCurrentTurnFailover(t, false)
}

func TestOpenAIResponsesWebSocket_CurrentTurnOverloadRetry(t *testing.T) {
	runWSCurrentTurnFailover(t, true)
}

func TestOpenAIResponsesWebSocket_HTTPBridgeRejectsUnknownParentEvenWithFullInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}}
	accounts := []service.Account{{
		ID: 9922, Name: "http-bridge-oauth", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 5,
		Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct"},
		Extra: map[string]any{
			"openai_oauth_responses_websockets_v2_enabled": true,
			"openai_oauth_responses_websockets_v2_mode":    service.OpenAIWSIngressModeHTTPBridge,
			domain.OpenAIHTTPWSSessionModeExtraKey:         domain.OpenAIHTTPWSSessionModeFullSession,
		},
	}}
	wsURL := newWSReplayServer(t, upstream, accounts)
	for _, input := range []string{`"continue"`, `[{"type":"message","role":"user","content":"seed"},{"type":"message","role":"assistant","content":"answer"},{"type":"message","role":"user","content":"turn1"}]`} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		conn, _, err := coderws.Dial(ctx, wsURL, nil)
		require.NoError(t, err)
		payload := `{"type":"response.create","model":"gpt-5.1","previous_response_id":"resp_unknown","input":` + input + `}`
		require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(payload)))
		_, msg, err := conn.Read(ctx)
		cancel()
		require.NoError(t, err)
		require.Equal(t, "previous_response_not_found", gjson.GetBytes(msg, "error.code").String(), string(msg))
		_ = conn.CloseNow()
	}
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Empty(t, upstream.calls)
}

func TestOpenAIResponsesWebSocket_CacheInputAcrossHandshakeFailover(t *testing.T) {
	var dials atomic.Int32
	reject := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dials.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer reject.Close()

	upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}, usage: make(chan *service.UsageLog, 2)}
	accounts := []service.Account{
		{ID: 9921, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2,
			Credentials: map[string]any{"api_key": "test", "base_url": reject.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeCtxPool}},
		{ID: 9922, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 5,
			Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct"},
			Extra:       map[string]any{"openai_oauth_responses_websockets_v2_mode": service.OpenAIWSIngressModeOff}},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, newWSReplayServer(t, upstream, accounts), nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	send := func(input string) *domain.CacheObservation {
		t.Helper()
		frame := `{"type":"response.create","model":"gpt-5.1","input":` + input + `}`
		require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(frame)))
		_, msg, err := conn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(msg, "type").String(), string(msg))
		return upstream.observationFor(t, 9922)
	}
	// Codex bootstrap 在首次选号前会转成 user 消息，原帧并没有首问。
	first := send(`[{"type":"function_call_output","id":"fco_1","namespace":"codex_app","name":"create_thread","output":"<codex_delegation><source_thread_id>thread-1</source_thread_id><input>inspect</input></codex_delegation>"}]`)
	require.Positive(t, dials.Load())
	require.Empty(t, first.ClientPrefix)
	require.NotEmpty(t, first.Prefix)
	require.Equal(t, "ws_http", first.Transport)
	require.Equal(t, 1, first.AccountSwitches)
	require.Equal(t, "handshake", first.WSFallback)
	second := send(`"next"`)
	require.NotEmpty(t, second.ClientPrefix)
	require.Empty(t, second.WSFallback)
}

func TestOpenAIResponsesWebSocket_FirstDispatchFailoverCanSelectHTTPOnlyAccount(t *testing.T) {
	runWSFirstDispatchFailover(t, 2, true)
}

func runWSFirstDispatchFailover(t *testing.T, maxSwitches int, withBackup bool) *service.OpenAIGatewayService {
	t.Helper()
	// 9921 在第 3 次返回 429。首个候选失败后，仍属于首轮，允许补选 HTTP。
	upstream := &wsReplayFailoverUpstream{calls: map[int64]int{9921: 2}, bodies: map[int64][][]byte{}}
	accounts := []service.Account{
		{ID: 9921, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2,
			Credentials: map[string]any{"api_key": "test"},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeHTTPBridge}},
		{ID: 9934, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2,
			Credentials: map[string]any{"api_key": "test"},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeOff}},
	}
	if !withBackup {
		accounts = accounts[:1]
	}
	url, gatewaySvc := newWSReplayServerWithBudget(t, upstream, accounts, maxSwitches)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, url, nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"hello"}`)))
	_, event, err := conn.Read(ctx)
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Len(t, upstream.bodies[9921], 1)
	if withBackup && maxSwitches > 0 {
		require.NoError(t, err)
		require.Equal(t, "resp_stored_1", gjson.GetBytes(event, "response.id").String(), string(event))
		require.Len(t, upstream.bodies[9934], 1)
	} else {
		require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(err))
		require.Empty(t, upstream.bodies[9934])
	}
	return gatewaySvc
}

func runAPIKeyBridgeContinuation(t *testing.T, wantSwitches int64, first, next string) (*wsReplayFailoverUpstream, string, error) {
	t.Helper()
	enableStickyWeightedScheduler(t)
	upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}}
	account := func(id int64, model, mode string) service.Account {
		return service.Account{
			ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2,
			Credentials: map[string]any{"api_key": "test", "model_mapping": map[string]any{model: model}},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": mode},
		}
	}
	url, svc := newWSReplayServerWithBudget(t, upstream, []service.Account{
		account(9921, "gpt-5.1", service.OpenAIWSIngressModeHTTPBridge),
		account(9934, "gpt-5.2", service.OpenAIWSIngressModeOff),
	}, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, url, nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(3 << 20) // 覆盖超过 2 MiB 换号上限的压缩摘要。
	send := func(frame string) (string, error) {
		t.Helper()
		require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(frame)))
		_, event, err := conn.Read(ctx)
		if err != nil {
			return "", err
		}
		require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String(), string(event))
		return gjson.GetBytes(event, "response.id").String(), nil
	}
	id, err := send(first)
	require.NoError(t, err)
	require.Equal(t, "resp_f1_seed", id)
	id, err = send(next)
	require.Equal(t, wantSwitches, svc.SnapshotOpenAIAccountSchedulerMetrics().AccountSwitchTotal)
	return upstream, id, err
}

func TestOpenAIResponsesWebSocket_BridgeLargeCompaction(t *testing.T) {
	upstream, _, err := runAPIKeyBridgeContinuation(t, 0,
		`{"type":"response.create","model":"gpt-5.1","store":false,"input":[{"role":"user","content":"old"},{"type":"compaction_trigger"}]}`,
		`{"type":"response.create","model":"gpt-5.1","store":false,"previous_response_id":"resp_f1_seed","input":[{"role":"user","content":"next"}]}`)
	require.NoError(t, err)
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Len(t, upstream.bodies[9921], 2)
	input := gjson.GetBytes(upstream.bodies[9921][1], "input")
	require.Equal(t, int64(2), input.Get("#").Int())
	require.Equal(t, "compaction", input.Get("0.type").Str)
	require.Equal(t, "next", input.Get("1.content").Str)
	require.Empty(t, upstream.bodies[9934])
}

func TestOpenAIResponsesWebSocket_PortableBridgeReschedulesBeforeSending(t *testing.T) {
	upstream, id, err := runAPIKeyBridgeContinuation(t, 1,
		`{"type":"response.create","model":"gpt-5.1","tools":[{"type":"function","name":"inspect"}],"input":[{"role":"user","content":"seed"}]}`,
		`{"type":"response.create","model":"gpt-5.2","previous_response_id":"resp_f1_seed","input":[{"role":"user","content":"next"}]}`)
	require.NoError(t, err)
	require.Equal(t, "resp_stored_1", id)
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Len(t, upstream.bodies[9921], 1, "未发送的新轮次不应先在旧账号试错")
	require.Len(t, upstream.bodies[9934], 1)
	frame := gjson.ParseBytes(upstream.bodies[9934][0])
	require.False(t, frame.Get("previous_response_id").Exists())
	require.Equal(t, "gpt-5.2", frame.Get("model").String())
	require.Equal(t, "inspect", frame.Get("tools.0.name").String())
	require.Equal(t, "seed", frame.Get("input.0.content").String())
	require.Equal(t, "ok-resp_f1_seed", frame.Get("input.1.content.0.text").String())
	require.Equal(t, "next", frame.Get("input.2.content").String())
}

func TestOpenAIResponsesWebSocket_BridgeHostedToolHistory(t *testing.T) {
	for _, tool := range []string{`{"type":"web_search"}`, `{"type":"file_search","vector_store_ids":["vs_test"]}`} {
		t.Run(gjson.Get(tool, "type").String(), func(t *testing.T) {
			upstream, id, err := runAPIKeyBridgeContinuation(t, 0,
				`{"type":"response.create","model":"gpt-5.1","store":false,"tools":[`+tool+`],"input":[{"role":"user","content":"seed"}]}`,
				`{"type":"response.create","model":"gpt-5.1","store":false,"previous_response_id":"resp_f1_seed","input":[{"role":"user","content":"next"}]}`)
			require.NoError(t, err)
			require.Equal(t, "resp_f1_turn1", id)
			upstream.mu.Lock()
			defer upstream.mu.Unlock()
			require.Equal(t, map[int64]int{9921: 2}, upstream.calls)
			body := gjson.ParseBytes(upstream.bodies[9921][1])
			require.False(t, body.Get("previous_response_id").Exists())
			input := body.Get("input").Array()
			require.Len(t, input, 3)
			require.Equal(t, "seed", input[0].Get("content").String())
			require.Equal(t, "assistant", input[1].Get("role").String())
			require.Equal(t, "ok-resp_f1_seed", input[1].Get("content.0.text").String())
			require.Equal(t, "next", input[2].Get("content").String())
		})
	}
}

func TestOpenAIResponsesWebSocket_BridgeStoredParent(t *testing.T) {
	const seed = `{"type":"response.create","model":"gpt-5.1","store":true,"input":[{"role":"user","content":"seed"}]}`
	for _, tc := range []struct{ name, store string }{
		{"omitted", ""}, {"explicit false", `"store":false,`}, {"explicit true", `"store":true,`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream, id, err := runAPIKeyBridgeContinuation(t, 0, seed,
				`{"type":"response.create","model":"gpt-5.1",`+tc.store+`"previous_response_id":"resp_f1_seed","input":[{"role":"user","content":"next"}]}`)
			require.NoError(t, err)
			require.Equal(t, "resp_f1_turn1", id)
			upstream.mu.Lock()
			defer upstream.mu.Unlock()
			require.Equal(t, map[int64]int{9921: 2}, upstream.calls)
			body := gjson.ParseBytes(upstream.bodies[9921][1])
			require.Equal(t, "resp_f1_seed", body.Get("previous_response_id").String())
			require.JSONEq(t, `[{"role":"user","content":"next"}]`, body.Get("input").Raw)
		})
	}
	t.Run("unsupported model cannot move stored parent to another account", func(t *testing.T) {
		upstream, _, err := runAPIKeyBridgeContinuation(t, 0, seed,
			`{"type":"response.create","model":"gpt-5.2","previous_response_id":"resp_f1_seed","input":"next"}`)
		require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(err))
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		require.Equal(t, map[int64]int{9921: 1}, upstream.calls)
	})
}

func TestOpenAIResponsesWebSocket_BridgeHistoryBoundaries(t *testing.T) {
	const same = `{"thread_id":"T","session_id":"S","x-codex-window-id":"A"}`
	const nextWindow = `{"thread_id":"T","x-codex-window-id":"B"}`
	const otherThread = `{"thread_id":"U","x-codex-window-id":"A"}`
	for _, kind := range []string{service.AccountTypeOAuth, service.AccountTypeAPIKey} {
		for _, tc := range []struct {
			name, metadata string
			parent         bool
			want           string
		}{
			{"same window", same, true, "continue"},
			{"new cache key", same, true, "continue"},
			{"new session with old parent", `{"session_id":"new","x-codex-window-id":"A"}`, true, "reject"},
			{"new window", nextWindow, true, "reset"},
			{"initial window from handshake", nextWindow, true, "reset"},
			{"new window without parent", nextWindow, false, "reset"},
			{"embedded window", `{"x-codex-turn-metadata":"{\"thread_id\":\"T\",\"window_id\":\"B\"}"}`, true, "reset"},
			{"new window and thread", `{"thread_id":"U","x-codex-window-id":"B"}`, true, "reset"},
			{"new thread with old parent", otherThread, true, "reject"},
			{"thread alias", `{"thread-id":"U"}`, true, "reject"},
			{"nested overrides flat", `{"thread_id":"T","x-codex-turn-metadata":{"thread_id":"U"}}`, true, "reject"},
			{"frame overrides handshake", otherThread, true, "reject"},
			{"independent thread", otherThread, false, "reset"},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}}
				account := service.Account{
					ID: 9921, Platform: service.PlatformOpenAI, Type: kind,
					Status: service.StatusActive, Schedulable: true, Concurrency: 2,
					Credentials: map[string]any{"api_key": "test"},
					Extra:       map[string]any{"openai_" + kind + "_responses_websockets_v2_mode": service.OpenAIWSIngressModeHTTPBridge},
				}
				if kind == service.AccountTypeOAuth {
					if tc.name == "new window" {
						upstream.usage = make(chan *service.UsageLog, 2)
					}
					account.Credentials = map[string]any{"access_token": "tok", "chatgpt_account_id": "acct"}
				}
				accounts := []service.Account{account}
				if tc.want == "reject" {
					// 若错误地发出第二轮，9921 将返回 429，另有可接收重放的账号。
					upstream.calls[9921] = 1
					backup := account
					backup.ID, backup.Priority = 9922, 5
					accounts = append(accounts, backup)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				initial := same
				var opts *coderws.DialOptions
				if tc.name == "initial window from handshake" || tc.name == "frame overrides handshake" {
					initial = "{}"
					opts = &coderws.DialOptions{HTTPHeader: http.Header{"X-Codex-Turn-Metadata": {`{"thread_id":"T","window_id":"A"}`}}}
				}
				conn, _, err := coderws.Dial(ctx, newWSReplayServer(t, upstream, accounts), opts)
				require.NoError(t, err)
				defer func() { _ = conn.CloseNow() }()
				send := func(metadata, extra, input string) (gjson.Result, error) {
					t.Helper()
					frame := `{"type":"response.create","model":"gpt-5.1","store":false,"client_metadata":` + metadata +
						`,` + extra + `"input":[{"role":"user","content":"` + input + `"}]}`
					require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(frame)))
					_, event, err := conn.Read(ctx)
					return gjson.ParseBytes(event), err
				}
				first, err := send(initial, `"prompt_cache_key":"a","tools":[{"type":"function","name":"inspect"}],`, "seed")
				require.NoError(t, err)
				require.NotEmpty(t, first.Get("response.id").String())
				if upstream.usage != nil {
					require.NotEmpty(t, upstream.observationFor(t, account.ID).ClientPrefix)
				}
				reply := first.Get("response.output.0.content.0.text").String()
				require.NotEmpty(t, reply)
				parent := ""
				if tc.parent {
					parent = `"previous_response_id":` + first.Get("response.id").Raw + `,`
				}
				cache := "a"
				if tc.name == "new cache key" {
					cache = "b"
				}
				second, err := send(tc.metadata, parent+`"prompt_cache_key":"`+cache+`",`, "next")
				if upstream.usage != nil {
					require.NoError(t, err)
					obs := upstream.observationFor(t, account.ID)
					require.Empty(t, obs.ClientPrefix, "the original frame still carried a parent")
					require.NotEmpty(t, obs.Prefix, "the bridge reset the window before dispatch")
				}
				upstream.mu.Lock()
				defer upstream.mu.Unlock()
				require.Zero(t, upstream.calls[9922], "cross-thread replay reached a second account")
				if tc.want == "reject" {
					require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(err), second.Raw)
					require.Len(t, upstream.bodies[9921], 1)
					return
				}
				require.NoError(t, err)
				require.Equal(t, "response.completed", second.Get("type").String(), second.Raw)
				require.Len(t, upstream.bodies[9921], 2)
				body := gjson.ParseBytes(upstream.bodies[9921][1])
				require.False(t, body.Get("previous_response_id").Exists())
				input := body.Get("input").Array()
				if tc.want == "continue" {
					require.Len(t, input, 3)
					require.Equal(t, "seed", input[0].Get("content").String())
					require.Equal(t, "assistant", input[1].Get("role").String())
					require.Equal(t, reply, input[1].Get("content.0.text").String())
				} else {
					require.Len(t, input, 1)
					require.NotContains(t, body.Get("tools").Raw, "inspect")
				}
				require.Equal(t, "next", input[len(input)-1].Get("content").String())
			})
		}
	}
}

func TestOpenAIResponsesWebSocket_AutoBridgeSelection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := func(id int64, priority int, mode string) service.Account {
		return service.Account{
			ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: priority,
			Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct"},
			Extra:       map[string]any{"openai_oauth_responses_websockets_v2_mode": mode},
		}
	}
	for _, tc := range []struct {
		name     string
		explicit bool
		parent   string
		wantID   int64
	}{
		{"off is eligible for HTTP only", false, "", 9931},
		{"explicit bridge wins even at lower priority", true, "", 9932},
		{"unbound continuation fails before dispatch", false, "resp_unknown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}}
			accounts := []service.Account{account(9931, 1, service.OpenAIWSIngressModeOff)}
			if tc.explicit {
				accounts = append(accounts, account(9932, 10, service.OpenAIWSIngressModeHTTPBridge))
			}
			wsURL := newWSReplayServer(t, upstream, accounts)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			conn, _, err := coderws.Dial(ctx, wsURL, nil)
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()
			payload := `{"type":"response.create","model":"gpt-5.1","input":"hello"`
			if tc.parent != "" {
				payload += `,"previous_response_id":"` + tc.parent + `"`
			}
			require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(payload+"}")))
			_, event, err := conn.Read(ctx)
			require.NoError(t, err)
			upstream.mu.Lock()
			defer upstream.mu.Unlock()
			if tc.wantID == 0 {
				require.Equal(t, "previous_response_not_found", gjson.GetBytes(event, "error.code").String(), string(event))
				require.Empty(t, upstream.calls)
				return
			}
			require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String(), string(event))
			require.Equal(t, map[int64]int{tc.wantID: 1}, upstream.calls)
		})
	}
}

func TestOpenAIResponsesWebSocket_AutoBridgeStoredAPIKeyReconnect(t *testing.T) {
	upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}}
	wsURL := newWSReplayServer(t, upstream, []service.Account{{
		ID: 9934, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"api_key": "test"},
		Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeOff},
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dial := func(otherUser bool) *coderws.Conn {
		t.Helper()
		opts := &coderws.DialOptions{}
		if otherUser {
			opts.HTTPHeader = http.Header{"X-Test-User": {"other"}}
		}
		conn, _, err := coderws.Dial(ctx, wsURL, opts)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.CloseNow() })
		return conn
	}
	send := func(conn *coderws.Conn, frame string) []byte {
		t.Helper()
		require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(frame)))
		_, event, err := conn.Read(ctx)
		require.NoError(t, err)
		return event
	}
	first := dial(false)
	event := send(first, `{"type":"response.create","model":"gpt-5.1","store":true,"input":"seed"}`)
	require.Equal(t, "resp_stored_1", gjson.GetBytes(event, "response.id").String())
	require.NoError(t, first.Close(coderws.StatusNormalClosure, "done"))

	const next = `{"type":"response.create","model":"gpt-5.1","store":true,"previous_response_id":"resp_stored_1","input":"next"}`
	rejected := dial(true)
	require.NoError(t, rejected.Write(ctx, coderws.MessageText, []byte(next)))
	_, event, err := rejected.Read(ctx)
	require.True(t, coderws.CloseStatus(err) == coderws.StatusPolicyViolation ||
		gjson.GetBytes(event, "error.code").String() == "previous_response_not_found", "unexpected response: %s, err: %v", event, err)

	second := dial(false)
	require.Equal(t, "resp_stored_2", gjson.GetBytes(send(second, next), "response.id").String())
	event = send(second, `{"type":"response.create","model":"gpt-5.1","store":true,"previous_response_id":"resp_stored_2","input":[{"type":"function_call_output","call_id":"call_stored","output":"ok"}]}`)
	require.Equal(t, "resp_stored_3", gjson.GetBytes(event, "response.id").String(), string(event))
	event = send(second, `{"type":"response.create","model":"gpt-5.1","store":false,"previous_response_id":"resp_stored_3","input":[{"role":"user","content":"follow up"}]}`)
	require.Equal(t, "resp_stored_4", gjson.GetBytes(event, "response.id").String())
	event = send(second, `{"type":"response.create","model":"gpt-6.3-astra","store":false,"reasoning":{"effort":"disabled"},"previous_response_id":"resp_stored_4","input":[{"role":"user","content":"continue"}]}`)
	require.Equal(t, "resp_stored_5", gjson.GetBytes(event, "response.id").String())
	event = send(second, `{"type":"response.create","model":"gpt-6.3-astra","store":true,"previous_response_id":"resp_stored_5","input":[{"role":"user","content":"save"}]}`)
	require.Equal(t, "resp_stored_6", gjson.GetBytes(event, "response.id").String())
	event = send(second, `{"type":"response.create","model":"gpt-5.1","store":true,"input":"new topic"}`)
	require.Equal(t, "resp_stored_7", gjson.GetBytes(event, "response.id").String())
	require.NoError(t, second.Close(coderws.StatusNormalClosure, "done"))
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	bodies := upstream.bodies[9934]
	require.Len(t, bodies, 7)
	require.Equal(t, "resp_stored_1", gjson.GetBytes(bodies[1], "previous_response_id").String())
	require.Equal(t, "resp_stored_2", gjson.GetBytes(bodies[2], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(bodies[2], "input").Array(), 1, "do not send replay history with a stored parent")
	require.Equal(t, "resp_stored_3", gjson.GetBytes(bodies[3], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(bodies[3], "input").Array(), 1)
	tail := gjson.ParseBytes(bodies[4])
	require.Equal(t, "resp_stored_3", tail.Get("previous_response_id").String())
	require.Len(t, tail.Get("input").Array(), 3)
	require.Equal(t, "follow up", tail.Get("input.0.content").String())
	require.Equal(t, "ok-resp_stored_4", tail.Get("input.1.content.0.text").String())
	require.Equal(t, "continue", tail.Get("input.2.content").String())
	require.Equal(t, "24h", tail.Get("reasoning.experimental.persistent.deadline").Str)
	save := gjson.ParseBytes(bodies[5])
	require.Equal(t, "resp_stored_3", save.Get("previous_response_id").String())
	require.Len(t, save.Get("input").Array(), 5)
	require.Equal(t, "ok-resp_stored_5", save.Get("input.3.content.0.text").String())
	require.False(t, gjson.GetBytes(bodies[6], "previous_response_id").Exists())
}

func newWSReplayServer(t *testing.T, upstream *wsReplayFailoverUpstream, accounts []service.Account) string {
	t.Helper()
	url, _ := newWSReplayServerWithBudget(t, upstream, accounts, 2)
	return url
}

func newWSReplayServerWithBudget(t *testing.T, upstream *wsReplayFailoverUpstream, accounts []service.Account, maxSwitches int) (string, *service.OpenAIGatewayService) {
	t.Helper()
	groupID := int64(4291)
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	cfg.Gateway.MaxAccountSwitches = maxSwitches
	if upstream.overload {
		cfg.Gateway.StreamKeepaliveInterval = 1
	}

	accountRepo := &openAIWSFailoverHandlerAccountRepoStub{accounts: accounts}
	rateLimitSvc := service.NewRateLimitService(accountRepo, nil, cfg, nil, nil)
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayService(
		accountRepo, &openAIWSUsageHandlerUsageLogRepoStub{created: upstream.usage}, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), rateLimitSvc, billingCacheSvc,
		upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(ctx context.Context, userID int64, maxConcurrency int, requestID string) (bool, error) {
			return true, nil
		},
		acquireAccountSlotFn: func(ctx context.Context, accountID int64, maxConcurrency int, requestID string) (bool, error) {
			return true, nil
		},
	}
	h := &OpenAIGatewayHandler{
		gatewayService:      gatewaySvc,
		billingCacheService: billingCacheSvc,
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
		maxAccountSwitches:  maxSwitches,
	}
	apiKey := &service.APIKey{
		ID: 1891, GroupID: &groupID,
		User:  &service.User{ID: 1791, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive},
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		key := apiKey
		if c.GetHeader("X-Test-User") == "other" {
			key = &service.APIKey{ID: 1892, GroupID: &groupID, Group: apiKey.Group, User: &service.User{ID: 1792, Status: service.StatusActive}}
		}
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})
		c.Next()
	})
	router.GET("/openai/v1/responses", h.ResponsesWebSocket)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/openai/v1/responses", gatewaySvc
}

func (u *wsReplayFailoverUpstream) observationFor(t *testing.T, accountID int64) *domain.CacheObservation {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case log := <-u.usage:
			if log.AccountID == accountID {
				require.NotNil(t, log.CacheObservation, "inbound: %v", log.InboundEndpoint)
				return log.CacheObservation
			}
		case <-timeout:
			t.Fatalf("missing usage for account %d", accountID)
		}
	}
}

func runWSCurrentTurnFailover(t *testing.T, overload bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}, overload: overload, usage: make(chan *service.UsageLog, 4)}

	accounts := []service.Account{
		{
			ID: 9921, Name: "f1-apikey", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 0,
			Credentials: map[string]any{"api_key": "sk-a", "base_url": "http://127.0.0.1:1"},
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModeHTTPBridge,
			},
		},
		{
			ID: 9922, Name: "f1-oauth", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 5,
			Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct"},
			Extra: map[string]any{
				"openai_oauth_responses_websockets_v2_enabled": true,
				"openai_oauth_responses_websockets_v2_mode":    service.OpenAIWSIngressModeHTTPBridge,
			},
		},
	}
	wsURL := newWSReplayServer(t, upstream, accounts)

	var pings atomic.Int32
	dial := func() *coderws.Conn {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		c, _, err := coderws.Dial(ctx, wsURL, &coderws.DialOptions{OnPingReceived: func(context.Context, []byte) bool {
			pings.Add(1)
			return true
		}})
		require.NoError(t, err)
		return c
	}
	write := func(c *coderws.Conn, s string) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		require.NoError(t, c.Write(ctx, coderws.MessageText, []byte(s)))
	}
	readUntilTerminal := func(c *coderws.Conn) ([]byte, error) {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, msg, err := c.Read(ctx)
			cancel()
			if err != nil {
				return nil, err
			}
			require.NotContains(t, string(msg), "resp_rejected")
			require.NotContains(t, string(msg), wsOverloadedMessage)
			switch gjson.GetBytes(msg, "type").String() {
			case "response.completed", "error", "response.failed":
				return msg, nil
			}
		}
	}

	// 非存储型续接必须保留产生响应的连接，不能靠重连丢弃父 ID。
	c1 := dial()
	defer func() { _ = c1.CloseNow() }()
	write(c1, `{"type":"response.create","model":"gpt-5.1","tools":[{"type":"function","name":"inspect"}],"input":[{"type":"message","role":"user","content":"seed"}]}`)
	msg, err := readUntilTerminal(c1)
	require.NoError(t, err)
	require.Equal(t, "resp_f1_seed", gjson.GetBytes(msg, "response.id").String(), string(msg))
	write(c1, `{"type":"response.create","model":"gpt-5.1","previous_response_id":"resp_f1_seed","input":[{"type":"message","role":"user","content":"turn1"}]}`)
	msg, err = readUntilTerminal(c1)
	require.NoError(t, err)
	require.Equal(t, "resp_f1_turn1", gjson.GetBytes(msg, "response.id").String(), string(msg))

	// Turn 2 fails on 9921 with 429 -> current-turn failover replay on 9922.
	pings.Store(0)
	write(c1, `{"type":"response.create","model":"gpt-5.1","previous_response_id":"resp_f1_turn1","input":[{"type":"message","role":"user","content":"turn2"}]}`)
	msg, err = readUntilTerminal(c1)
	require.NoError(t, err, "connection closed instead of replaying on replacement account")
	require.Equal(t, "response.completed", gjson.GetBytes(msg, "type").String(), string(msg))
	require.Equal(t, "resp_f1_replayed", gjson.GetBytes(msg, "response.id").String())

	// 客户端只发了带 parent 的增量；换号重放的完整历史只属于出站侧。
	obs := upstream.observationFor(t, 9922)
	require.Empty(t, obs.ClientPrefix)
	require.Empty(t, obs.ClientTools)
	require.NotEmpty(t, obs.Prefix)
	require.NotEmpty(t, obs.Tools)
	require.Equal(t, "full", obs.Mode)

	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	if overload {
		require.Positive(t, pings.Load(), "the client connection needs a ping during capacity backoff")
		require.Len(t, upstream.bodies[9921], 4)
		require.Contains(t, string(upstream.bodies[9921][3]), "turn2")
	}
	require.Len(t, upstream.bodies[9922], 1)
	require.False(t, gjson.GetBytes(upstream.bodies[9922][0], "previous_response_id").Exists())
	require.Equal(t, "inspect", gjson.GetBytes(upstream.bodies[9922][0], "tools.0.name").String())
	input := gjson.GetBytes(upstream.bodies[9922][0], "input")
	require.Equal(t, "seed", input.Get("0.content").String())
	require.Equal(t, "ok-resp_f1_seed", input.Get("1.content.0.text").String())
	require.Equal(t, "turn1", input.Get("2.content").String())
	require.Equal(t, "ok-resp_f1_turn1", input.Get("3.content.0.text").String())
	require.Equal(t, "turn2", input.Get("4.content").String())
}
