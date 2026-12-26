package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func siwcReductionFixture(outputs ...any) []any {
	input := []any{map[string]any{"role": "user", "content": "first"}}
	for i, output := range outputs {
		id := fmt.Sprintf("private_call_%d", i)
		input = append(input,
			map[string]any{"type": "function_call", "name": "read", "arguments": "{}", "call_id": id},
			map[string]any{"type": "function_call_output", "call_id": id, "output": output},
		)
	}
	return append(input,
		map[string]any{"type": "message", "role": "assistant", "phase": "final_answer", "content": []any{map[string]any{"type": "output_text", "text": "done"}}},
		map[string]any{"role": "user", "content": "next"},
	)
}

func TestSIWCHistoryAgentProtectionBeyondDiagnosticBudget(t *testing.T) {
	input := siwcReductionFixture(strings.Repeat("result", 12000), strings.Repeat("result", 12000))
	for len(input) < siwcInputLimit {
		input = append(input, map[string]any{"role": "user", "content": "history"})
	}
	input = append(input, map[string]any{"type": "agent_message", "content": "agent text"})
	payload, err := json.Marshal(map[string]any{"model": "gpt-5.4", "input": input})
	require.NoError(t, err)
	payload = append(payload, bytes.Repeat([]byte(" "), siwcHistoryThreshold-len(payload))...)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	c.Request.Header.Set(siwcHistoryHeader, "dedup")
	_, account, _ := siwcForwardFixture(false)
	prepared, err := prepareSIWCHTTPRequest(c, account, payload, siwcTransportHTTP)
	require.NoError(t, err)
	require.True(t, c.GetBool(siwcAgentHistoryKey))
	require.True(t, bytes.Equal(prepared, reduceSIWCHistoryForRequest(c, prepared)))
}

func TestSIWCHistoryReductionPreservesCompleteSourceAndCurrentTurn(t *testing.T) {
	long := strings.Repeat("tool line\n", 10000)
	different := long[:len(long)-1] + "!"
	input := siwcReductionFixture(long, long, long, different)
	input[3] = map[string]any{"type": "custom_tool_call", "name": "read", "input": "file", "call_id": "private_call_1"}
	item, ok := input[4].(map[string]any)
	require.True(t, ok)
	item["type"] = "custom_tool_call_output"
	input = append(input,
		map[string]any{"role": "developer", "content": long},
		map[string]any{"type": "reasoning", "encrypted_content": long},
		map[string]any{"type": "function_call", "name": "read", "call_id": "last"},
		map[string]any{"type": "function_call_output", "call_id": "last", "output": long},
		map[string]any{"role": "assistant", "content": "final reply with no follow-up yet"},
	)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	payload, err := json.Marshal(input)
	require.NoError(t, err)
	// 以空白填充到精确阈值，并确认大整数和原始格式均未改写。
	body := []byte(`{"extra": 9007199254740993, "input": ` + string(payload) + `}`)
	body = append(body, bytes.Repeat([]byte(" "), siwcHistoryThreshold-len(body))...)
	require.True(t, bytes.Equal(body, reduceSIWCHistoryForRequest(c, body)))
	c.Request.Header.Set(siwcHistoryHeader, "dedup")
	short := body[:len(body)-1]
	require.True(t, bytes.Equal(short, reduceSIWCHistoryForRequest(c, short)))
	for _, prefix := range []string{`"previous_response_id":"resp_1",`, `"generate":false,`} {
		skip := append([]byte("{"+prefix), body[1:]...)
		require.True(t, bytes.Equal(skip, reduceSIWCHistoryForRequest(c, skip)))
	}
	for _, extra := range []string{`{"type":"agent_message"},`, strings.Repeat("{},", siwcHistoryItemLimit)} {
		skip := bytes.Replace(body, []byte("["), []byte("["+extra), 1)
		require.True(t, bytes.Equal(skip, reduceSIWCHistoryForRequest(c, skip)))
	}
	reduced := reduceSIWCHistoryForRequest(c, body)
	require.Less(t, len(reduced), len(body))
	for _, index := range []int{4, 6} {
		output := gjson.GetBytes(reduced, fmt.Sprintf("input.%d.output", index)).Str
		require.Contains(t, output, "identical to input[2].output")
		require.NotContains(t, output, "private")
	}
	require.True(t, bytes.Equal(reduced, reduceSIWCHistoryForRequest(c, reduced)))
	marker := fmt.Sprintf("%s, identical to input[2].output (%d UTF-8 bytes)]", siwcDuplicatePrefix, len(long))
	encoded, err := json.Marshal(long)
	require.NoError(t, err)
	require.True(t, bytes.Equal(body, bytes.ReplaceAll(reduced, []byte(`"`+marker+`"`), encoded)))
}

func TestSIWCHistoryReductionSkipsProtectedHistory(t *testing.T) {
	text := strings.Repeat("long line\n", 10000)
	for _, test := range []struct {
		name   string
		mutate func([]any) []any
	}{
		{"no earlier user", func(in []any) []any { return in[1:] }},
		{"no later user", func(in []any) []any { return in[:4] }},
		{"steering", func(in []any) []any { return append(in[:3], in[4]) }},
		{"commentary", func(in []any) []any {
			item, ok := in[3].(map[string]any)
			if ok {
				item["phase"] = "commentary"
			}
			return in
		}},
		{"blank reply", func(in []any) []any {
			if item, ok := in[3].(map[string]any); ok {
				item["content"] = "  "
			}
			return in
		}},
		{"empty parts", func(in []any) []any {
			if item, ok := in[3].(map[string]any); ok {
				item["content"] = []any{}
			}
			return in
		}},
		{"incomplete", func(in []any) []any {
			if item, ok := in[3].(map[string]any); ok {
				item["status"] = "incomplete"
			}
			return in
		}},
		{"unfinished call", func(in []any) []any {
			if item, ok := in[1].(map[string]any); ok {
				item["status"] = "in_progress"
			}
			return in
		}},
		{"encrypted arguments", func(in []any) []any {
			if item, ok := in[1].(map[string]any); ok {
				item["encrypted_function_args"] = "opaque"
			}
			return in
		}},
		{"encrypted output", func(in []any) []any {
			if item, ok := in[2].(map[string]any); ok {
				item["encrypted_content"] = "opaque"
			}
			return in
		}},
		{"extra output metadata", func(in []any) []any {
			if item, ok := in[2].(map[string]any); ok {
				item["annotations"] = []any{}
			}
			return in
		}},
		{"referenced result", func(in []any) []any {
			if item, ok := in[2].(map[string]any); ok {
				item["id"] = "result"
			}
			return append(in, map[string]any{"type": "item_reference", "id": "result"})
		}},
		{"compaction", func(in []any) []any {
			return append(in, map[string]any{"type": "compaction_summary", "encrypted_content": "opaque"})
		}},
		{"orphan", func(in []any) []any { return append(in[:1], in[2:]...) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := test.mutate(siwcReductionFixture(text))
			require.Empty(t, siwcHistoricalOutputs(input))
		})
	}
}

func TestSIWCHistoryReductionDistinguishesSteeringFromTurnBoundaries(t *testing.T) {
	text := strings.Repeat("log entry\n", 10000)
	input := siwcReductionFixture(text, text)
	input = input[:len(input)-1]
	input = append(input,
		map[string]any{"type": "function_call", "name": "read", "call_id": "steered"},
		map[string]any{"type": "function_call_output", "call_id": "steered", "output": text},
		map[string]any{"role": "user", "content": "also read the next file"},
		map[string]any{"type": "function_call", "name": "read", "call_id": "new"},
		map[string]any{"type": "function_call_output", "call_id": "new", "output": text},
	)
	require.Empty(t, siwcHistoricalOutputs(input), "a tool step after the apparent final answer keeps the turn open")
}

func TestSIWCHistoryReductionRequiresExplicitFinalEvidence(t *testing.T) {
	text := strings.Repeat("log entry\n", 10000)
	input := siwcReductionFixture(text)
	for _, final := range []map[string]any{
		{"role": "assistant", "content": "done"},
		{"role": "assistant", "status": "in_progress", "phase": "final_answer", "content": "done"},
		{"role": "assistant", "status": "incomplete", "phase": "final_answer", "content": "done"},
		{"role": "assistant", "status": "completed", "phase": "commentary", "content": "done"},
	} {
		input[3] = final
		require.Empty(t, siwcHistoricalOutputs(input))
	}
	input[3] = map[string]any{"role": "assistant", "status": "completed", "content": "done"}
	require.Equal(t, []int{2}, siwcHistoricalOutputs(input))
}

func TestSIWCHistoryReductionSkipsStructuredOutputs(t *testing.T) {
	text := strings.Repeat("x", 2*siwcHistoryOutputLimit)
	for _, output := range []any{
		[]any{map[string]any{"type": "input_file", "file_data": text}},
		[]any{map[string]any{"type": "input_text", "text": text}},
		"  {\"key\":\"" + text + "\"}", "[\"" + text + "\"]", "\"" + text + "\"",
		"\ufeff {\"key\":\"" + text + "\"}", "<result>" + text + "</result>",
		"DATA:image/png;base64," + text, "gAAAAA" + text + "==", text + "\x00",
	} {
		require.Empty(t, siwcHistoricalOutputs(siwcReductionFixture(output, output)))
	}
}
