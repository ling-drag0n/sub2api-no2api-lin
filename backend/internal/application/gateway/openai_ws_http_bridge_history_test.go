package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/stretchr/testify/require"
)

func TestOpenAIWSBridgeHistoryBudgetAcrossConnections(t *testing.T) {
	var sessions [9]openAIWSBridgeHistoryBudget
	for i := range sessions {
		t.Cleanup(sessions[i].reset)
		if i == 8 {
			require.False(t, sessions[i].reserve(1))
			break
		}
		require.True(t, sessions[i].reserve(openAIWSBridgeHistoryLimit))
		require.False(t, sessions[i].reserve(1))
	}
	sessions[0].reset()
	require.True(t, sessions[8].reserveInput([]byte(`{"input":[{"type":"message"}]}`)))
}

func TestOpenAIWSBridgeReplayCollectorRejectsTruncatedHistory(t *testing.T) {
	var budget openAIWSBridgeHistoryBudget
	t.Cleanup(budget.reset)
	collector := &openAIWSToolCallReplayCollector{budget: &budget}
	call := []byte(`{"item":{"type":"function_call","id":"call","arguments":"{}"}}`)
	collector.AddEvent("response.output_item.done", call)
	initial := budget.bytes
	collector.AddEvent("response.output_item.done", call)
	require.Equal(t, initial, budget.bytes)
	for i := 0; i < openaiws.OpenAIWSAccountFailoverReplayMaxItems; i++ {
		event := fmt.Appendf(nil, `{"item":{"type":"message","id":"msg_%d"}}`, i)
		collector.AddEvent("response.output_item.done", event)
	}
	require.True(t, collector.allTruncated)
	require.Empty(t, collector.AllItems())
	require.Len(t, collector.Items(), 1)
	require.True(t, budget.reserve(openAIWSBridgeHistoryLimit-budget.bytes-1))
	collector.AddEvent("response.output_item.done", []byte(strings.ReplaceAll(string(call), `"call"`, `"second"`)))
	require.True(t, collector.toolOverflow)
	require.Empty(t, collector.Items())
}

func TestWSReplayOutputCoverage(t *testing.T) {
	const first = `{"type":"message","id":"a","content":[{"type":"output_text","text":"A"}]}`
	const final = `{"type":"message","id":"a","content":[{"type":"output_text","text":"final answer"}]}`
	const second = `{"type":"function_call","id":"b","call_id":"c","name":"read","arguments":"{}"}`
	for _, tc := range []struct {
		name, terminal, want string
	}{
		{"sparse", second, first + "," + second},
		{"newer", final + "," + second, final + "," + second},
		{"missing call", final, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var budget openAIWSBridgeHistoryBudget
			defer budget.reset()
			c := openAIWSToolCallReplayCollector{budget: &budget, allOnly: true}
			c.AddEvent("response.output_text.delta", []byte(`{"output_index":0,"item_id":"a","delta":"A"}`))
			c.AddEvent("response.output_item.done", []byte(`{"output_index":0,"item":`+first+`}`))
			c.AddEvent("response.function_call_arguments.delta", []byte(`{"output_index":1,"item_id":"b","delta":"{}"}`))
			c.AddEvent("response.completed", []byte(`{"response":{"output":[`+tc.terminal+`]}}`))
			require.Equal(t, tc.want != "", c.ReplayComplete())
			if tc.want != "" {
				items, err := json.Marshal(c.AllItems())
				require.NoError(t, err)
				require.JSONEq(t, "["+tc.want+"]", string(items))
				require.Equal(t, len(tc.want)-1, c.allBytes)
				require.EqualValues(t, c.allBytes+2+2*openAIWSBridgeHistoryItemOverhead, budget.bytes)
			}
		})
	}
}

func TestWSReplaySparseTerminalPreservesIndexes(t *testing.T) {
	const first = `{"id":"a","type":"message","text":"A"}`
	const second = `{"id":"b","type":"message","text":"B"}`
	c := openAIWSToolCallReplayCollector{allOnly: true}
	c.AddEvent("response.output_item.done", []byte(`{"output_index":1,"item":`+second+`}`))
	c.AddEvent("response.completed", []byte(`{"response":{"output":[`+first+`]}}`))
	require.True(t, c.ReplayComplete())
	require.Equal(t, []json.RawMessage{[]byte(first), []byte(second)}, c.AllItems())
}

func TestWSReplayToolOnlyUsesFinalArguments(t *testing.T) {
	const call = `{"type":"function_call","id":"fc_1","call_id":"c","name":"read","arguments":"{}"}`
	var c openAIWSToolCallReplayCollector
	c.AddEvent("response.output_item.done", []byte(`{"output_index":0,"item":`+strings.Replace(call, "{}", "draft", 1)+`}`))
	c.AddEvent("response.completed", []byte(`{"response":{"output":[`+call+`]}}`))
	require.True(t, c.ReplayComplete())
	require.Equal(t, []json.RawMessage{[]byte(call)}, c.Items())
}

func TestWSReplayMissingDeliveredOutput(t *testing.T) {
	var budget openAIWSBridgeHistoryBudget
	defer budget.reset()
	d := openAIWSBridgeDelivery{budget: &budget}
	var h openAIWSToolHistory
	defer h.stop()
	h.begin([]byte(`{"input":"question"}`), "model")
	delta := []byte(`{"type":"response.output_text.delta","output_index":0,"item_id":"m","delta":"answer"}`)
	end := []byte(`{"type":"response.completed","response":{"id":"resp_1","output":[]}}`)
	d.record(delta)
	h.observe("response.output_text.delta", delta)
	d.record(end)
	h.observe("response.completed", end)
	require.Empty(t, d.parent)
	require.True(t, d.lost)
	require.True(t, h.invalid)
}

func TestWSReplayCoverageChecksSelectedItems(t *testing.T) {
	const answer = `{"id":"m","type":"message","content":[{"type":"output_text","text":"hello"}]}`
	const other = `{"id":"n","type":"message","content":[{"type":"output_text","text":"other"}]}`
	for _, tc := range []struct {
		name, delta, done, terminal string
		complete                    bool
	}{
		{"index only", `"output_index":1`, "", other + "," + answer, true},
		{"wrong index", `"output_index":1`, "", answer, false},
		{"id only", `"item_id":"m"`, answer, "", true},
		{"different item at index", `"item_id":"m","output_index":0`, "", other, false},
		{"empty item", `"item_id":"m"`, "", `{"id":"m","type":"message","content":[]}`, false},
		{"wrong type", `"item_id":"m"`, "", `{"id":"m","type":"reasoning","summary":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var budget openAIWSBridgeHistoryBudget
			defer budget.reset()
			d := openAIWSBridgeDelivery{budget: &budget}
			c := openAIWSToolCallReplayCollector{allOnly: true}
			send := func(kind, fields string) {
				event := []byte(`{"type":"` + kind + `",` + fields + `}`)
				d.record(event)
				c.AddEvent(kind, event)
			}
			send("response.output_text.delta", tc.delta+`,"delta":"hello"`)
			if tc.done != "" {
				send("response.output_item.done", `"item":`+tc.done)
			}
			send("response.done", `"response":{"id":"resp_1","output":[`+tc.terminal+`]}`)
			require.Equal(t, tc.complete, c.ReplayComplete())
			require.Equal(t, tc.complete, d.parent == "resp_1")
		})
	}
}

func TestWSReplayIndexedDoneAndReplacementBudget(t *testing.T) {
	const a = `{"type":"message","id":"a","text":"short"}`
	const b = `{"type":"message","id":"b","text":"B"}`
	const long = `{"type":"message","id":"a","text":"a much longer answer"}`
	for _, tc := range []struct {
		name, draft, snapshot, first string
	}{
		{"done only", a, "", a},
		{"duplicate terminal", a, a + "," + a, a},
		{"shrinks", long, a, a},
		{"grows", a, long, long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var budget openAIWSBridgeHistoryBudget
			defer budget.reset()
			c := openAIWSToolCallReplayCollector{budget: &budget, allOnly: true}
			c.AddEvent("response.output_item.done", []byte(`{"output_index":1,"item":`+b+`}`))
			c.AddEvent("response.output_item.done", []byte(`{"output_index":0,"item":`+tc.draft+`}`))
			c.AddEvent("response.completed", []byte(`{"response":{"output":[`+tc.snapshot+`]}}`))
			require.True(t, c.ReplayComplete())
			require.Equal(t, []json.RawMessage{[]byte(tc.first), []byte(b)}, c.AllItems())
			require.EqualValues(t, len(tc.first)+len(b)+2+2*openAIWSBridgeHistoryItemOverhead, budget.bytes)
		})
	}
}

func TestOpenAIWSBridgeDeliveryReplacesDraftWithinBudget(t *testing.T) {
	var budget openAIWSBridgeHistoryBudget
	defer budget.reset()
	const item = `{"type":"message","id":"m"}`
	require.True(t, budget.reserve(int64(openAIWSBridgeHistoryLimit-len(item)-openAIWSBridgeHistoryItemOverhead)))
	d := openAIWSBridgeDelivery{budget: &budget}
	d.record([]byte(`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`))
	d.record([]byte(`{"type":"response.completed","response":{"id":"resp_1","output":[` + item + `]}}`))
	require.Equal(t, "resp_1", d.parent)
	require.Len(t, d.output, 1)
	require.EqualValues(t, openAIWSBridgeHistoryLimit, budget.bytes)

	over := openAIWSBridgeDelivery{budget: &budget}
	over.record([]byte(`{"type":"response.completed","response":{"id":"resp_2","output":[` + item + `]}}`))
	require.True(t, over.lost)
	require.Empty(t, over.parent)
}

func TestOpenAIWSBridgeDeliveryWithoutOutputIndex(t *testing.T) {
	var budget openAIWSBridgeHistoryBudget
	defer budget.reset()
	const call = `{"type":"function_call","name":"read","call_id":"c","arguments":"{}"}`
	d := openAIWSBridgeDelivery{budget: &budget}
	d.record([]byte(`{"type":"response.output_item.done","item":` + call + `}`))
	d.record([]byte(`{"type":"response.completed","response":{"id":"resp_1","output":[]}}`))
	require.Equal(t, []json.RawMessage{json.RawMessage(call)}, d.output)
}

func TestBridgeConsumesOnlyCompletedCompactionCommand(t *testing.T) {
	var budget openAIWSBridgeHistoryBudget
	require.True(t, budget.reserve(9000))
	defer budget.reset()
	input := []json.RawMessage{[]byte(`{"role":"user","content":"hi"}`), []byte(`{"type":"compaction_trigger"}`)}
	next, alt, ok := budget.compact(input, input, nil)
	require.False(t, ok)
	require.Equal(t, input[:1], next)
	require.Equal(t, next, alt)
	output := []json.RawMessage{input[0], []byte(`{"type":"compaction","encrypted_content":"sealed"}`), []byte(`{"type":"configuration_update"}`)}
	next, alt, ok = budget.compact(input, input, output)
	require.True(t, ok)
	require.Equal(t, output[1:], next)
	require.Equal(t, next, alt)
	require.Less(t, budget.bytes, int64(9000))
	next[0] = nil
	require.NotNil(t, alt[0])
	require.NotNil(t, output[1])
}
