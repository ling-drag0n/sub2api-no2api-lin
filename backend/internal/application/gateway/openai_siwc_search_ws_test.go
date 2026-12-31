package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func siwcWSMustJSON(t *testing.T, value any) []byte {
	t.Helper()
	payload, err := json.Marshal(value)
	require.NoError(t, err)
	return payload
}

func siwcWSToolSearchRequest(t *testing.T, previous string, outputOnly bool) []byte {
	t.Helper()
	args := siwcWSMustJSON(t, map[string]string{"query": "calendar"})
	input := []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "load a tool"}}}}
	discovered := map[string]any{"type": "function", "name": "calendar", "description": "calendar lookup", "parameters": map[string]any{"type": "object"}}
	if outputOnly {
		input = append(input, map[string]any{"type": "tool_search_output", "call_id": "search_1", "execution": "client", "status": "completed", "tools": []any{discovered}})
	} else {
		input = append(input, map[string]any{"type": "tool_search_call", "call_id": "search_1", "execution": "client", "status": "completed", "arguments": string(args)}, map[string]any{"type": "tool_search_output", "call_id": "search_1", "execution": "client", "status": "completed", "tools": []any{discovered}})
	}
	request := map[string]any{"model": "gpt-5", "stream": true, "tools": []any{map[string]any{"type": "tool_search", "execution": "client"}}, "input": input}
	if previous != "" {
		request["previous_response_id"] = previous
	}
	return siwcWSMustJSON(t, request)
}

func siwcWSRestoredSearchTerminal(t *testing.T, responseID, callID string) []byte {
	t.Helper()
	return siwcWSMustJSON(t, map[string]any{"type": "response.completed", "response": map[string]any{"id": responseID, "output": []any{map[string]any{"type": "function_call", "id": "fc_" + callID, "call_id": callID, "name": "tool_search", "arguments": `{"query":"calendar"}`, "status": "completed"}}}})
}

func TestSIWCSWSSearchState_RestoresStreamAndCommitsOnlyAfterTerminalWrite(t *testing.T) {
	var state siwcWSSearchState
	plan, err := state.prepare(siwcWSToolSearchRequest(t, "", false), false)
	require.NoError(t, err)
	require.True(t, plan.mapping.ToolSearch)
	require.Contains(t, string(plan.body), `"type":"function_call"`)
	require.Empty(t, state.lastID)
	var written [][]byte
	write := func(payload []byte) error { written = append(written, append([]byte(nil), payload...)); return nil }
	require.NoError(t, state.write(siwcWSMustJSON(t, map[string]any{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "function_call", "id": "fc_search_1", "call_id": "search_1", "name": "tool_search", "arguments": ""}}), write))
	require.NoError(t, state.write(siwcWSMustJSON(t, map[string]any{"type": "response.function_call_arguments.delta", "output_index": 0, "item_id": "fc_search_1", "delta": `{"query":"calendar"}`}), write))
	require.NoError(t, state.write(siwcWSRestoredSearchTerminal(t, "resp_search_1", "search_1"), write))
	require.Equal(t, "resp_search_1", state.lastID)
	require.True(t, state.calls["search_1"])
	require.NotEmpty(t, written)
	last := written[len(written)-1]
	require.Equal(t, "tool_search_call", gjson.GetBytes(last, "response.output.0.type").String())
}

func TestSIWCSWSSearchState_NextTurnAcceptsOnlyMatchingPrior(t *testing.T) {
	var state siwcWSSearchState
	_, err := state.prepare(siwcWSToolSearchRequest(t, "", false), false)
	require.NoError(t, err)
	require.NoError(t, state.write(siwcWSRestoredSearchTerminal(t, "resp_search_1", "search_1"), func([]byte) error { return nil }))
	plan, err := state.prepare(siwcWSToolSearchRequest(t, "resp_search_1", true), false)
	require.NoError(t, err)
	require.True(t, plan.mapping.ToolSearch)
	require.Contains(t, string(plan.body), `"type":"function_call_output"`)
	require.Empty(t, state.lastID)
	_, err = state.prepare(siwcWSToolSearchRequest(t, "resp_other", true), false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "previous_response_id")
}

func TestSIWCWSContinuationRequiresDeliveredResponseOnSameConnection(t *testing.T) {
	for _, mayInfer := range []bool{false, true} {
		for _, delivered := range []bool{false, true} {
			t.Run(fmt.Sprintf("infer=%v/delivered=%v", mayInfer, delivered), func(t *testing.T) {
				var state siwcWSSearchState
				if delivered {
					require.NoError(t, state.write([]byte(`{"type":"response.completed","response":{"id":"resp_local","status":"completed","output":[]}}`), func([]byte) error { return nil }))
				}
				body := []byte(`{"model":"gpt-5","previous_response_id":"resp_foreign","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
				_, err := state.prepare(body, mayInfer)
				var problem *siwcInputError
				require.ErrorAs(t, err, &problem)
				require.Equal(t, "unresolved_reference", problem.code)
				require.Equal(t, "previous_response_id", problem.param)
				require.NotContains(t, err.Error(), "resp_foreign")
				if delivered {
					body = bytes.ReplaceAll(body, []byte("resp_foreign"), []byte("resp_local"))
					_, err = state.prepare(body, mayInfer)
					require.NoError(t, err)
				}
			})
		}
	}
}

func TestSIWCSWSSearchState_DoesNotCommitOnWriterFailure(t *testing.T) {
	var state siwcWSSearchState
	_, err := state.prepare(siwcWSToolSearchRequest(t, "", false), false)
	require.NoError(t, err)
	writeErr := errors.New("client disconnected")
	require.ErrorIs(t, state.write(siwcWSRestoredSearchTerminal(t, "resp_search_1", "search_1"), func([]byte) error { return writeErr }), writeErr)
	require.Empty(t, state.lastID)
	require.Nil(t, state.calls)
	require.Nil(t, state.restorer)
}

func TestSIWCSWSSearchState_DoesNotRestoreByNameWithoutMapping(t *testing.T) {
	var state siwcWSSearchState
	body := siwcWSMustJSON(t, map[string]any{"model": "gpt-5", "stream": true, "tools": []any{map[string]any{"type": "function", "name": "tool_search", "parameters": map[string]any{"type": "object"}}}, "input": []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "plain"}}}}})
	plan, err := state.prepare(body, false)
	require.NoError(t, err)
	require.False(t, plan.mapping.ToolSearch)
	event := siwcWSMustJSON(t, map[string]any{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "function_call", "id": "fc_plain", "call_id": "plain", "name": "tool_search", "arguments": "{}"}})
	var got []byte
	require.NoError(t, state.write(event, func(payload []byte) error { got = append([]byte(nil), payload...); return nil }))
	require.Equal(t, string(event), string(got))
}

func TestSIWCSWSSearchState_RejectsAmbiguousOrFailedTerminalProof(t *testing.T) {
	t.Run("duplicate JSON fields", func(t *testing.T) {
		var state siwcWSSearchState
		_, err := state.prepare(siwcWSToolSearchRequest(t, "", false), false)
		require.NoError(t, err)
		duplicate := []byte(`{"type":"response.completed","response":{"id":"resp_search_1","id":"resp_search_2","output":[{"type":"function_call","call_id":"search_1","name":"tool_search","arguments":"{}","status":"completed"}]}}`)
		require.NoError(t, state.write(duplicate, func([]byte) error { return nil }))
		require.Empty(t, state.lastID)
	})
	t.Run("failed response", func(t *testing.T) {
		var state siwcWSSearchState
		_, err := state.prepare(siwcWSToolSearchRequest(t, "", false), false)
		require.NoError(t, err)
		failed := siwcWSMustJSON(t, map[string]any{"type": "response.failed", "response": map[string]any{"id": "resp_failed", "output": []any{map[string]any{"type": "function_call", "call_id": "search_1", "name": "tool_search", "arguments": "{}", "status": "completed"}}}})
		require.NoError(t, state.write(failed, func([]byte) error { return nil }))
		require.Empty(t, state.lastID, "failed response is not a continuation proof")
	})
}

func TestSIWCSWSSearchState_IsConnectionLocal(t *testing.T) {
	var first, second siwcWSSearchState
	_, err := first.prepare(siwcWSToolSearchRequest(t, "", false), false)
	require.NoError(t, err)
	require.NoError(t, first.write(siwcWSRestoredSearchTerminal(t, "resp_search_1", "search_1"), func([]byte) error { return nil }))
	_, err = second.prepare(siwcWSToolSearchRequest(t, "resp_search_1", true), false)
	require.Error(t, err)
	require.Empty(t, second.lastID)
}

func startSIWCPassthroughSearchServer(
	t *testing.T,
	controlCtx context.Context,
	svc *OpenAIGatewayService,
	account *domain.Account,
	decision domain.OpenAIWSProtocolDecision,
) (*httptest.Server, <-chan error) {
	t.Helper()
	serverErr := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			serverErr <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		msgType, first, err := openaiws.ReadOpenAIWSClientMessage(controlCtx, conn, 3*time.Second, coderws.StatusPolicyViolation, "missing first response.create message")
		if err != nil {
			serverErr <- err
			return
		}
		if msgType != coderws.MessageText {
			serverErr <- errors.New("first message was not text")
			return
		}
		recorder := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(recorder)
		ginCtx.Request = r.Clone(controlCtx)
		serverErr <- svc.proxyResponsesWebSocketV2Passthrough(controlCtx, ginCtx, conn, account, "siwc-at", first, nil, decision)
	}))
	return server, serverErr
}

func TestSIWCSWSPassthroughSearchTwoTurnsUseConnectionState(t *testing.T) {
	controlCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := passthroughLifecycleConfig()
	upstream := newStagedPassthroughConn()
	svc := newPassthroughLifecycleService(cfg, upstream)
	account := passthroughLifecycleAccount()
	account.Type = domain.AccountTypeOAuth
	account.Credentials = map[string]any{
		"access_token":       "siwc-at",
		"auth_mode":          domain.OpenAIAuthModeSIWC,
		"chatgpt_account_id": "acct-siwc",
	}
	decision := domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2}
	server, serverErr := startSIWCPassthroughSearchServer(t, controlCtx, svc, account, decision)
	defer server.Close()

	first := siwcWSToolSearchRequest(t, "", false)
	var firstObject map[string]any
	require.NoError(t, json.Unmarshal(first, &firstObject))
	firstObject["type"] = "response.create"
	firstObject["max_output_tokens"] = 128
	first = siwcWSMustJSON(t, firstObject)
	client := dialPassthroughLifecycleClientWithPayload(t, server, first)
	defer func() { _ = client.CloseNow() }()

	firstUpstream := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	require.Equal(t, "response.create", gjson.GetBytes(firstUpstream, "type").String())
	require.False(t, gjson.GetBytes(firstUpstream, "max_output_tokens").Exists())
	require.Equal(t, "function_call", gjson.GetBytes(firstUpstream, "input.1.type").String())
	require.Equal(t, "tool_search", gjson.GetBytes(firstUpstream, "input.1.name").String())
	require.Equal(t, "function_call_output", gjson.GetBytes(firstUpstream, "input.2.type").String())
	require.False(t, gjson.GetBytes(firstUpstream, `tools.#(type=="tool_search")`).Exists())

	upstream.Send(string(siwcWSRestoredSearchTerminal(t, "resp_search_1", "search_1")))
	firstDownstream, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
	require.NoError(t, err)
	require.Equal(t, "response.completed", gjson.GetBytes(firstDownstream, "type").String())
	require.Equal(t, "tool_search_call", gjson.GetBytes(firstDownstream, "response.output.0.type").String())
	require.Equal(t, "search_1", gjson.GetBytes(firstDownstream, "response.output.0.call_id").String())

	second := siwcWSToolSearchRequest(t, "resp_search_1", true)
	var secondObject map[string]any
	require.NoError(t, json.Unmarshal(second, &secondObject))
	secondObject["type"] = "response.create"
	second = siwcWSMustJSON(t, secondObject)
	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, client.Write(writeCtx, coderws.MessageText, second))
	cancelWrite()

	secondUpstream := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	require.Equal(t, "response.create", gjson.GetBytes(secondUpstream, "type").String())
	require.Equal(t, "function_call_output", gjson.GetBytes(secondUpstream, "input.1.type").String())
	require.Equal(t, "search_1", gjson.GetBytes(secondUpstream, "input.1.call_id").String())
	require.False(t, gjson.GetBytes(secondUpstream, `tools.#(type=="tool_search")`).Exists())

	upstream.Send(string(siwcWSRestoredSearchTerminal(t, "resp_search_2", "search_2")))
	secondDownstream, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
	require.NoError(t, err)
	require.Equal(t, "response.completed", gjson.GetBytes(secondDownstream, "type").String())
	require.Equal(t, "tool_search_call", gjson.GetBytes(secondDownstream, "response.output.0.type").String())

	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case err := <-serverErr:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("SIWC passthrough search server did not exit")
	}
}

func TestSIWCPoolIngressSearchStateRoundTrip(t *testing.T) {
	siwcAccount := passthroughLifecycleAccount()
	siwcAccount.Type = domain.AccountTypeOAuth
	siwcAccount.Credentials = map[string]any{"access_token": "siwc-at", "auth_mode": domain.OpenAIAuthModeSIWC}
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), newStagedPassthroughConn())
	recorder := httptest.NewRecorder()
	ginCtx, _ := gin.CreateTestContext(recorder)
	ginCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	session := &openAIWSIngressSession{ctx: context.Background(), c: ginCtx, account: siwcAccount, service: svc, originalModel: "gpt-5"}
	first := siwcWSToolSearchRequest(t, "", false)
	var firstObject map[string]any
	require.NoError(t, json.Unmarshal(first, &firstObject))
	firstObject["type"] = "response.create"
	parsed, err := session.parseClientPayload(1, siwcWSMustJSON(t, firstObject))
	require.NoError(t, err)
	require.Equal(t, "function_call", gjson.GetBytes(parsed.payloadRaw, "input.1.type").String())

	state := &session.siwcSearch
	require.NoError(t, state.write(siwcWSRestoredSearchTerminal(t, "resp_pool_1", "search_1"), func([]byte) error { return nil }))
	second := siwcWSToolSearchRequest(t, "resp_pool_1", true)
	var secondObject map[string]any
	require.NoError(t, json.Unmarshal(second, &secondObject))
	secondObject["type"] = "response.create"
	parsed, err = session.parseClientPayload(2, siwcWSMustJSON(t, secondObject))
	require.NoError(t, err)
	require.Equal(t, "function_call_output", gjson.GetBytes(parsed.payloadRaw, "input.1.type").String())
	require.Equal(t, "search_1", gjson.GetBytes(parsed.payloadRaw, "input.1.call_id").String())
}

func TestSIWCBridgeRestoresAtDeliveryAndKeepsReplayRaw(t *testing.T) {
	sse := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_bridge\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"function_call\",\"id\":\"fc_search\",\"call_id\":\"search_1\",\"name\":\"tool_search\",\"arguments\":\"{\\\"query\\\":\\\"calendar\\\"}\",\"status\":\"completed\"}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
	svc, account, upstream := siwcForwardFixture(false)
	account.Credentials["access_token"] = "siwc-at"
	upstream.Resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}

	controlCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type bridgeOutcome struct {
		result    *domain.OpenAIForwardResult
		err       error
		collector *openAIWSToolCallReplayCollector
	}
	outcomes := make(chan bridgeOutcome, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			outcomes <- bridgeOutcome{err: err}
			return
		}
		defer func() { _ = conn.CloseNow() }()

		recorder := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(recorder)
		request := r.Clone(controlCtx)
		request.Header = request.Header.Clone()
		ginCtx.Request = request
		bridgeCtx := context.WithValue(controlCtx, siwcWSDeliveryContextKey{}, true)
		session := &openAIWSIngressSession{
			ctx:           bridgeCtx,
			c:             ginCtx,
			clientConn:    conn,
			account:       account,
			service:       svc,
			originalModel: "gpt-5",
		}

		first := siwcWSToolSearchRequest(t, "", false)
		var firstObject map[string]any
		if err := json.Unmarshal(first, &firstObject); err != nil {
			outcomes <- bridgeOutcome{err: err}
			return
		}
		firstObject["type"] = "response.create"
		parsed, err := session.parseClientPayload(1, siwcWSMustJSON(t, firstObject))
		if err != nil {
			outcomes <- bridgeOutcome{err: err}
			return
		}
		if session.siwcSearch.restorer == nil {
			outcomes <- bridgeOutcome{err: errors.New("SIWC search mapping was not retained by the ingress session")}
			return
		}

		collector := &openAIWSToolCallReplayCollector{}
		result, bridgeErr := svc.proxyOpenAIWSHTTPBridgeTurnWithFingerprint(
			bridgeCtx,
			ginCtx,
			account,
			"siwc-at",
			parsed.payloadRaw,
			len(parsed.payloadRaw),
			parsed.originalModel,
			"", "", "", "",
			1,
			nil,
			collector,
			"",
			session.writeClientMessage,
		)
		outcomes <- bridgeOutcome{result: result, err: bridgeErr, collector: collector}
	}))
	defer server.Close()

	dialCtx, cancelDial := context.WithTimeout(controlCtx, 3*time.Second)
	client, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()

	readCtx, cancelRead := context.WithTimeout(controlCtx, 3*time.Second)
	msgType, downstream, err := client.Read(readCtx)
	cancelRead()
	require.NoError(t, err)
	require.Equal(t, coderws.MessageText, msgType)
	require.Equal(t, "response.completed", gjson.GetBytes(downstream, "type").String())
	require.Equal(t, "tool_search_call", gjson.GetBytes(downstream, "response.output.0.type").String())
	require.Equal(t, "search_1", gjson.GetBytes(downstream, "response.output.0.call_id").String())

	var outcome bridgeOutcome
	select {
	case outcome = <-outcomes:
	case <-controlCtx.Done():
		t.Fatal("SIWC HTTP bridge did not finish")
	}
	require.NoError(t, outcome.err)
	require.NotNil(t, outcome.result)
	require.NotNil(t, outcome.collector)
	require.Equal(t, "resp_bridge", outcome.result.ResponseID)

	require.Equal(t, "function_call", gjson.GetBytes(upstream.LastBody, "input.1.type").String())
	require.Equal(t, "tool_search", gjson.GetBytes(upstream.LastBody, "input.1.name").String())
	require.False(t, gjson.GetBytes(upstream.LastBody, `tools.#(type=="tool_search")`).Exists())

	items := outcome.collector.Items()
	require.Len(t, items, 1)
	require.Equal(t, "function_call", gjson.GetBytes(items[0], "type").String())
	require.Equal(t, "tool_search", gjson.GetBytes(items[0], "name").String())
	require.NotEqual(t, "tool_search_call", gjson.GetBytes(items[0], "type").String())
}
