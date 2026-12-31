package gateway

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	coderws "github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

// ErrOpenAIWSUnsupportedWarmup 是客户端预热协议错误，不计入上游账号失败。
var ErrOpenAIWSUnsupportedWarmup = errors.New("unsupported websocket HTTP bridge warmup")

const openAIWSHTTPWarmupLimit = 8 << 20

type openAIWSHTTPWarmup struct {
	responseID string
	defaults   []byte
}

func openAIWSWarmupRefusal() error {
	return openaiws.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation,
		"HTTP bridge supports only an initial empty generate=false warmup; no generation was sent", ErrOpenAIWSUnsupportedWarmup)
}

// 仅接收已通过入站解析的原始帧；保留客户端默认值，而非本轮策略改写后的上游值。
func (w *openAIWSHTTPWarmup) accept(source []byte, model string, turn int, write func([]byte) error) (bool, error) {
	frame := jsonview.ParseRaw(source)
	generate := frame.Get("generate")
	if !generate.Exists() {
		return false, nil
	}
	if generate.Type == gjson.False && (turn != 1 || len(source) > openAIWSHTTPWarmupLimit) {
		return true, openAIWSWarmupRefusal()
	}
	if (generate.Type != gjson.True && generate.Type != gjson.False) || !openaiws.WSJSONUnambiguous(frame) {
		return true, openAIWSWarmupRefusal()
	}
	if generate.Type == gjson.True {
		return false, nil
	}
	input := frame.Get("input")
	emptyInput := !input.Exists() || input.Type == gjson.Null || (input.IsArray() && !input.Get("0").Exists())
	hasReference := func(field string) bool {
		value := frame.Get(field)
		return value.Exists() && value.Type != gjson.Null && (value.Type != gjson.String || value.Str != "")
	}
	if !emptyInput || hasReference("previous_response_id") || hasReference("conversation") || hasReference("prompt") {
		return true, openAIWSWarmupRefusal()
	}

	w.responseID = "resp_sub2api_prewarm_" + uuid.NewString()
	w.defaults = source
	response := map[string]any{
		"id": w.responseID, "object": "response", "created_at": time.Now().Unix(),
		"model": model, "status": "in_progress", "output": []any{}, "error": nil,
	}
	for n, event := range []string{"response.created", "response.completed"} {
		if n == 1 {
			response["status"] = "completed"
			response["usage"] = map[string]int{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}
		}
		raw, err := json.Marshal(map[string]any{"type": event, "sequence_number": n, "response": response})
		if err != nil {
			return true, err
		}
		if err := write(raw); err != nil {
			return true, openaiws.NewOpenAIWSClientCloseError(coderws.StatusNormalClosure, "client disconnected during local warmup", err)
		}
	}
	return true, nil
}

// 只消费同一连接紧邻的下一帧；其他响应 ID 仍走原有归属校验。
func (w *openAIWSHTTPWarmup) nextFrame(raw []byte, limit int64) ([]byte, error) {
	if w.defaults == nil {
		return raw, nil
	}
	var previous, current map[string]json.RawMessage
	if json.Unmarshal(w.defaults, &previous) != nil || json.Unmarshal(raw, &current) != nil || current == nil ||
		!openaiws.WSJSONUnambiguous(jsonview.ParseRaw(raw)) {
		return nil, openAIWSWarmupRefusal()
	}
	for key, value := range previous {
		switch key {
		case "type", "generate", "input", "previous_response_id", "conversation", "prompt":
			continue
		}
		if _, present := current[key]; !present {
			current[key] = value
		}
	}
	if gjson.GetBytes(raw, "previous_response_id").Str == w.responseID {
		delete(current, "previous_response_id")
	}
	next, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	if limit > 0 && int64(len(next)) > limit {
		return nil, openaiws.NewOpenAIWSClientCloseError(coderws.StatusMessageTooBig, "expanded websocket prefill exceeds the message limit", ErrOpenAIWSUnsupportedWarmup)
	}
	*w = openAIWSHTTPWarmup{}
	return next, nil
}
