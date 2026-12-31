package gateway

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

// 桥接流结束且缺少真实终态时合成失败帧。复用被隐藏的裸错序号和本轮时间戳。
func buildOpenAIWSHTTPBridgeFailedEvent(responseID, model string, createdAt int64, source []byte, message string) []byte {
	detail := gjson.GetBytes(source, "error")
	if !detail.IsObject() {
		detail = gjson.GetBytes(source, "response.error")
	}
	code := strings.TrimSpace(detail.Get("code").String())
	if code == "" {
		code = "upstream_error"
	}
	errorBody := map[string]string{"code": code, "message": message}
	if kind := strings.TrimSpace(detail.Get("type").String()); kind != "" {
		errorBody["type"] = kind
	}
	if source == nil {
		errorBody["type"] = "upstream_error"
		errorBody["code"] = "upstream_stream_incomplete"
	}
	response := map[string]any{
		"id": responseID, "object": "response", "created_at": createdAt,
		"status": "failed", "output": []any{}, "error": errorBody,
	}
	if model = strings.TrimSpace(model); model != "" {
		response["model"] = model
	}
	var sequence int64
	if seq := gjson.GetBytes(source, "sequence_number"); seq.Type == gjson.Number && seq.Int() >= 0 {
		sequence = seq.Int()
	}
	frame, _ := json.Marshal(map[string]any{
		"type": "response.failed", "sequence_number": sequence, "response": response,
	})
	if rewritten, changed := sanitizeOpenAICapacityShedErrorForClient(frame); changed {
		return rewritten
	}
	return frame
}
