package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func observeSessionOutputItem(c *httpWSSessionOutputCollector, index int, item string) {
	c.Observe([]byte(fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":%s}`, index, item)), "response.output_item.done")
}

func completeSessionOutput(c *httpWSSessionOutputCollector, output string) {
	c.Observe([]byte(`{"type":"response.completed","response":{"id":"resp_output","status":"completed","output":`+output+`}}`), "response.completed")
}

func TestHTTPWSSessionOutputSparseTerminalPreservesIndexOrderAndTools(t *testing.T) {
	items := []string{
		`{"type":"reasoning","id":"rs_1","encrypted_content":"opaque"}`,
		`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":"{}","status":"completed"}`,
		`{"type":"custom_tool_call","id":"ct_1","call_id":"call_2","name":"run","input":"echo hi","status":"completed"}`,
	}
	var collector httpWSSessionOutputCollector
	for _, index := range []int{2, 0, 1} {
		observeSessionOutputItem(&collector, index, items[index])
	}
	completeSessionOutput(&collector, `[]`)
	output, ok := collector.Output()
	require.True(t, ok)
	require.JSONEq(t, `[`+strings.Join(items, ",")+`]`, string(output))

	plan, err := PlanHTTPWSSessionTurn([]byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"lookup"}]}`), "scope", 7, nil)
	require.NoError(t, err)
	checkpoint, ok, err := CompleteHTTPWSSessionTurn(plan, "resp_output", output)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, checkpoint.InputItemHashes, 4)
	require.Equal(t, map[string]string{"call_1": "function_call_output", "call_2": "custom_tool_call_output"}, checkpoint.PendingToolCalls)
}

func TestHTTPWSSessionOutputToolSearchClientAndServerOwnership(t *testing.T) {
	client := `{"type":"tool_search_call","id":"tsc_1","call_id":"search_1","execution":"client","arguments":{"query":"lookup"},"status":"completed"}`
	var collector httpWSSessionOutputCollector
	completeSessionOutput(&collector, `[`+client+`]`)
	output, ok := collector.Output()
	require.True(t, ok)
	plan, err := PlanHTTPWSSessionTurn([]byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"lookup"}]}`), "scope", 7, nil)
	require.NoError(t, err)
	checkpoint, ok, err := CompleteHTTPWSSessionTurn(plan, "resp_search", output)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, map[string]string{"search_1": "tool_search_output"}, checkpoint.PendingToolCalls)

	server := `{"type":"tool_search_call","id":"tsc_2","execution":"server","arguments":null,"status":"completed"}`
	collector = httpWSSessionOutputCollector{}
	completeSessionOutput(&collector, `[`+server+`]`)
	output, ok = collector.Output()
	require.True(t, ok)
	plan, err = PlanHTTPWSSessionTurn([]byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"lookup"}]}`), "scope", 7, nil)
	require.NoError(t, err)
	checkpoint, ok, err = CompleteHTTPWSSessionTurn(plan, "resp_server_search", output)
	require.NoError(t, err)
	require.True(t, ok)
	require.Empty(t, checkpoint.PendingToolCalls)
}

func TestHTTPWSSessionOutputTerminalMergesKnownSparseAndMissingItems(t *testing.T) {
	first := `{"type":"message","id":"msg_1","role":"assistant","content":"one"}`
	second := `{"type":"message","id":"msg_2","role":"assistant","content":"two"}`
	for _, test := range []struct {
		name     string
		done     []int
		terminal string
	}{
		{"full terminal", nil, `[` + first + `,` + second + `]`},
		{"sparse terminal", []int{0, 1}, `[` + second + `]`},
		{"terminal fills gap", []int{1}, `[` + first + `,` + second + `]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var collector httpWSSessionOutputCollector
			for _, index := range test.done {
				observeSessionOutputItem(&collector, index, []string{first, second}[index])
			}
			completeSessionOutput(&collector, test.terminal)
			output, ok := collector.Output()
			require.True(t, ok)
			require.JSONEq(t, `[`+first+`,`+second+`]`, string(output))
		})
	}
}

func TestHTTPWSSessionOutputRejectsAmbiguousOrIncompleteHistory(t *testing.T) {
	first := `{"type":"message","id":"msg_1","role":"assistant","content":"one"}`
	second := `{"type":"message","id":"msg_2","role":"assistant","content":"two"}`
	for _, test := range []struct {
		name     string
		indexes  []int
		items    []string
		terminal string
	}{
		{"duplicate done", []int{0, 0}, []string{first, first}, `[]`},
		{"conflicting terminal", []int{0}, []string{first}, `[{"type":"message","id":"msg_1","role":"assistant","content":"changed"}]`},
		{"reordered terminal", []int{0, 1}, []string{first, second}, `[` + second + `,` + first + `]`},
		{"missing index", []int{1}, []string{second}, `[]`},
		{"duplicate id", []int{0, 1}, []string{first, first}, `[]`},
		{"duplicate terminal id", nil, nil, `[` + first + `,` + first + `]`},
		{"duplicate tool call id", nil, nil, `[{"type":"function_call","id":"fc_1","call_id":"same","name":"a","arguments":"{}"},{"type":"custom_tool_call","id":"ct_2","call_id":"same","name":"b","input":"text"}]`},
		{"tool without call id", nil, nil, `[{"type":"function_call","id":"fc_1","name":"a","arguments":"{}"}]`},
		{"output side tool result", nil, nil, `[{"type":"function_call_output","call_id":"call_1","output":"unexpected"}]`},
		{"unfinished item", nil, nil, `[{"type":"message","id":"msg_1","status":"in_progress","role":"assistant","content":"one"}]`},
		{"non array output", nil, nil, `null`},
		{"duplicate item property", nil, nil, `[{"type":"message","id":"msg_1","id":"msg_2"}]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var collector httpWSSessionOutputCollector
			for i, index := range test.indexes {
				observeSessionOutputItem(&collector, index, test.items[i])
			}
			completeSessionOutput(&collector, test.terminal)
			output, ok := collector.Output()
			require.False(t, ok)
			require.Nil(t, output)
		})
	}
}

func TestHTTPWSSessionOutputCanonicalCrossCheckAndBufferOwnership(t *testing.T) {
	message := []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_1","content":"hello","large":9007199254740993}}`)
	var collector httpWSSessionOutputCollector
	collector.Observe(message, "response.output_item.done")
	for i := range message {
		message[i] = 'x'
	}
	completeSessionOutput(&collector, `[{ "large":9007199254740993, "content":"hello", "id":"msg_1", "type":"message" }]`)
	output, ok := collector.Output()
	require.True(t, ok)
	require.Contains(t, string(output), "9007199254740993")
	require.Contains(t, string(output), "hello")
}

func TestHTTPWSSessionOutputRequiresSuccessfulTerminal(t *testing.T) {
	for _, event := range []string{
		`{"type":"response.failed","response":{"status":"failed"}}`,
		`{"type":"response.incomplete","response":{"status":"incomplete"}}`,
		`{"type":"error","error":{"code":"upstream_error"}}`,
		`{"type":"response.completed","response":{"status":"failed","output":[]}}`,
		`{"type":"response.completed","response":{"error":{"code":"bad"},"output":[]}}`,
		`{"type":"response.completed","response":{"incomplete_details":{"reason":"limit"},"output":[]}}`,
	} {
		t.Run(event, func(t *testing.T) {
			var envelope struct{ Type string }
			require.NoError(t, json.Unmarshal([]byte(event), &envelope))
			var collector httpWSSessionOutputCollector
			observeSessionOutputItem(&collector, 0, `{"type":"message","id":"msg_1","content":"text"}`)
			_, ok := collector.Output()
			require.False(t, ok, "done items alone cannot publish a checkpoint")
			collector.Observe([]byte(event), envelope.Type)
			_, ok = collector.Output()
			require.False(t, ok)
		})
	}
}

func TestHTTPWSSessionOutputAddedIdentityAndUnfinishedSlots(t *testing.T) {
	var completed httpWSSessionOutputCollector
	completed.Observe([]byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1"}}`), "response.output_item.added")
	observeSessionOutputItem(&completed, 0, `{"type":"message","id":"msg_1","content":"text"}`)
	completeSessionOutput(&completed, `[]`)
	output, ok := completed.Output()
	require.True(t, ok)
	require.JSONEq(t, `[{"type":"message","id":"msg_1","content":"text"}]`, string(output))

	for _, done := range []string{"", `{"type":"message","id":"different","content":"text"}`} {
		var collector httpWSSessionOutputCollector
		collector.Observe([]byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1"}}`), "response.output_item.added")
		if done != "" {
			observeSessionOutputItem(&collector, 0, done)
		}
		completeSessionOutput(&collector, `[]`)
		_, ok := collector.Output()
		require.False(t, ok)
	}
}

func TestHTTPWSSessionOutputBounds(t *testing.T) {
	t.Run("item count", func(t *testing.T) {
		items := make([]string, httpWSSessionOutputMaxItems)
		for i := range items {
			items[i] = fmt.Sprintf(`{"type":"message","id":"msg_%d","content":"text"}`, i)
		}
		var collector httpWSSessionOutputCollector
		completeSessionOutput(&collector, `[`+strings.Join(items, ",")+`]`)
		_, ok := collector.Output()
		require.True(t, ok)
		collector = httpWSSessionOutputCollector{}
		completeSessionOutput(&collector, `[`+strings.Join(append(items, `{"type":"message","id":"overflow"}`), ",")+`]`)
		_, ok = collector.Output()
		require.False(t, ok)
	})
	t.Run("indexes", func(t *testing.T) {
		for _, index := range []string{"-1", "0.5", "2048", `"0"`, "null"} {
			var collector httpWSSessionOutputCollector
			collector.Observe([]byte(`{"type":"response.output_item.done","output_index":`+index+`,"item":{"type":"message","id":"msg_1"}}`), "response.output_item.done")
			completeSessionOutput(&collector, `[]`)
			_, ok := collector.Output()
			require.False(t, ok, index)
		}
	})
	t.Run("retained bytes", func(t *testing.T) {
		var collector httpWSSessionOutputCollector
		text := strings.Repeat("x", 1<<20)
		for i := 0; i < 8; i++ {
			observeSessionOutputItem(&collector, i, fmt.Sprintf(`{"type":"message","id":"msg_%d","content":"%s"}`, i, text))
		}
		completeSessionOutput(&collector, `[]`)
		_, ok := collector.Output()
		require.False(t, ok)
		require.Empty(t, collector.items, "over-limit payloads are released immediately")
	})
}
