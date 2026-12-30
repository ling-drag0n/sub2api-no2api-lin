//go:build unit

package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	middleware "github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const httpToolFirst = `{"type":"message","role":"user","content":"read fixture"}`

func httpToolResponse(event string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader("data: " + event + "\n\n"))}
}

func httpToolHandler(t *testing.T, upstream *testutil.HttpUpstreamRecorder, pass bool) *OpenAIGatewayHandler {
	t.Helper()
	h, _ := compatHandler(t, upstream, "on", nil, func(accounts *[]service.Account, _ *config.Config) {
		(*accounts)[0].Extra = map[string]any{"openai_passthrough": pass}
	})
	return h
}

func compatHandler(t *testing.T, upstream service.HTTPUpstream, mode string, ids []int64, setup ...func(*[]service.Account, *config.Config)) (*OpenAIGatewayHandler, *appsettings.SettingService) {
	t.Helper()
	defaultAccount := func(accounts *[]service.Account, _ *config.Config) {
		*accounts = (*accounts)[:1]
		(*accounts)[0].Credentials["chatgpt_account_id"] = "tool-owner"
	}
	s := appsettings.NewSettingService(testutil.NewSettingRepositoryStub(), &config.Config{})
	setCompatMode(t, s, mode, ids)
	h := newResponsesHandlerWithSettings(t, upstream, s, append([]func(*[]service.Account, *config.Config){defaultAccount}, setup...)...)
	return h, s
}

func setCompatMode(t *testing.T, s *appsettings.SettingService, mode string, ids []int64) {
	t.Helper()
	scope := "selected"
	if ids == nil {
		scope, ids = "all", []int64{}
	}
	_, err := s.SetHTTPToolCompatSettings(t.Context(), appsettings.HTTPToolCompatSettings{Mode: mode, Scope: scope, APIKeyIDs: ids})
	require.NoError(t, err)
}

func compatReplace(t *testing.T, from, to string) func(*gin.Context) {
	t.Helper()
	return func(c *gin.Context) {
		raw, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		body := strings.Replace(string(raw), from, to, 1)
		require.NotEqual(t, string(raw), body)
		require.True(t, gjson.Valid(body))
		c.Request.Body = io.NopCloser(strings.NewReader(body))
		c.Request.ContentLength = int64(len(body))
	}
}

func httpToolRequest(t *testing.T, h *OpenAIGatewayHandler, stream, store bool, items string, options ...func(*gin.Context)) (int, string) {
	t.Helper()
	c, rec := newOpenAIResponsesFailoverTestContext(t, nil)
	body := fmt.Sprintf(`{"model":"gpt-6.3-astra","stream":%t,"store":%t,"instructions":"fixture","tools":[{"type":"function","name":"read","parameters":{"type":"object"}}],"input":[%s]}`, stream, store, items)
	require.True(t, gjson.Valid(body))
	c.Request.Header.Set("Session-Id", "tool-thread")
	c.Request.Header.Set("User-Agent", "Go-http-client/1.1")
	c.Request.Body = io.NopCloser(strings.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	for _, option := range options {
		option(c)
	}
	h.Responses(c)
	return rec.Code, rec.Body.String()
}

// 验证客户端看到的 item.id 和 call_id 并不相等。上游第二次收到的应当
// 是完整的原始输入、模型输出和唯一一份已执行的工具结果，而不是裸引用。
func TestHTTPToolContinuationRoundTrip(t *testing.T) {
	for _, shape := range []string{"result", "reference", "implicit_reference", "all_references"} {
		for _, pass := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/pass=%t/stream=%t", shape, pass, stream), func(t *testing.T) {
					u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
						httpToolResponse(toolRetryParent), httpToolResponse(toolRetryCompleted),
					}}
					h := httpToolHandler(t, u, pass)
					first := strings.Replace(httpToolFirst, `"content":`, `"prompt_cache_breakpoint":true,"content":`, 1)
					status, parent := httpToolRequest(t, h, stream, true, first)
					require.Equal(t, http.StatusOK, status, parent)
					if stream {
						frame, _, _ := strings.Cut(strings.TrimPrefix(parent, "data: "), "\n")
						parent = gjson.Get(frame, "response").Raw
					}
					call := gjson.Get(parent, "output.1")
					itemID, callID := call.Get("id").Str, call.Get("call_id").Str
					require.NotEmpty(t, itemID, parent)
					require.NotEmpty(t, callID)
					require.NotEqual(t, itemID, callID)
					var prefix string
					switch shape {
					case "reference":
						prefix = `{"type":"item_reference","id":` + handlerMustJSON(t, itemID) + `},`
					case "implicit_reference":
						prefix = `{"id":` + handlerMustJSON(t, itemID) + `},`
					case "all_references":
						prefix = `{"id":` + handlerMustJSON(t, gjson.Get(parent, "output.0.id").Str) + `},{"id":` + handlerMustJSON(t, itemID) + `},`
					}
					result := `{"type":"function_call_output","call_id":` + handlerMustJSON(t, callID) + `,"output":"executed-once"}`
					status, wire := httpToolRequest(t, h, stream, true, prefix+result)
					require.Equal(t, http.StatusOK, status, wire)
					require.Contains(t, wire, "resp_retry")
					require.Equal(t, []int64{1, 1}, u.AccountIDs)
					require.Len(t, u.Bodies, 2)
					require.NotContains(t, string(u.Bodies[0]), "prompt_cache_breakpoint")
					require.NotContains(t, string(u.Bodies[1]), "prompt_cache_breakpoint")
					sent := gjson.GetBytes(u.Bodies[1], "input").Array()
					require.Len(t, sent, 4)
					require.Equal(t, "read fixture", sent[0].Get("content").Str)
					require.Equal(t, "looking now", sent[1].Get("content.0.text").Str)
					require.Equal(t, "function_call", sent[2].Get("type").Str)
					require.Equal(t, "read", sent[2].Get("name").Str)
					require.Equal(t, "{}", sent[2].Get("arguments").Str)
					require.NotEmpty(t, sent[2].Get("call_id").Str)
					require.Equal(t, sent[2].Get("call_id").Str, sent[3].Get("call_id").Str)
					require.Equal(t, "executed-once", sent[3].Get("output").Str)
					require.Equal(t, 1, strings.Count(string(u.Bodies[1]), "executed-once"))
					status, _ = httpToolRequest(t, h, stream, true, prefix+result)
					require.Equal(t, http.StatusBadRequest, status)
					require.Len(t, u.Bodies, 2)
				})
			}
		}
	}
}

func TestHTTPToolContinuationInline(t *testing.T) {
	const assistant = `{"role":"assistant","content":"looking now","tool_calls":[{"type":"function","id":"call_fixture","function":{"name":"read","arguments":"{}"}}]}`
	const second = `{"type":"function_call","id":"fc_b","call_id":"call_b","name":"read","arguments":"{}"}`
	const outputB = `{"type":"function_call_output","call_id":"call_b","output":[{"type":"input_text","text":"value-b"}]}`
	for _, tc := range []struct {
		name, items string
		status      int
	}{
		{"mixed_chat_call", assistant + "," + toolRetryResult, 200},
		{"parallel_reverse", toolRetryCall + "," + second + "," + outputB + "," + toolRetryResult, 200},
		{"later_user", toolRetryCall + "," + toolRetryResult + `,{"role":"user","content":"next"}`, 200},
		{"pending_async", `{"type":"function_call","name":"wait","call_id":"call_wait","arguments":"{}","async":true},` + toolRetryCall + "," + toolRetryResult, 200},
		{"other_tool_family", `{"type":"custom_tool_call","call_id":"other"},{"type":"custom_tool_call","call_id":"other"},` + toolRetryCall + "," + toolRetryResult, 200},
		{"bootstrap", `{"type":"function_call_output","namespace":"agent","name":"browser_tabs","output":"tab context"},` + toolRetryCall + "," + toolRetryResult, 200},
		{"unrelated_call", second + "," + toolRetryResult, 400},
		{"second_orphan", toolRetryCall + "," + toolRetryResult + "," + outputB, 400},
		{"wrong_family", `{"type":"custom_tool_call","call_id":"call_fixture","name":"read","input":"{}"},` + toolRetryResult, 400},
		{"forward_reference", toolRetryResult + "," + toolRetryCall, 400},
		{"replayed_result", toolRetryCall + "," + toolRetryResult + "," + toolRetryResult, 200},
		{"replayed_call", toolRetryCall + "," + toolRetryCall + "," + toolRetryResult, 200},
		{"replayed_then_conflicting", toolRetryCall + "," + toolRetryResult + "," + toolRetryCall + "," + strings.Replace(toolRetryResult, "already read once", "other result", 1), 400},
		{"conflicting_result", toolRetryCall + "," + toolRetryResult + "," + strings.Replace(toolRetryResult, "already read once", "different", 1), 400},
		{"duplicate_call", toolRetryCall + "," + toolRetryResult + "," + toolRetryCall, 400},
		{"ambiguous", toolRetryCall + "," + strings.Replace(toolRetryResult, `"call_fixture"`, `"call_fixture","call_id":"other"`, 1), 400},
		{"missing_arguments", `{"type":"function_call","call_id":"call_fixture","name":"read"},` + toolRetryResult, 400},
		{"missing_name", `{"type":"function_call","call_id":"call_fixture","arguments":"{}"},` + toolRetryResult, 400},
		{"unknown_ref", `{"type":"item_reference","id":"fc_fixture"},` + toolRetryResult, 400},
		{"matching_string_not_evidence", `{"type":"item_reference","id":"call_fixture"},` + toolRetryResult, 400},
		{"unsupported_chat_extension", `{"role":"assistant","content":null,"reasoning_content":"keep","tool_calls":[{"type":"function","id":"call_fixture","function":{"name":"read","arguments":"{}"}}]},` + toolRetryResult, 400},
		{"missing_id", toolRetryCall + `,{"type":"function_call_output","output":"x"}`, 400},
		{"ordinary_named_missing_id", `{"type":"function_call_output","namespace":"codex_app","name":"exec_command","output":"ok"}`, 400},
		{"missing_output", toolRetryCall + `,{"type":"function_call_output","call_id":"call_fixture"}`, 400},
	} {
		for _, pass := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/pass=%t", tc.name, pass), func(t *testing.T) {
				u := &testutil.HttpUpstreamRecorder{Resp: httpToolResponse(toolRetryCompleted)}
				h := httpToolHandler(t, u, pass)
				status, wire := httpToolRequest(t, h, false, false, tc.items)
				require.Equal(t, tc.status, status, wire)
				if status == 400 {
					require.Empty(t, u.Bodies)
					require.Equal(t, "invalid_request_error", gjson.Get(wire, "error.type").Str)
					require.NotContains(t, wire, "call_fixture")
					require.NotContains(t, wire, "already read once")
					return
				}
				require.Len(t, u.Bodies, 1)
				require.Equal(t, 1, strings.Count(string(u.Bodies[0]), "already read once"))
				calls := map[string]bool{}
				for _, item := range gjson.GetBytes(u.Bodies[0], "input").Array() {
					id := item.Get("call_id").Str
					switch item.Get("type").Str {
					case "function_call":
						require.NotEmpty(t, id)
						require.False(t, calls[id], "replayed function call reached upstream")
						calls[id] = true
					case "function_call_output":
						require.True(t, calls[id])
					}
				}
				if tc.name == "mixed_chat_call" {
					require.Contains(t, string(u.Bodies[0]), "looking now")
					require.NotContains(t, string(u.Bodies[0]), `"tool_calls":`)
					require.Equal(t, "read", gjson.GetBytes(u.Bodies[0], "input.1.name").Str)
				}
			})
		}
	}
}

func TestHTTPToolContinuationIsolation(t *testing.T) {
	u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(toolRetryParent), httpToolResponse(toolRetryCompleted)}}
	h := httpToolHandler(t, u, false)
	status, parent := httpToolRequest(t, h, false, true, httpToolFirst)
	require.Equal(t, http.StatusOK, status, parent)
	changeBody := func(from, to string) func(*gin.Context) { return compatReplace(t, from, to) }
	for name, change := range map[string]func(*gin.Context){
		"user": func(c *gin.Context) {
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.User.ID++
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID})
		},
		"key": func(c *gin.Context) {
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.ID++
		},
		"group": func(c *gin.Context) {
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.Group.ID++
			key.GroupID = &key.Group.ID
		},
		"missing_session": func(c *gin.Context) { c.Request.Header.Del("Session-Id") },
		"other_session":   func(c *gin.Context) { c.Request.Header.Set("session-id", "other") },
		"other_thread":    func(c *gin.Context) { c.Request.Header.Set("thread-id", "child") },
		"other_project":   func(c *gin.Context) { c.Request.Header.Set(service.CodexProjectIDHeader, "project") },
		"other_model":     changeBody("gpt-6.3-astra", "gpt-5.1"),
		"other_end_user":  changeBody(`"store":true,`, `"store":true,"metadata":{"user_id":"other"},`),
		"missing_store":   changeBody(`"store":true,`, ""),
		"false_store":     changeBody(`"store":true`, `"store":false`),
		"wrong_item":      changeBody(`"input":[`, `"input":[{"id":"call_fixture"},`),
		"wrong_call":      changeBody(`"call_fixture"`, `"other"`),
		"duplicate_input": changeBody(`"input":[`, `"input":[],"input":[`),
	} {
		status, wire := httpToolRequest(t, h, false, true, toolRetryResult, change)
		require.Equal(t, http.StatusBadRequest, status, "%s: %s", name, wire)
		require.NotContains(t, wire, "read fixture")
		require.Len(t, u.Bodies, 1, name)
	}
	// All failures above are before admission. The legitimate client may still finish.
	status, wire := httpToolRequest(t, h, true, true, toolRetryResult)
	require.Equal(t, http.StatusOK, status, wire)
	require.Contains(t, wire, "resp_retry")
	require.Len(t, u.Bodies, 2)
}

func TestHTTPToolContinuationDoesNotRetainStatelessTurns(t *testing.T) {
	for _, mode := range []string{"store_false", "store_omitted", "no_session", "unknown_owner"} {
		t.Run(mode, func(t *testing.T) {
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(toolRetryParent), httpToolResponse(toolRetryCompleted)}}
			h, _ := compatHandler(t, u, "on", nil, func(accounts *[]service.Account, _ *config.Config) {
				if mode == "unknown_owner" {
					delete((*accounts)[0].Credentials, "chatgpt_account_id")
				}
			})
			status, wire := httpToolRequest(t, h, false, mode != "store_false", httpToolFirst, func(c *gin.Context) {
				if mode == "no_session" {
					c.Request.Header.Del("Session-Id")
				}
				if mode == "store_omitted" {
					raw, err := io.ReadAll(c.Request.Body)
					require.NoError(t, err)
					body := strings.Replace(string(raw), `"store":true,`, "", 1)
					c.Request.Body = io.NopCloser(strings.NewReader(body))
					c.Request.ContentLength = int64(len(body))
				}
			})
			require.Equal(t, http.StatusOK, status, wire)
			status, wire = httpToolRequest(t, h, false, true, toolRetryResult)
			require.Equal(t, http.StatusBadRequest, status, wire)
			require.Contains(t, wire, "response.output")
			require.Len(t, u.Bodies, 1)
			// 不存储也能继续：由客户端带回完整历史，且无需重跑工具。
			status, wire = httpToolRequest(t, h, false, false, httpToolFirst+","+toolRetryCall+","+toolRetryResult)
			require.Equal(t, http.StatusOK, status, wire)
			require.Len(t, u.Bodies, 2)
		})
	}
}

func TestHTTPToolContinuationCallIDReuseAcrossTurns(t *testing.T) {
	const middle = `{"role":"user","content":"intervening message"}`
	const next = `{"role":"user","content":"second task"}`
	other := strings.NewReplacer("resp_parent", "resp_other", "msg_fixture", "msg_other",
		"fc_fixture", "fc_other", "call_fixture", "call_other").Replace(toolRetryParent)
	for _, tc := range []struct {
		name            string
		store           bool
		input, response string
	}{
		{"plain", true, middle, toolRetryCompleted},
		{"plain_stateless", false, middle, toolRetryCompleted},
		{"another_call", true, middle, other},
		{"another_call_stateless", false, middle, other},
		{"consumed", true, toolRetryResult, toolRetryCompleted},
	} {
		for _, id := range []string{"call_fixture", "call_second"} {
			t.Run(tc.name+"/"+id, func(t *testing.T) {
				second := strings.NewReplacer("resp_parent", "resp_second", "msg_fixture", "msg_second",
					"fc_fixture", "fc_second", "call_fixture", id, `"name":"read"`, `"name":"read_second"`).Replace(toolRetryParent)
				u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
					httpToolResponse(toolRetryParent), httpToolResponse(tc.response),
					httpToolResponse(second), httpToolResponse(toolRetryCompleted),
				}}
				h := httpToolHandler(t, u, false)
				useSecond := compatReplace(t, `"name":"read"`, `"name":"read_second"`)
				status, first := httpToolRequest(t, h, false, true, httpToolFirst)
				require.Equal(t, http.StatusOK, status, first)
				require.Equal(t, "call_fixture", gjson.Get(first, "output.1.call_id").Str)
				require.Equal(t, "fc_fixture", gjson.Get(first, "output.1.id").Str)
				status, wire := httpToolRequest(t, h, false, tc.store, tc.input)
				require.Equal(t, http.StatusOK, status, wire)
				status, wire = httpToolRequest(t, h, false, true, next, useSecond)
				require.Equal(t, http.StatusOK, status, wire)
				require.Equal(t, id, gjson.Get(wire, "output.1.call_id").Str)
				require.Equal(t, "fc_second", gjson.Get(wire, "output.1.id").Str)

				// 旧回执迟到时，不能仅凭复用的 call_id 把它交给 read_second。
				status, wire = httpToolRequest(t, h, false, true, toolRetryResult, useSecond)
				require.Equal(t, http.StatusBadRequest, status, wire)
				require.Len(t, u.Bodies, 3)

				wantName, wantOutput := "read", "already read once"
				if id == "call_fixture" {
					full := httpToolFirst + "," + gjson.Get(first, "output.0").Raw + "," + toolRetryCall + "," + toolRetryResult
					status, wire = httpToolRequest(t, h, false, false, full)
				} else {
					wantName, wantOutput = "read_second", "fresh result"
					result := `{"type":"function_call_output","call_id":"call_second","output":"fresh result"}`
					status, wire = httpToolRequest(t, h, false, true, result, useSecond)
				}
				require.Equal(t, http.StatusOK, status, wire)
				require.Len(t, u.Bodies, 4)
				sent := gjson.GetBytes(u.LastBody, "input")
				require.Equal(t, wantName, sent.Get(`#(type=="function_call").name`).Str)
				require.Equal(t, wantOutput, sent.Get(`#(type=="function_call_output").output`).Str)
			})
		}
	}
}

func TestHTTPToolContinuationJSONAPIKey(t *testing.T) {
	jsonResponse := func(event string) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(gjson.Get(event, "response").Raw))}
	}
	for _, pass := range []bool{false, true} {
		t.Run(fmt.Sprintf("pass=%t", pass), func(t *testing.T) {
			second := strings.NewReplacer("resp_parent", "resp_two", "call_fixture", "call_second", "fc_fixture", "fc_second", "msg_fixture", "msg_second").Replace(toolRetryParent)
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{jsonResponse(toolRetryParent), jsonResponse(second), jsonResponse(toolRetryCompleted)}}
			h, _ := compatHandler(t, u, "on", nil, func(accounts *[]service.Account, _ *config.Config) {
				a := &(*accounts)[0]
				a.Type = service.AccountTypeAPIKey
				a.Credentials = map[string]any{"api_key": "fixture"}
				a.Extra = map[string]any{"openai_passthrough": pass, "openai_responses_supported": true}
			})
			for _, items := range []string{httpToolFirst, toolRetryResult, `{"type":"function_call_output","call_id":"call_second","output":"second result"}`} {
				status, wire := httpToolRequest(t, h, false, true, items)
				require.Equal(t, http.StatusOK, status, wire)
			}
			require.Len(t, u.Bodies, 3)
			items := gjson.GetBytes(u.Bodies[2], "input").Array()
			require.Len(t, items, 7)
			require.Equal(t, "read fixture", items[0].Get("content").Str)
			require.Equal(t, "already read once", items[3].Get("output").Str)
			require.Equal(t, "second result", items[6].Get("output").Str)
		})
	}
}

func TestHTTPToolContinuationChecksAccountAfterAdmission(t *testing.T) {
	u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(toolRetryParent), httpToolResponse(toolRetryCompleted)}}
	credentials := map[string]any{"access_token": "fixture", "chatgpt_account_id": "owner-one"}
	h, _ := compatHandler(t, u, "on", nil, func(accounts *[]service.Account, _ *config.Config) {
		(*accounts)[0].Credentials = credentials
	})
	status, wire := httpToolRequest(t, h, false, true, httpToolFirst)
	require.Equal(t, http.StatusOK, status, wire)
	credentials["chatgpt_account_id"] = "owner-two"
	status, wire = httpToolRequest(t, h, false, true, toolRetryResult)
	require.Equal(t, http.StatusConflict, status, wire)
	require.Len(t, u.Bodies, 1)
	require.NotContains(t, wire, "owner-one")
	require.NotContains(t, wire, "owner-two")
}

func TestHTTPToolContinuationNoFailoverOrReplay(t *testing.T) {
	for _, pass := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, failure := range []string{"http_503", "response_failed"} {
				t.Run(fmt.Sprintf("%s/pass=%t/stream=%t", failure, pass, stream), func(t *testing.T) {
					rejected := httpToolResponse(toolRetryFailure)
					if failure == "http_503" {
						rejected = &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Content-Type": {"application/json"}},
							Body: io.NopCloser(strings.NewReader(`{"error":` + toolRetryError + `}`))}
					}
					u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
						httpToolResponse(toolRetryParent), rejected, httpToolResponse(toolRetryCompleted),
					}}
					settings := appsettings.NewSettingService(testutil.NewSettingRepositoryStub(), &config.Config{})
					setCompatMode(t, settings, "on", nil)
					h := newResponsesHandlerWithSettings(t, u, settings, func(accounts *[]service.Account, _ *config.Config) {
						for i := range *accounts {
							a := &(*accounts)[i]
							a.Credentials["chatgpt_account_id"] = a.Name
							a.Extra = map[string]any{"openai_passthrough": pass}
						}
					})
					status, wire := httpToolRequest(t, h, stream, true, httpToolFirst)
					require.Equal(t, http.StatusOK, status, wire)
					status, wire = httpToolRequest(t, h, stream, true, toolRetryResult)
					require.NotContains(t, wire, "resp_retry")
					require.True(t, status >= 400 || strings.Contains(wire, "response.failed") || strings.Contains(wire, `"error"`), wire)
					require.Len(t, u.Bodies, 2, "a restored result must not be replayed")
					require.Equal(t, u.AccountIDs[0], u.AccountIDs[1])
					status, wire = httpToolRequest(t, h, stream, true, toolRetryResult)
					require.Equal(t, http.StatusBadRequest, status, wire)
					require.Len(t, u.Bodies, 2)
				})
			}
		}
	}
}

type failedToolWriter struct{ gin.ResponseWriter }

func (failedToolWriter) Write([]byte) (int, error)       { return 0, io.ErrClosedPipe }
func (failedToolWriter) WriteString(string) (int, error) { return 0, io.ErrClosedPipe }

func TestHTTPToolContinuationRejectsIncompleteResponses(t *testing.T) {
	const onlyItem = `{"type":"response.output_item.done","output_index":0,"item":` + toolRetryCall + `}`
	for _, pass := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, mode := range []string{"no_terminal", "sparse_terminal", "incomplete", "canceled", "write_error"} {
				t.Run(fmt.Sprintf("%s/pass=%t/stream=%t", mode, pass, stream), func(t *testing.T) {
					event := toolRetryParent
					switch mode {
					case "no_terminal":
						event = onlyItem
					case "sparse_terminal":
						event = onlyItem + "\n\ndata: " + toolRetryCompleted
					case "incomplete":
						event = strings.ReplaceAll(event, "completed", "incomplete")
					}
					u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(event), httpToolResponse(toolRetryCompleted)}}
					h := httpToolHandler(t, u, pass)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					if mode == "canceled" {
						u.OnDo = cancel
					}
					httpToolRequest(t, h, stream, true, httpToolFirst, func(c *gin.Context) {
						c.Request = c.Request.WithContext(ctx)
						if mode == "write_error" {
							c.Writer = failedToolWriter{c.Writer}
						}
					})
					require.Len(t, u.Bodies, 1)
					status, wire := httpToolRequest(t, h, false, true, toolRetryResult)
					require.Equal(t, http.StatusBadRequest, status, wire)
					require.Len(t, u.Bodies, 1, "a failed or reconstructed response is not proof")
				})
			}
		}
	}
}

func TestHTTPToolContinuationEnforcesExpandedBodyLimit(t *testing.T) {
	u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{httpToolResponse(toolRetryParent), httpToolResponse(toolRetryCompleted)}}
	h := httpToolHandler(t, u, false)
	status, wire := httpToolRequest(t, h, false, true, httpToolFirst)
	require.Equal(t, http.StatusOK, status, wire)
	status, wire = httpToolRequest(t, h, false, true, toolRetryResult, func(c *gin.Context) {
		h.cfg.Gateway.MaxBodySize = c.Request.ContentLength
	})
	require.Equal(t, http.StatusRequestEntityTooLarge, status, wire)
	require.Len(t, u.Bodies, 1)
	h.cfg.Gateway.MaxBodySize = 1 << 20
	status, wire = httpToolRequest(t, h, false, true, toolRetryResult)
	require.Equal(t, http.StatusOK, status, wire)
	require.Len(t, u.Bodies, 2)
}

type concurrentToolUpstream struct {
	service.HTTPUpstream
	calls atomic.Int32
}

func (u *concurrentToolUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if u.calls.Add(1) == 1 {
		return httpToolResponse(toolRetryParent), nil
	}
	return httpToolResponse(toolRetryCompleted), nil
}

func TestHTTPToolContinuationConcurrentRequests(t *testing.T) {
	u := &concurrentToolUpstream{}
	h, _ := compatHandler(t, u, "on", nil)
	status, wire := httpToolRequest(t, h, false, true, httpToolFirst)
	require.Equal(t, http.StatusOK, status, wire)
	start := make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		c, rec := newOpenAIResponsesFailoverTestContext(t, t.Context())
		body := `{"model":"gpt-6.3-astra","stream":false,"store":true,"instructions":"fixture","input":[` + toolRetryResult + `]}`
		c.Request.Header.Set("Session-Id", "tool-thread")
		c.Request.Header.Set("User-Agent", "Go-http-client/1.1")
		c.Request.Body = io.NopCloser(strings.NewReader(body))
		c.Request.ContentLength = int64(len(body))
		wg.Go(func() {
			<-start
			h.Responses(c)
			codes[i] = rec.Code
		})
	}
	close(start)
	wg.Wait()
	success := 0
	for _, code := range codes {
		require.Contains(t, []int{http.StatusOK, http.StatusBadRequest, http.StatusConflict}, code)
		if code == http.StatusOK {
			success++
		}
	}
	require.Equal(t, 1, success)
	require.EqualValues(t, 2, u.calls.Load(), "one parent and exactly one continuation")
}
