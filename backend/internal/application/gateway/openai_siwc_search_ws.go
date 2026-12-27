package gateway

import (
	"fmt"
	"strings"
	"sync"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/tidwall/gjson"
)

// 每条已鉴权客户端连接独占，不保留消息正文。passthrough 的收发协程共享锁。
// 对应 Dean siwcWSHistory 的 search/lastID/searchCalls，连接池仍拥有物理租约。
type siwcWSSearchState struct {
	mu       sync.Mutex
	lastID   string
	calls    siwcSearchCalls
	restorer *apicompat.ResponsesClientToolStreamRestorer
}

func (h *siwcWSSearchState) prepare(body []byte, mayInferPrevious bool, options ...siwcRequestOptions) (*siwcRequestPlan, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	previous := gjson.GetBytes(body, "previous_response_id")
	continuation := h.lastID != "" && ((previous.Type == gjson.String && previous.Str == h.lastID) ||
		(!previous.Exists() && mayInferPrevious))
	if previous.Exists() && previous.Type != gjson.Null && previous.Raw != `""` && !continuation {
		return nil, &siwcInputError{"previous_response_id", "unresolved_reference", "continue from the last successful response on this WebSocket or resend full input without previous_response_id"}
	}
	var prior siwcSearchCalls
	if continuation {
		prior = h.calls
	}
	requestOptions := siwcRequestOptions{}
	if len(options) > 0 {
		requestOptions = options[0]
	}
	plan, err := prepareSIWCRequestPlanWithOptions(body, siwcTransportWebSocket, continuation, prior, requestOptions)
	if err != nil {
		return nil, err
	}
	h.lastID, h.calls, h.restorer = "", nil, nil
	if plan.mapping.ToolSearch {
		h.restorer = apicompat.NewResponsesClientToolStreamRestorer(plan.mapping)
	}
	return plan, nil
}

// 只改下行副本。上游的用量、失败分类和内部回放收集在调用本方法前完成。
// 成功写出终态后才保存调用 ID；看到上游终态本身不构成续接证明。
func (h *siwcWSSearchState) write(payload []byte, write func([]byte) error) error {
	if h == nil {
		return write(payload)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	events := [][]byte{payload}
	enabled := h.restorer != nil
	if enabled {
		var err error
		events, _, err = h.restorer.RestoreEvent(payload)
		if err != nil {
			h.lastID, h.calls, h.restorer = "", nil, nil
			return fmt.Errorf("restore SIWC WebSocket tool event: %w", err)
		}
	}
	for _, event := range events {
		if err := write(event); err != nil {
			h.lastID, h.calls, h.restorer = "", nil, nil
			return err
		}
	}
	kind := gjson.GetBytes(payload, "type").Str
	switch kind {
	case "response.completed", "response.done", "response.failed", "response.incomplete", "error":
		h.lastID, h.calls, h.restorer = "", nil, nil
		if len(events) == 0 || !siwcUnambiguousTerminalEnvelope(payload) {
			return nil
		}
		id := openAIWSCompletedParentID(kind, gjson.GetBytes(payload, "response"))
		if len(id) <= 256 && openAIResponseIDPattern.MatchString(id) {
			h.lastID = strings.Clone(id)
			if enabled {
				h.calls = siwcTerminalSearchCalls(payload)
			}
		}
	}
	return nil
}

// WS→HTTP bridge 在最外层 WS writer 恢复，HTTP body 不再重复恢复。
type siwcWSDeliveryContextKey struct{}
