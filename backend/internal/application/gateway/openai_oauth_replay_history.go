package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// normalizeOpenAIOAuthReplayHistoryForAccount prepares replayed output items
// for the ChatGPT Codex HTTP and compact input schema. Public API-key and
// non-OpenAI accounts are untouched.
func normalizeOpenAIOAuthReplayHistoryForAccount(body []byte, account *domain.Account, compact, lite bool) ([]byte, bool, error) {
	return normalizeOAuthReplay(nil, body, account, compact, lite, false)
}

func normalizeOAuthReplay(c *gin.Context, body []byte, account *domain.Account, compact, lite, websocket bool) ([]byte, bool, error) {
	// 官方 API Key 的原生 WS 同样禁止回放 response-only reasoning.content。
	if websocket && officialResponsesKey(account) {
		return stripOpenAIOAuthReasoningContent(body)
	}
	if account == nil || !account.IsOpenAIOAuth() {
		return body, false, nil
	}
	if account.IsOpenAISIWC() {
		normalized, err := normalizeOpenAISIWCBody(body, compact, websocket || gjson.GetBytes(body, "type").String() == "response.create", account)
		if err == nil && websocket && !compact && !lite && !activeHTTPToolTurn(c).Restored() {
			normalized = reduceSIWCHistoryForRequest(c, normalized)
		}
		return normalized, string(normalized) != string(body), err
	}
	normalized, idsChanged := body, false
	if !websocket {
		var err error
		normalized, idsChanged, err = normalizeCodexAdditionalToolsIDsBody(body)
		if err != nil {
			return body, false, err
		}
	}
	normalized, contentChanged, err := stripOpenAIOAuthReasoningContent(normalized)
	if err != nil {
		return body, false, err
	}
	normalized, toolsChanged, err := normalizeOpenAIOAuthWebSearchHistoryForAccount(normalized, account, compact, lite)
	if err != nil {
		return body, false, err
	}
	return normalized, idsChanged || contentChanged || toolsChanged, nil
}

func needsReasoningContentStrip(item gjson.Result) bool {
	if !item.IsObject() || item.Get("type").String() != "reasoning" {
		return false
	}
	content := item.Get("content")
	return content.IsArray() && content.Get("#").Int() > 0
}

// 客户端输入在入站时已处理。只对本轮新增输出做一次同样的投影，不扫描整段历史。
func prepareOAuthReplayOutputs(items []json.RawMessage) bool {
	for i, raw := range items {
		if needsReasoningContentStrip(jsonview.ParseRaw(raw)) {
			clean, err := sjson.DeleteBytes(raw, "content")
			if err != nil {
				return false
			}
			items[i] = clean
		}
	}
	return true
}

// Reasoning content is response-only on Codex OAuth: a non-empty array is
// rejected as array_above_max_length (maximum zero). Keep the item, summary,
// encrypted_content and IDs, and leave message/tool content byte-exact.
func stripOpenAIOAuthReasoningContent(body []byte) ([]byte, bool, error) {
	if !bytes.Contains(body, []byte("reasoning")) && !bytes.Contains(body, []byte("\\u00")) {
		return body, false, nil
	}
	input := jsonview.ParseRaw(body).Get("input")
	if !input.IsArray() {
		if !needsReasoningContentStrip(input) {
			return body, false, nil
		}
		normalized, err := sjson.Delete(input.Raw, "content")
		if err != nil {
			return body, false, fmt.Errorf("strip OAuth reasoning content: %w", err)
		}
		return replaceOpenAIRawValue(body, input, normalized), true, nil
	}
	changed := false
	input.ForEach(func(_, item gjson.Result) bool {
		changed = needsReasoningContentStrip(item)
		return !changed
	})
	if !changed {
		return body, false, nil
	}
	// Rebuild input once without decoding other items through float64. Large
	// integer extensions, image data and tool outputs retain their raw bytes.
	items := make([]string, 0, 16)
	var stripErr error
	input.ForEach(func(_, item gjson.Result) bool {
		raw := item.Raw
		if needsReasoningContentStrip(item) {
			raw, stripErr = sjson.Delete(raw, "content")
			if stripErr != nil {
				return false
			}
		}
		items = append(items, raw)
		return true
	})
	if stripErr != nil {
		return body, false, fmt.Errorf("strip OAuth reasoning content: %w", stripErr)
	}
	return replaceOpenAIRawInput(body, input, items), true, nil
}

func officialResponsesKey(a *domain.Account) bool {
	return a != nil && a.IsOpenAIApiKey() && !a.IsMultiProtocolAPIKey() && !domain.ShouldForwardOpenAIResponsesViaRawChatCompletions(a) && isOfficialOpenAIModelsBaseURL(a.GetOpenAIBaseURL())
}
