package gateway

import (
	"net/http"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/tidwall/gjson"
)

// 只有能由原始完整历史构造出修正请求时，才拦截上游的拒绝事件。
type httpWSSessionRepair struct{ body []byte }

func (*httpWSSessionRepair) Error() string { return "retry corrected HTTP WebSocket request" }

func (r *openAIWSResponseRelay) repairHTTPWSSession(message []byte, reason, text string) *httpWSSessionRepair {
	if reason != "event_error" && reason != "invalid_encrypted_content" {
		return nil
	}
	if status := gjson.GetBytes(message, "status").Int(); status != 0 && status != http.StatusBadRequest {
		return nil
	}
	body, err := gatewayprotocol.MarshalOpenAIUpstreamJSON(r.requestBody)
	if err != nil {
		return nil
	}
	if reason == "invalid_encrypted_content" {
		// OAuth 投影会移除部分 item.id，按原始请求定位，按摘要清理出站副本。
		original := currentHTTPWSSession(r.c).originalBody
		digests, targeted := collectOpenAIEncryptedContentDigestsForErrorRaw(original, text)
		next, n, stripErr := stripOpenAIInvalidEncryptedContentRaw(body, openAIEncryptedDigestSet(digests))
		if stripErr != nil || n == 0 {
			return nil
		}
		r.service.markInvalidEncrypted(invalidEncryptedScope(r.c, r.account, original), digests, targeted)
		return &httpWSSessionRepair{body: next}
	}
	if nested := gjson.GetBytes(message, "response"); nested.Get("error").IsObject() {
		message = []byte(nested.Raw)
	}
	// 增量帧中的 input 索引与完整请求不同，不能按相同位置删字段。
	if r.httpWSSessionPlan.Delta && (strings.HasPrefix(gjson.GetBytes(message, "error.param").String(), "input[") || strings.Contains(text, "input[")) {
		return nil
	}
	next, _, changed, err := normalizeOpenAIResponsesRejectedFieldRetryBody(http.StatusBadRequest, body, message)
	if err != nil || !changed {
		return nil
	}
	return &httpWSSessionRepair{body: next}
}
