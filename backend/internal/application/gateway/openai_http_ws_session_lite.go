package gateway

import (
	"encoding/json"
	"maps"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/tidwall/gjson"
)

// HTTP 入口以 Lite 头为准，按最终映射的模型把同一个决定投影到 WS 帧和握手。
// 只复制要修改的元数据，不修改 HTTP 回退与重试共用的请求体。
func projectHTTPWSSessionLite(payload map[string]any, requested bool) {
	metadata, ok := mutableCodexClientMetadata(payload["client_metadata"])
	if !ok {
		return
	}
	enabled := requested && payload["model"] != "gpt-5.5"
	_, present := metadata[gatewayprotocol.ResponsesLiteWSMetadataKey]
	if !enabled && !present {
		return
	}
	metadata = maps.Clone(metadata)
	if enabled {
		metadata[gatewayprotocol.ResponsesLiteWSMetadataKey] = "true"
	} else {
		delete(metadata, gatewayprotocol.ResponsesLiteWSMetadataKey)
	}
	payload["client_metadata"] = metadata
}

func httpWSSessionResponsesLiteMetadata(raw json.RawMessage) bool {
	return isOpenAIResponsesLiteHeader(gjson.GetBytes(raw, gatewayprotocol.ResponsesLiteWSMetadataKey).String())
}
