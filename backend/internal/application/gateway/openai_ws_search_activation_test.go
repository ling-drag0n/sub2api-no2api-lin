//go:build unit

package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOAuthWSReplayStrictStateLifetime(t *testing.T) {
	svc, account, _, _ := newHTTPWSSessionFlowFixture(t)
	p := openAIWSIngressPooledSession{openAIWSIngressSession: &openAIWSIngressSession{ctx: t.Context(), account: account, service: svc}}
	defer p.replayBudget.reset()
	result := &domain.OpenAIForwardResult{ResponseID: "resp_1", WsReplayOutputsComplete: true}
	p.current.payloadRaw = []byte(`{"type":`)
	require.NoError(t, p.completeTurn(result, ""))
	require.Nil(t, p.previous.strictState)
	require.Same(t, &p.current.payloadRaw[0], &p.previous.payload[0])
	p.current.payloadRaw = []byte(`{"type":"response.create","input":"ok"}`)
	require.NoError(t, p.completeTurn(result, ""))
	require.NotNil(t, p.previous.strictState)
	require.Nil(t, p.previous.payload)
	require.NoError(t, p.completeTurn(&domain.OpenAIForwardResult{}, ""))
	require.Nil(t, p.previous.strictState)
	require.Empty(t, p.previous.responseID)
}

func TestOAuthWSReplayAndSearchActivation(t *testing.T) {
	const search = `,"tools":[{"type":"web_search"}]`
	const next = `{"type":"message","role":"user","content":"continue"}`
	const first = `{"type":"message","role":"user","content":"question"}`
	const answer = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"first answer"}]}`
	const reasoning = `{"type":"reasoning","id":"rs_first","summary":[{"type":"summary_text","text":"first summary"}]}`
	responseReasoning := `{"content":[{"type":"reasoning_text","text":"response only"}],` + reasoning[1:]
	const lite = `,"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true"}`
	const lookup = `{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"call_lookup","output":"42"}`
	const missing = `{"type":"error","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"Previous response not found."}}`
	const done = `{"type":"response.completed","response":{"id":"resp_second","status":"completed","output":[]}}`
	for _, tc := range []struct {
		name, initial, fields, output, input, parent string
		firstInput, nextInput, wantOutput, event     string
		missing, reconnect, reject, empty            bool
	}{
		{name: "ordinary continuation"},
		{name: "expired parent", missing: true, reconnect: true},
		{name: "strings", firstInput: `"question"`, nextInput: `"continue"`, missing: true, reconnect: true},
		{name: "strings search", firstInput: `"question"`, nextInput: `"continue"`, fields: search, reconnect: true},
		{name: "reasoning", output: responseReasoning + "," + answer, wantOutput: reasoning + "," + answer, missing: true, reconnect: true},
		{name: "reasoning search", output: responseReasoning + "," + answer, wantOutput: reasoning + "," + answer, fields: search, reconnect: true},
		{name: "reference needs parent", firstInput: `[{"type":"item_reference","id":"msg_ref"}]`, missing: true},
		{name: "conversation needs parent", initial: `,"conversation":"conv_1"`, missing: true},
		{name: "delta without item", event: `{"type":"response.output_text.delta","item_id":"m","output_index":0,"delta":"first answer"}`, empty: true, missing: true},
		{name: "delta on active search", initial: search, fields: search, event: `{"type":"response.output_text.delta","output_index":0,"delta":"first answer"}`, empty: true, missing: true},
		{name: "incomplete history keeps live parent", event: `{"type":"response.output_text.delta","output_index":0,"delta":"first answer"}`, empty: true},
		{name: "delta without item search", event: `{"type":"response.output_text.delta","item_id":"m","output_index":0,"delta":"first answer"}`, empty: true, fields: search, reject: true},
		{name: "empty reply", empty: true, missing: true, reconnect: true},
		{name: "done without terminal items", event: `{"type":"response.output_item.done","output_index":0,"item":` + answer + `}`, empty: true, wantOutput: answer, missing: true, reconnect: true},
		{name: "activate search", fields: search, reconnect: true},
		{name: "search already active", initial: search, fields: search},
		{name: "unknown parent with search", parent: "resp_unknown", fields: search, reject: true},
		{name: "unknown parent", parent: "resp_unknown", missing: true},
		{name: "search active without full history", initial: search, fields: search, missing: true},
		{name: "unrelated function", fields: `,"tools":[{"type":"function","name":"web_search","parameters":{"type":"object"}}]`},
		{name: "search after lookup", output: reasoning + "," + answer + "," + lookup, input: result, fields: search, reconnect: true},
		{name: "Lite search history", input: `{"type":"web_search_call","id":"ws_history","status":"completed","action":{"type":"search","query":"example"}},` + next, fields: lite, reconnect: true},
		{name: "missing tool context", input: result, fields: search, reject: true},
		{name: "partial parallel results", output: lookup + "," + strings.Replace(lookup, "call_lookup", "call_other", 1), input: result, fields: search, reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.output == "" && !tc.empty {
				tc.output = answer
			}
			if tc.wantOutput == "" {
				tc.wantOutput = tc.output
			}
			if tc.input == "" {
				tc.input = next
			}
			if tc.firstInput == "" {
				tc.firstInput = "[" + first + "]"
			}
			if tc.nextInput == "" {
				tc.nextInput = "[" + tc.input + "]"
			}
			if tc.parent == "" {
				tc.parent = "resp_first"
			}
			reply := done
			if tc.missing {
				reply = missing
			}
			old := newHTTPWSSessionFlowConn(`{"type":"response.completed","response":{"id":"resp_first","status":"completed","output":[`+tc.output+`]}}`, reply)
			if tc.event != "" {
				old.events <- httpWSSessionFlowEvent{payload: []byte(tc.event)}
			}
			fresh := newHTTPWSSessionFlowConn(done, strings.Replace(done, "resp_second", "resp_third", 1), strings.Replace(done, "resp_second", "resp_fourth", 1))
			svc, account, _, upstream := newHTTPWSSessionFlowFixture(t, old, fresh)
			account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = "off"
			svc.cfg.Gateway.OpenAIWS.StoreDisabledConnMode = "strict"
			svc.cfg.Gateway.OpenAIWS.IngressPreviousResponseRecoveryEnabled = true
			server, ended := startWSIngressTestServer(t, svc, account)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", nil)
			require.NoError(t, err)
			defer client.CloseNow()
			const create = `{"type":"response.create","model":"gpt-6.1-sol","store":false,`
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(create+`"input":`+tc.firstInput+tc.initial+`}`)))
			if tc.event != "" {
				_, event, err := client.Read(ctx)
				require.NoError(t, err)
				require.JSONEq(t, tc.event, string(event))
			}
			_, raw, err := client.Read(ctx)
			require.NoError(t, err)
			require.Equal(t, "resp_first", gjson.GetBytes(raw, "response.id").Str)
			require.JSONEq(t, "["+tc.output+"]", gjson.GetBytes(raw, "response.output").Raw)
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(create+`"previous_response_id":"`+tc.parent+`","input":`+tc.nextInput+tc.fields+`}`)))
			_, raw, err = client.Read(ctx)
			if tc.reject {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				if tc.missing && !tc.reconnect {
					require.Equal(t, "previous_response_not_found", gjson.GetBytes(raw, "error.code").Str)
				} else {
					require.Equal(t, "resp_second", gjson.GetBytes(raw, "response.id").Str)
				}
				if tc.reconnect && tc.fields == search {
					// 移除再加回搜索声明，不应再次更换已经初始化过搜索的连接。
					for _, turn := range []struct{ parent, fields, id string }{
						{"resp_second", "", "resp_third"}, {"resp_third", search, "resp_fourth"},
					} {
						require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(create+`"previous_response_id":"`+turn.parent+`","input":[`+next+`]`+turn.fields+`}`)))
						_, msg, readErr := client.Read(ctx)
						require.NoError(t, readErr)
						require.Equal(t, turn.id, gjson.GetBytes(msg, "response.id").Str)
					}
				}
				require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			}
			select {
			case err := <-ended:
				if tc.reject {
					require.ErrorContains(t, err, "complete input history")
				} else {
					require.NoError(t, err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.Empty(t, upstream.Requests)
			if tc.reject || tc.reconnect && !tc.missing {
				require.Len(t, old.payloads(), 1)
			} else {
				require.Len(t, old.payloads(), 2)
			}
			if !tc.reconnect {
				require.Empty(t, fresh.payloads())
				if tc.missing {
					require.Equal(t, tc.parent, gjson.GetBytes(old.payloads()[1], "previous_response_id").Str)
				}
				return
			}
			if tc.fields == search {
				require.Len(t, fresh.payloads(), 3)
			} else {
				require.Len(t, fresh.payloads(), 1)
			}
			wire := gjson.ParseBytes(fresh.payloads()[0])
			require.False(t, wire.Get("previous_response_id").Exists())
			if tc.fields == lite {
				tc.input += `,{"type":"additional_tools","role":"developer","tools":[{"type":"web_search","external_web_access":false}]}`
			}
			if tc.wantOutput != "" {
				tc.wantOutput += ","
			}
			require.JSONEq(t, "["+first+","+tc.wantOutput+tc.input+"]", wire.Get("input").Raw)
			if tc.fields == search {
				require.Equal(t, "web_search", wire.Get("tools.0.type").Str)
			}
		})
	}
}
