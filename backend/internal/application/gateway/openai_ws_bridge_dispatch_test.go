package gateway

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPortableBridgeFrame(t *testing.T) {
	history := []json.RawMessage{
		json.RawMessage(`{"type":"message","role":"user","content":"seed"}`),
		json.RawMessage(`{"type":"function_call","name":"inspect","call_id":"call_1","arguments":"{}"}`),
	}
	const result = `{"type":"response.create","previous_response_id":"resp_1","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`
	const functions = `[{"type":"function","name":"inspect","parameters":{"type":"object"}}]`
	const managed = `[{"type":"file_search","vector_store_ids":["vs_1"]}]`
	const continuation = `{"previous_response_id":"resp_1","input":"next"}`
	for _, tc := range []struct {
		name, frame, tools string
		lost               bool
		wantModel          string
	}{
		{"plain", `{"input":"hello"}`, "", false, "model-a"},
		{"switch", `{"type":"response.create","model":"model-b","input":"hello"}`, "", false, "model-b"},
		{"independent after loss", `{"input":"hello"}`, "", true, "model-a"},
		{"complete result", result, functions, false, "model-a"},
		{"result without parent", `{"input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`, functions, false, "model-a"},
		{"orphan tool", `{"input":[{"type":"function_call_output","call_id":"not_found","output":"ok"}]}`, functions, false, ""},
		{"unknown parent", `{"previous_response_id":"resp_other","input":"next"}`, "", false, ""},
		{"stored", `{"store":true,"previous_response_id":"resp_1","input":"next"}`, "", false, ""},
		{"missing history", continuation, "", true, ""},
		{"inherited managed", result, managed, false, ""},
		{"tools cleared", `{"input":"hello","tools":[]}`, managed, false, "model-a"},
		{"unknown tool option", `{"input":"hello","tools":[{"type":"function","name":"inspect","namespace":"owned"}]}`, "", false, ""},
		{"invalid schema", `{"input":"hello","tools":[{"type":"function","name":"inspect","parameters":[]}]}`, "", false, ""},
		{"conversation", `{"conversation":"c","input":"hello"}`, "", false, ""},
		{"delta conversation", `{"previous_response_id":"resp_1","conversation_id":"c","input":"hello"}`, "", false, ""},
		{"file", `{"input":[{"role":"user","content":[{"type":"input_file","file_id":"f"}]}]}`, "", false, ""},
		{"image", `{"input":[{"type":"input_image","image_url":"x"}]}`, "", false, ""},
		{"reference", `{"input":[{"type":"item_reference","id":"m"}]}`, "", false, ""},
		{"opaque", `{"input":[{"encrypted_content":"opaque"}]}`, "", false, ""},
		{"duplicate", `{"input":[{"role":"user","role":"assistant"}]}`, "", false, ""},
		{"other event", `{"type":"response.cancel"}`, "", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, err := portableBridgeFrame([]byte(tc.frame), "model-a", "resp_1", history, json.RawMessage(tc.tools), tc.lost)
			require.NoError(t, err)
			t.Logf("bridge-result %s: %s", tc.name, next)
			if tc.wantModel == "" {
				require.Nil(t, next)
				return
			}
			frame := gjson.ParseBytes(next)
			require.Equal(t, tc.wantModel, frame.Get("model").String())
			require.False(t, frame.Get("previous_response_id").Exists())
			if tc.tools == functions {
				require.JSONEq(t, functions, frame.Get("tools").Raw)
				require.Len(t, frame.Get("input").Array(), 3)
				require.Equal(t, "call_1", frame.Get("input.1.call_id").String())
				require.Equal(t, "ok", frame.Get("input.2.output").String())
			}
		})
	}
}

func TestPortableBridgePreservesParallelCalls(t *testing.T) {
	const callA = `{"type":"function_call","name":"inspect","call_id":"A","arguments":"{}"}`
	const callB = `{"type":"function_call","name":"inspect","call_id":"B","arguments":"{}"}`
	const outputA = `{"type":"function_call_output","call_id":"A","output":"ok"}`
	const outputB = `{"type":"function_call_output","call_id":"B","output":"ok"}`
	history := []json.RawMessage{[]byte(callA), []byte(callB)}
	for _, input := range []string{
		outputA, outputA + "," + outputA, outputB + "," + outputA,
		outputA + `,{"type":"function_call_output","call_id":"B"}`,
		outputA + `,{"type":"custom_tool_call_output","call_id":"B","output":"ok"}`,
	} {
		raw := []byte(`{"previous_response_id":"parent","input":[` + input + `]}`)
		next, err := portableBridgeFrame(raw, "model", "parent", history, nil, false)
		require.NoError(t, err)
		if input == outputB+","+outputA {
			require.JSONEq(t, "["+callA+","+callB+","+input+"]", gjson.GetBytes(next, "input").Raw)
		} else {
			require.Nil(t, next, input)
		}
	}
}

func TestPortableBridgeRejectsOpaqueHistory(t *testing.T) {
	for _, item := range []string{`{"type":"reasoning","encrypted_content":"opaque"}`, `{"file_id":"f"}`, `{"role":"user","role":"assistant"}`} {
		next, err := portableBridgeFrame([]byte(`{"previous_response_id":"resp_1","input":"next"}`), "model-a", "resp_1", []json.RawMessage{json.RawMessage(item)}, nil, false)
		require.NoError(t, err)
		require.Nil(t, next)
	}
}

func TestBridgeReplayInputFits(t *testing.T) {
	for _, tc := range []struct {
		wire  string
		count int
	}{{`"hello"`, 1}, {`[]`, 0}, {`[{},{}]`, 2}} {
		input := gjson.Parse(tc.wire)
		size := len(tc.wire) + 64*tc.count
		require.True(t, bridgeReplayInputFits(input, size))
		require.False(t, bridgeReplayInputFits(input, size-1))
	}
}

func TestBridgeFrameIdentityConflict(t *testing.T) {
	frame := func(metadata string) openAIWSBridgeIdentity {
		return openAIWSBridgeFrameIdentity(nil, []byte(`{"client_metadata":`+metadata+`}`))
	}
	first := frame(`{"thread_id":"one"}`)
	require.False(t, first.conflicts(frame(`{}`)))
	require.False(t, first.conflicts(frame(`{"thread_id":"one","x-codex-turn-metadata":{"request_kind":"compaction"}}`)))
	require.True(t, first.conflicts(frame(`{"thread_id":"two"}`)))
	require.True(t, first.conflicts(frame(`{"x-codex-turn-metadata":{"request_kind":"memory"}}`)))
	require.True(t, first.conflicts(frame(`{"x-openai-subagent":"guardian"}`)))
	require.True(t, openAIWSBridgeIdentity{session: "a"}.conflicts(openAIWSBridgeIdentity{session: "b"}))
}

func TestBridgeIdentityKeepsOmittedFieldsAndRejectsDependentTools(t *testing.T) {
	id := openAIWSBridgeIdentity{thread: "T", window: "A"}
	_, reset, err := id.advance(openAIWSBridgeIdentity{session: "S"}, []byte(`{"input":"next"}`))
	require.NoError(t, err)
	require.False(t, reset)
	require.Equal(t, openAIWSBridgeIdentity{thread: "T", window: "A", session: "S"}, id)

	const orphan = `{"input":[{"type":"function_call_output","call_id":"c","output":"done"}]}`
	_, _, err = id.advance(openAIWSBridgeIdentity{thread: "U"}, []byte(orphan))
	require.Error(t, err)
	const complete = `{"input":[{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"done"}]}`
	_, reset, err = id.advance(openAIWSBridgeIdentity{thread: "U"}, []byte(complete))
	require.NoError(t, err)
	require.True(t, reset)
}

func TestBridgeFrameIdentitySeparatesSessionFromCache(t *testing.T) {
	c := newHTTPWSSessionIdentityContext()
	frame := func(raw string) openAIWSBridgeIdentity {
		return openAIWSBridgeFrameIdentity(c, []byte(raw))
	}
	require.Empty(t, frame(`{"prompt_cache_key":"cache-only"}`).session)
	first := frame(`{"client_metadata":{"thread_id":"T","session_id":"room"},"prompt_cache_key":"a"}`)
	require.Equal(t, "room", first.session)
	require.False(t, first.conflicts(frame(`{"client_metadata":{"thread_id":"T"},"prompt_cache_key":"b"}`)))
	require.True(t, first.conflicts(frame(`{"client_metadata":{"session_id":"new"},"prompt_cache_key":"a"}`)))

	c.Request.Header.Set("X-Session-Affinity", "shared-cache")
	c.Request.Header.Set("X-Codex-Turn-Metadata", `{"session_id":"fallback"}`)
	require.Equal(t, "fallback", frame(`{}`).session)
	require.Equal(t, "room", frame(`{"client_metadata":{"session-id":"room"}}`).session)
	const nested = `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"turn\"}"}}`
	require.Equal(t, "turn", frame(nested).session)
	c.Request.Header.Set("Session-Id", "handshake")
	require.Equal(t, "handshake", frame(nested).session)
}
