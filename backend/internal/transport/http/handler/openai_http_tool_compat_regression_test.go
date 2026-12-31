//go:build unit

package handler

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPToolCompatAlias(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alias string
	}{
		{name: "tool_name", alias: `"tool_name":"read"`},
		{name: "function_name", alias: `"function":{"name":"read"}`},
		{name: "same_arguments", alias: `"function":{"name":"read","arguments":"{}"}`},
		{name: "nested_arguments", alias: `"function":{"name":"read","arguments":"{}"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &testutil.HttpUpstreamRecorder{Resp: httpToolResponse(toolRetryCompleted)}
			h, _ := compatHandler(t, u, "on", nil)
			call := strings.Replace(toolRetryCall, `"name":"read"`, tc.alias, 1)
			if tc.name == "nested_arguments" {
				call = `{"type":"function_call","call_id":"call_fixture",` + tc.alias + `}`
			}

			status, _ := httpToolRequest(t, h, false, false, call+","+toolRetryResult)

			require.Equal(t, http.StatusOK, status)
			require.Len(t, u.Bodies, 1)
			sent := gjson.GetBytes(u.LastBody, "input")
			require.Equal(t, "read", sent.Get("0.name").Str)
			require.Equal(t, "{}", sent.Get("0.arguments").Str)
			require.False(t, sent.Get("0.tool_name").Exists())
			require.False(t, sent.Get("0.function").Exists())
			require.Equal(t, sent.Get("0.call_id").Str, sent.Get("1.call_id").Str)
		})
	}
}

func TestHTTPToolCompatRestoredDoesNotChangeTransport(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		value         any
		apiKey        bool
	}{
		{"excel", domain.ExcelBPSEnabledExtraKey, true, false},
		{"prewarm", domain.CodexPrewarmContinuationExtraKey, true, false},
		{"chat", "openai_responses_mode", "force_chat_completions", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
				httpToolResponse(toolRetryParent), httpToolResponse(toolRetryCompleted),
			}}
			extra := map[string]any{}
			h, _ := compatHandler(t, u, "on", nil, func(accounts *[]service.Account, _ *config.Config) {
				a := &(*accounts)[0]
				a.Extra = extra
				if tc.apiKey {
					a.Type = service.AccountTypeAPIKey
					a.Credentials = map[string]any{"api_key": "fixture"}
				}
			})
			status, wire := httpToolRequest(t, h, false, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status, wire)
			extra[tc.setting] = tc.value
			status, wire = httpToolRequest(t, h, false, true, toolRetryResult)
			require.Len(t, u.Bodies, 1, "a different protocol must not receive the cached input")
			require.Equal(t, http.StatusConflict, status, wire)
			require.NotContains(t, wire, "already read once")
		})
	}
}

func TestHTTPToolCompatNoStaleResubmit(t *testing.T) {
	apiKeySetup := func(accounts *[]service.Account, _ *config.Config) {
		*accounts = (*accounts)[:1]
		account := &(*accounts)[0]
		account.Type = service.AccountTypeAPIKey
		account.Credentials = map[string]any{"api_key": "fixture"}
	}

	for _, mode := range []string{"store_false", "store_omitted", "extra_tool", "still_true"} {
		for _, apiKey := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/apikey=%v", mode, apiKey), func(t *testing.T) {
				u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
					httpToolResponse(toolRetryParent),
					httpToolResponse(toolRetryCompleted),
					httpToolResponse(toolRetryCompleted),
				}}
				var setup []func(*[]service.Account, *config.Config)
				if apiKey {
					setup = append(setup, apiKeySetup)
				}
				h, _ := compatHandler(t, u, "on", nil, setup...)

				status, parent := httpToolRequest(t, h, false, true, httpToolFirst)
				require.Equal(t, http.StatusOK, status, parent)
				output := gjson.Get(parent, "output").Array()
				require.Len(t, output, 2)
				require.Equal(t, "call_fixture", output[1].Get("call_id").Str)

				full := httpToolFirst + "," + output[0].Raw + "," + output[1].Raw + "," + toolRetryResult
				var options []func(*gin.Context)
				store := mode != "store_false"
				if mode == "store_omitted" {
					options = append(options, compatReplace(t, `"store":true,`, ""))
				}
				if mode == "extra_tool" {
					options = append(options, compatReplace(t, `"tools":[`, `"tools":[{"type":"web_search"},`))
				}
				status, _ = httpToolRequest(t, h, false, store, full, options...)
				require.Equal(t, http.StatusOK, status)
				require.Len(t, u.Bodies, 2)

				status, _ = httpToolRequest(t, h, false, true, toolRetryResult)
				require.Equal(t, http.StatusBadRequest, status)
				require.Len(t, u.Bodies, 2, "a completed turn must not resubmit its tool result")
			})
		}
	}
}

func TestHTTPToolCompatNoWrongCallResume(t *testing.T) {
	apiKeySetup := func(accounts *[]service.Account, _ *config.Config) {
		*accounts = (*accounts)[:1]
		account := &(*accounts)[0]
		account.Type = service.AccountTypeAPIKey
		account.Credentials = map[string]any{"api_key": "fixture"}
	}

	for _, tc := range []struct{ apiKey, storeSecond bool }{
		{false, false}, {true, false}, {false, true}, {true, true},
	} {
		t.Run(fmt.Sprintf("apikey=%v/store_second=%v", tc.apiKey, tc.storeSecond), func(t *testing.T) {
			other := strings.NewReplacer(
				"resp_parent", "resp_second",
				"fc_fixture", "fc_second",
				`"name":"read"`, `"name":"read_second"`,
			).Replace(toolRetryParent)
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
				httpToolResponse(toolRetryParent),
				httpToolResponse(other),
				httpToolResponse(toolRetryCompleted),
			}}
			var setup []func(*[]service.Account, *config.Config)
			if tc.apiKey {
				setup = append(setup, apiKeySetup)
			}
			h, _ := compatHandler(t, u, "on", nil, setup...)

			status, first := httpToolRequest(t, h, false, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status)
			status, second := httpToolRequest(t, h, false, tc.storeSecond, `{"role":"user","content":"second task"}`,
				compatReplace(t, `"name":"read"`, `"name":"read_second"`))
			require.Equal(t, http.StatusOK, status)
			require.Equal(t, gjson.Get(first, "output.1.call_id").Str, gjson.Get(second, "output.1.call_id").Str)
			require.NotEqual(t, gjson.Get(first, "output.1.id").Str, gjson.Get(second, "output.1.id").Str)
			require.NotEqual(t, gjson.Get(first, "output.1.name").Str, gjson.Get(second, "output.1.name").Str)

			status, _ = httpToolRequest(t, h, false, true,
				strings.Replace(toolRetryResult, "already read once", "result of second task", 1),
				compatReplace(t, `"name":"read"`, `"name":"read_second"`))
			require.Equal(t, http.StatusBadRequest, status)
			require.Len(t, u.Bodies, 2, "an ambiguous call ID must not resume an older snapshot")
		})
	}
}

const (
	httpToolCreated = `{"type":"response.created","response":{"id":"resp_retry","status":"in_progress"}}`
	httpToolAdded   = `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_fixture","type":"function_call","name":"read","arguments":"","call_id":"call_fixture"}}`
	httpToolDone    = `{"type":"response.output_item.done","output_index":0,"item":` + toolRetryCall + `}`
)

func TestHTTPToolCompatFullTerminalMustMatchFrames(t *testing.T) {
	terminal := strings.Replace(toolRetryCompleted, `"output":[]`, `"output":[`+toolRetryCall+`]`, 1)
	const args = `{"type":"response.function_call_arguments.done","item_id":"fc_fixture","output_index":0,"arguments":"{}"}`
	full := func(created, final string) []string {
		return []string{created, httpToolAdded, httpToolDone, final}
	}
	for _, tc := range []struct {
		name   string
		events []string
		ok     bool
	}{
		{"matching", full(httpToolCreated, terminal), true},
		{"name", full(httpToolCreated, strings.Replace(terminal, `"name":"read"`, `"name":"read_second"`, 1)), false},
		{"arguments", full(httpToolCreated, strings.Replace(terminal, `"arguments":"{}"`, `"arguments":"{\"n\":2}"`, 1)), false},
		{"response_id", full(strings.Replace(httpToolCreated, "resp_retry", "resp_other", 1), terminal), false},
		{"namespace", full(httpToolCreated, strings.Replace(terminal, `"name":"read"`, `"namespace":"other","name":"read"`, 1)), false},
		{"done_only", []string{httpToolDone, terminal}, true},
		{"args_done", []string{httpToolCreated, httpToolAdded, args, httpToolDone, terminal}, true},
		{"args_conflict", []string{httpToolCreated, httpToolAdded, strings.Replace(args, "{}", "[]", 1), httpToolDone, terminal}, false},
		{"args_identity", []string{strings.Replace(args, "fc_fixture", "fc_other", 1), terminal}, false},
		{"duplicate_terminal", []string{terminal, terminal}, false},
		{"late_item", []string{terminal, httpToolDone}, false},
	} {
		events := strings.Join(tc.events, "\n\ndata: ")
		for _, pass := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				for _, ref := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/pass=%t/stream=%t/ref=%t", tc.name, pass, stream, ref), func(t *testing.T) {
						u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(events), httpToolResponse(toolRetryLast)}}
						h := httpToolHandler(t, u, pass)
						status, wire := httpToolRequest(t, h, stream, true, httpToolFirst)
						require.Equal(t, http.StatusOK, status, wire)
						require.Contains(t, wire, "call_fixture")
						require.Contains(t, wire, "fc_fixture")
						require.Len(t, u.Bodies, 1)

						// 真流式在第一个终态的空行处就关闭上游，边界之后的帧从未交付。
						// 缓冲路径拿到整段 SSE，则必须拒绝重复终态和终态后的工具帧。
						stopAtFirst := stream && tc.events[0] == terminal
						if stopAtFirst {
							require.Equal(t, 1, strings.Count(wire, "call_fixture"), wire)
						}
						result := toolRetryResult
						if ref {
							result = `{"type":"item_reference","id":"fc_fixture"},` + result
						}
						status, wire = httpToolRequest(t, h, false, true, result)
						if !tc.ok && !stopAtFirst {
							require.Equal(t, http.StatusBadRequest, status, wire)
							require.Len(t, u.Bodies, 1, "conflicting frames must not publish tool history")
							return
						}
						require.Equal(t, http.StatusOK, status, wire)
						require.Len(t, u.Bodies, 2)
						sent := gjson.GetBytes(u.LastBody, "input").Array()
						require.Len(t, sent, 3)
						require.Equal(t, "read fixture", sent[0].Get("content").Str)
						require.Equal(t, "read", sent[1].Get("name").Str)
						require.Equal(t, "{}", sent[1].Get("arguments").Str)
						require.NotEmpty(t, sent[1].Get("call_id").Str)
						require.Equal(t, sent[1].Get("call_id").Str, sent[2].Get("call_id").Str)
						require.Equal(t, "already read once", sent[2].Get("output").Str)
					})
				}
			}
		}
	}
}

func TestHTTPToolCompatDiscardedCallsCannotBeReused(t *testing.T) {
	conflicting := strings.Replace(toolRetryCall, "call_fixture", "call_alternate", 1)
	final := strings.Replace(toolRetryCompleted, `"output":[]`, `"output":[`+conflicting+`]`, 1)
	events := strings.Join([]string{httpToolCreated, httpToolAdded, httpToolDone, final}, "\n\ndata: ")
	for _, id := range []string{"call_fixture", "call_alternate", "call_fresh"} {
		t.Run(id, func(t *testing.T) {
			next := strings.NewReplacer("call_fixture", id, "fc_fixture", "fc_new").Replace(toolRetryParent)
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(events), httpToolResponse(next), httpToolResponse(toolRetryLast)}}
			h := httpToolHandler(t, u, false)
			status, wire := httpToolRequest(t, h, true, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status, wire)
			require.Contains(t, wire, "call_fixture")
			require.Contains(t, wire, "call_alternate")
			status, wire = httpToolRequest(t, h, false, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status, wire)
			status, wire = httpToolRequest(t, h, false, true, strings.Replace(toolRetryResult, "call_fixture", id, 1))
			if id == "call_fresh" {
				require.Equal(t, http.StatusOK, status, wire)
				require.Len(t, u.Bodies, 3)
				return
			}
			require.Equal(t, http.StatusBadRequest, status, wire)
			require.Len(t, u.Bodies, 2, "neither ID seen by the client can identify a new call unambiguously")
		})
	}
}

func TestHTTPToolCompatInterruptedCallIDCannotBeReused(t *testing.T) {
	for _, pass := range []bool{false, true} {
		t.Run(fmt.Sprintf("pass=%t", pass), func(t *testing.T) {
			events := strings.Join([]string{httpToolCreated, httpToolAdded, httpToolDone}, "\n\ndata: ")
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(events), httpToolResponse(toolRetryParent), httpToolResponse(toolRetryLast)}}
			h := httpToolHandler(t, u, pass)
			_, wire := httpToolRequest(t, h, true, true, httpToolFirst)
			require.Contains(t, wire, "response.output_item.done")
			require.Contains(t, wire, "call_fixture")
			status, wire := httpToolRequest(t, h, false, true, toolRetryResult)
			require.Equal(t, http.StatusBadRequest, status, wire)
			require.Len(t, u.Bodies, 1, "a truncated stream must never publish a snapshot")
			status, wire = httpToolRequest(t, h, false, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status, wire)
			status, wire = httpToolRequest(t, h, false, true, toolRetryResult)
			require.Equal(t, http.StatusBadRequest, status, wire)
			require.Len(t, u.Bodies, 2, "an already delivered tool call can still have a late receipt")
		})
	}
}

func TestHTTPToolCompatBufferedSSEKeepsClientArguments(t *testing.T) {
	// 正文转换会去掉上游重复拼出的参数。应先核对原件，再保存客户端看到的值。
	done := strings.Replace(httpToolDone, `"arguments":"{}"`, `"arguments":"{}{}"`, 1)
	for _, pass := range []bool{false, true} {
		t.Run(fmt.Sprintf("pass=%t", pass), func(t *testing.T) {
			events := strings.Join([]string{httpToolCreated, httpToolAdded, done, toolRetryCompleted}, "\n\ndata: ")
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(events), httpToolResponse(toolRetryLast)}}
			h := httpToolHandler(t, u, pass)
			status, wire := httpToolRequest(t, h, false, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status, wire)
			require.Equal(t, "{}", gjson.Get(wire, "output.0.arguments").Str)
			status, wire = httpToolRequest(t, h, false, true, toolRetryResult)
			require.Equal(t, http.StatusOK, status, wire)
			require.Len(t, u.Bodies, 2)
			require.Equal(t, "{}", gjson.GetBytes(u.LastBody, "input.1.arguments").Str)
		})
	}
}

func TestHTTPToolCompatPartialTerminalDoesNotHideConflicts(t *testing.T) {
	const result2 = `{"type":"function_call_output","call_id":"call_second","output":"second result"}`
	second := strings.NewReplacer(`"output_index":0`, `"output_index":1`, "fc_fixture", "fc_second", "call_fixture", "call_second")
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%t", partial), func(t *testing.T) {
			final := toolRetryCompleted
			if partial {
				wrong := strings.Replace(toolRetryCall, `"read"`, `"other"`, 1)
				final = strings.Replace(final, `"output":[]`, `"output":[`+wrong+`]`, 1)
			}
			events := strings.Join([]string{httpToolCreated, httpToolAdded, second.Replace(httpToolAdded),
				second.Replace(httpToolDone), httpToolDone, final}, "\n\ndata: ")
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(events), httpToolResponse(toolRetryLast)}}
			h := httpToolHandler(t, u, false)
			status, wire := httpToolRequest(t, h, true, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status, wire)
			require.Contains(t, wire, "call_second")
			status, wire = httpToolRequest(t, h, false, true, result2+","+toolRetryResult)
			if partial {
				require.Equal(t, http.StatusBadRequest, status, wire)
				require.Len(t, u.Bodies, 1, "display reconstruction must not conceal conflicting source items")
				return
			}
			require.Equal(t, http.StatusOK, status, wire)
			require.Len(t, u.Bodies, 2)
		})
	}
}

func TestHTTPToolCompatSparseTerminalNeedsCompleteItems(t *testing.T) {
	const created, added, done = httpToolCreated, httpToolAdded, httpToolDone
	const delta = `{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_fixture","delta":"{}"}`
	for _, tc := range []struct {
		name   string
		events []string
		ok     bool
	}{
		{"complete", []string{created, added, delta, done}, true},
		{"only_deltas", []string{created, added, delta}, false},
		{"no_begin", []string{added, done}, false},
		{"missing_add", []string{created, done}, false},
		{"duplicate", []string{created, added, done, done}, false},
		{"missing_slot", []string{created, added, strings.Replace(done, `"output_index":0`, `"output_index":2`, 1)}, false},
		{"wrong_item", []string{created, added, strings.Replace(done, "fc_fixture", "fc_unrelated", 1)}, false},
		{"wrong_call", []string{created, added, strings.Replace(done, "call_fixture", "call_unrelated", 1)}, false},
		{"other_response", []string{strings.Replace(created, "resp_retry", "resp_other", 1), added, done}, false},
	} {
		for _, pass := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/pass=%t/stream=%t", tc.name, pass, stream), func(t *testing.T) {
					events := strings.Join(tc.events, "\n\ndata: ") + "\n\ndata: " + toolRetryCompleted
					u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(events), httpToolResponse(toolRetryCompleted)}}
					h := httpToolHandler(t, u, pass)
					status, wire := httpToolRequest(t, h, stream, true, httpToolFirst)
					require.Len(t, u.Bodies, 1)
					if tc.ok {
						require.Equal(t, http.StatusOK, status, wire)
						require.Contains(t, wire, "call_fixture")
					}
					status, wire = httpToolRequest(t, h, false, true, toolRetryResult)
					if !tc.ok {
						require.Equal(t, http.StatusBadRequest, status, wire)
						require.Len(t, u.Bodies, 1)
						return
					}
					require.Equal(t, http.StatusOK, status, wire)
					require.Len(t, u.Bodies, 2)
					require.Equal(t, "{}", gjson.GetBytes(u.LastBody, "input.1.arguments").Str)
					require.Equal(t, "already read once", gjson.GetBytes(u.LastBody, "input.2.output").Str)
				})
			}
		}
	}
}

func TestHTTPToolCompatRestoredRejectionDoesNotStartFieldRetry(t *testing.T) {
	const rejection = `{"error":{"type":"invalid_request_error","code":"unsupported_parameter","param":"max_output_tokens","message":"Unsupported parameter: 'max_output_tokens'."}}`
	u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
		httpToolResponse(toolRetryParent),
		{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(rejection))},
		httpToolResponse(toolRetryCompleted),
	}}
	h, _ := compatHandler(t, u, "on", nil, func(accounts *[]service.Account, _ *config.Config) {
		a := &(*accounts)[0]
		a.Type = service.AccountTypeAPIKey
		a.Credentials = map[string]any{"api_key": "fixture"}
		a.Extra = map[string]any{"openai_responses_supported": true}
	})
	status, wire := httpToolRequest(t, h, false, true, httpToolFirst)
	require.Equal(t, http.StatusOK, status, wire)
	status, wire = httpToolRequest(t, h, false, true, toolRetryResult, compatReplace(t, `"input":[`, `"max_output_tokens":120,"input":[`))
	require.Len(t, u.Bodies, 2)
	require.Equal(t, int64(120), gjson.GetBytes(u.LastBody, "max_output_tokens").Int())
	require.Equal(t, http.StatusBadRequest, status, wire)
	require.NotContains(t, wire, "already forwarded")
}

func TestHTTPToolCompatMixedChatOutbox(t *testing.T) {
	const chat = `{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":"call_fixture","function":{"name":"read","arguments":"{}"}}]}`
	const orphan = `{"role":"tool","tool_call_id":"call_zzz","content":"orphan result"}`
	u := &testutil.HttpUpstreamRecorder{Resp: httpToolResponse(toolRetryCompleted)}
	h, _ := compatHandler(t, u, "on", nil)

	status, _ := httpToolRequest(t, h, false, false, chat+","+toolRetryResult+","+orphan)
	require.Equal(t, http.StatusBadRequest, status)
	require.Empty(t, u.Bodies, "an orphan must not be forwarded or silently dropped")
}

func TestHTTPToolCompatParallelResume(t *testing.T) {
	const call2 = `{"id":"fc_second","type":"function_call","call_id":"fc_fixture","name":"read","arguments":"{\"second\":true}"}`
	const output2 = `{"type":"function_call_output","call_id":"fc_fixture","output":"second result"}`
	parent := strings.Replace(toolRetryParent, toolRetryCall, toolRetryCall+","+call2, 1)

	for _, tc := range []struct {
		name, callID string
		pass         bool
	}{
		{"native", "call_fixture", false},
		{"passthrough", "call_fixture", true},
		// 旧式 fixture 仍需规范到 fc_fixture，和第二个调用确实冲突。
		{"legacy_collision", "fixture", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
				httpToolResponse(strings.Replace(parent, "call_fixture", tc.callID, 1)),
				httpToolResponse(toolRetryCompleted),
			}}
			h, _ := compatHandler(t, u, "on", nil, func(accounts *[]service.Account, _ *config.Config) {
				*accounts = (*accounts)[:1]
				(*accounts)[0].Extra = map[string]any{"openai_passthrough": tc.pass}
			})

			status, reply := httpToolRequest(t, h, false, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status)
			require.NotEqual(t, gjson.Get(reply, "output.1.call_id").Str, gjson.Get(reply, "output.2.call_id").Str)

			result := strings.Replace(toolRetryResult, "call_fixture", tc.callID, 1)
			status, wire := httpToolRequest(t, h, false, true, result+","+output2)
			if tc.callID == "fixture" {
				require.Equal(t, http.StatusBadRequest, status, wire)
				require.Contains(t, wire, "one-to-one")
				require.Len(t, u.Bodies, 1, "OAuth ID collision must be rejected before dispatch")
				return
			}
			require.Equal(t, http.StatusOK, status, wire)
			require.Len(t, u.Bodies, 2)
			sent := gjson.GetBytes(u.LastBody, "input").Array()
			require.Len(t, sent, 6)
			firstID, secondID := sent[2].Get("call_id").Str, sent[3].Get("call_id").Str
			require.Equal(t, "call_fixture", firstID)
			require.Equal(t, "fc_fixture", secondID)
			require.Equal(t, firstID, sent[4].Get("call_id").Str)
			require.Equal(t, secondID, sent[5].Get("call_id").Str)
			require.NotEqual(t, firstID, secondID, "parallel calls require one-to-one outgoing IDs")
		})
	}
}

func httpToolChatBridgeRequest(t *testing.T, mode, items string) (int, string, *testutil.HttpUpstreamRecorder) {
	t.Helper()
	const upstream = `{"id":"chatcmpl-test","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":1,"total_tokens":9}}`
	u := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(upstream)),
	}}
	h, _ := compatHandler(t, u, mode, nil, func(accounts *[]service.Account, _ *config.Config) {
		account := &(*accounts)[0]
		account.Type = service.AccountTypeAPIKey
		account.Credentials = map[string]any{"api_key": "fixture"}
		account.Extra = map[string]any{
			"openai_responses_mode":      "force_chat_completions",
			"openai_responses_supported": false,
		}
	})
	status, wire := httpToolRequest(t, h, false, false, httpToolFirst+","+items,
		compatReplace(t, "gpt-6.3-astra", "gpt-4o"))
	return status, wire, u
}

func TestHTTPToolCompatChatBridgeOutput(t *testing.T) {
	const data = `{"count":12,"ok":true}`

	for _, shape := range []string{"object", "text"} {
		t.Run(shape, func(t *testing.T) {
			result := strings.Replace(toolRetryResult, `"already read once"`, data, 1)
			if shape == "text" {
				result = strings.Replace(toolRetryResult, `"already read once"`, handlerMustJSON(t, data), 1)
			}

			status, wire, u := httpToolChatBridgeRequest(t, "on", toolRetryCall+","+result)
			require.Equal(t, http.StatusOK, status, wire)
			require.Len(t, u.Bodies, 1)
			require.True(t, strings.HasSuffix(u.LastReq.URL.Path, "/chat/completions"))
			msg := gjson.GetBytes(u.LastBody, `messages.#(role=="tool")`)
			require.Equal(t, "call_fixture", msg.Get("tool_call_id").Str)
			require.JSONEq(t, data, msg.Get("content").Str)
		})
	}
}

func TestHTTPToolCompatChatBridgeParallelOutputs(t *testing.T) {
	const callB = `{"type":"function_call","call_id":"call_b","name":"read","arguments":"{}"}`
	const resultB = `{"type":"function_call_output","call_id":"call_b","output":"second result"}`
	const customB = `{"type":"custom_tool_call","call_id":"call_b","name":"lookup","input":"sample"}`
	const customResultB = `{"type":"custom_tool_call_output","call_id":"call_b","output":"second result"}`
	const chatB = `{"role":"assistant","tool_calls":[{"type":"function","id":"call_b","function":{"name":"read","arguments":"{}"}}]}`
	const chatResultB = `{"role":"tool","tool_call_id":"call_b","content":"second result"}`
	reverse := callB + "," + resultB + "," + toolRetryResult
	for _, tc := range []struct{ name, mode, items string }{
		{"ordered", "on", callB + "," + toolRetryResult + "," + resultB},
		{"reversed", "on", reverse},
		{"reversed_off", "off", reverse},
		{"reversed_shadow", "shadow", reverse},
		{"chat_alias", "on", chatB + "," + chatResultB + "," + toolRetryResult},
		{"distinct_custom", "on", customB + "," + customResultB + "," + toolRetryResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, wire, u := httpToolChatBridgeRequest(t, tc.mode, toolRetryCall+","+tc.items)
			require.Equal(t, http.StatusOK, status, wire)
			require.Len(t, u.Bodies, 1)
			require.True(t, strings.HasSuffix(u.LastReq.URL.Path, "/chat/completions"))
			var calls []string
			outputs := make(map[string][]string)
			for _, msg := range gjson.GetBytes(u.LastBody, "messages").Array() {
				switch msg.Get("role").Str {
				case "assistant":
					for _, call := range msg.Get("tool_calls").Array() {
						calls = append(calls, call.Get("id").Str)
					}
				case "tool":
					id := msg.Get("tool_call_id").Str
					outputs[id] = append(outputs[id], msg.Get("content").Str)
				}
			}
			require.ElementsMatch(t, []string{"call_fixture", "call_b"}, calls)
			require.Equal(t, map[string][]string{"call_fixture": {"already read once"}, "call_b": {"second result"}}, outputs)
		})
	}
}

func TestHTTPToolCompatChatBridgeRejectsCrossFamilyOutputs(t *testing.T) {
	for _, kind := range []string{"custom_tool_call_output", "tool_search_output", "mcp_tool_call_output"} {
		other := fmt.Sprintf(`{"type":%q,"call_id":"call_fixture","output":"other result"}`, kind)
		if kind == "tool_search_output" {
			other = `{"type":"tool_search_output","call_id":"call_fixture","tools":[{"type":"function","name":"lookup"}]}`
		}
		for _, tc := range []struct{ name, outputs string }{
			{"before", other + "," + toolRetryResult},
			{"after", toolRetryResult + "," + other},
			{"wrong_family_only", other},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				status, wire, u := httpToolChatBridgeRequest(t, "on", toolRetryCall+","+tc.outputs)
				require.Equal(t, http.StatusBadRequest, status, wire)
				require.Equal(t, "invalid_request_error", gjson.Get(wire, "error.type").Str)
				require.NotContains(t, wire, "call_fixture")
				require.NotContains(t, wire, "other result")
				require.Empty(t, u.Bodies)
			})
		}
	}
}

func TestHTTPToolCompatChatBridgeMixedHistoryWithoutFunctionOutput(t *testing.T) {
	const assistant = `{"role":"assistant","content":null,"reasoning_content":"keep","tool_calls":[{"type":"function","id":"call_fixture","function":{"name":"read","arguments":"{}"}}]}`
	const custom = `{"type":"custom_tool_call","call_id":"call_b","name":"lookup","input":"sample"}`
	const other = `{"type":"custom_tool_call_output","call_id":"call_fixture","output":"other result"}`
	const refs = `{"type":"item_reference","id":"msg_a"},{"type":"item_reference","id":"msg_a"}`

	// 没有函数回执时只核对 ID 归属，不展开或丢弃其他协议的历史扩展字段。
	items := assistant + "," + custom
	status, wire, original := httpToolChatBridgeRequest(t, "off", items)
	require.Equal(t, http.StatusOK, status, wire)
	require.Len(t, original.Bodies, 1)
	status, wire, checked := httpToolChatBridgeRequest(t, "on", items)
	require.Equal(t, http.StatusOK, status, wire)
	require.Len(t, checked.Bodies, 1)
	require.JSONEq(t, gjson.GetBytes(original.LastBody, "messages").Raw, gjson.GetBytes(checked.LastBody, "messages").Raw)

	for _, conflict := range []string{
		assistant + "," + other,
		refs + "," + toolRetryCall + "," + other,
		toolRetryCall + "," + strings.Replace(custom, "call_b", "call_fixture", 1),
	} {
		status, wire, u := httpToolChatBridgeRequest(t, "on", conflict)
		require.Equal(t, http.StatusBadRequest, status, wire)
		require.Contains(t, wire, "Conflicting tool call IDs")
		require.Empty(t, u.Bodies)
	}
}

func TestHTTPToolCompatChatBridgeLongID(t *testing.T) {
	longID := "call_" + strings.Repeat("x", 80)
	items := strings.ReplaceAll(toolRetryCall+","+toolRetryResult, "call_fixture", longID)
	status, wire, u := httpToolChatBridgeRequest(t, "on", items)
	require.Equal(t, http.StatusOK, status, wire)
	require.Len(t, u.Bodies, 1)
	messages := gjson.GetBytes(u.LastBody, "messages")
	shortID := messages.Get(`#(role=="assistant").tool_calls.0.id`).Str
	require.NotEmpty(t, shortID)
	require.NotEqual(t, longID, shortID)
	require.Equal(t, shortID, messages.Get(`#(role=="tool").tool_call_id`).Str)
	require.Equal(t, "already read once", messages.Get(`#(role=="tool").content`).Str)

	// 异族结果直接携带压缩后的 ID 也不应覆盖长 ID 的真实回执。
	other := fmt.Sprintf(`{"type":"custom_tool_call_output","call_id":%q,"output":"other result"}`, shortID)
	status, wire, u = httpToolChatBridgeRequest(t, "on", items+","+other)
	require.Equal(t, http.StatusBadRequest, status, wire)
	require.Empty(t, u.Bodies)
}
