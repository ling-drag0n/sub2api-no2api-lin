package gateway

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

const siwcOpaqueAgentContentMarker = "[Encrypted subagent content omitted: SIWC cannot read native Codex agent messages.]"

func siwcHasAgentMessage(body []byte) bool {
	input := gjson.GetBytes(body, "input")
	if input.IsObject() {
		return input.Get("type").Str == "agent_message"
	}
	found := false
	input.ForEach(func(_, item gjson.Result) bool {
		found = item.Get("type").Str == "agent_message"
		return !found
	})
	return found
}

// siwcAgentMessageContent converts one Codex multi-agent item into a message
// projection. SIWC does not expose the native agent_message item to the
// subscription-sharing input contract, so visible text and media are lowered
// to a normal user message. encrypted_content is an opaque Codex payload; it
// is never guessed, decoded, or forwarded. When visible content exists, the
// opaque part is replaced in-place with a truthful marker. An opaque-only
// item remains unrecoverable and is rejected by the caller.
//
// The returned parts are already normalized for a user message. When parts is
// nil, text contains the complete textual content and can remain a JSON string.
func siwcAgentMessageContent(item gjson.Result) (text string, parts []string, ok bool) {
	return siwcAgentMessageContentWithOptions(item, siwcRequestOptions{})
}

func siwcAgentMessageContentWithOptions(item gjson.Result, options siwcRequestOptions) (text string, parts []string, ok bool) {
	if !item.IsObject() || !siwcAgentMessageFieldsValid(item) {
		return "", nil, false
	}

	content := item.Get("content")
	topLevelOpaque := item.Get("encrypted_content")
	if topLevelOpaque.Exists() && topLevelOpaque.Type != gjson.String {
		return "", nil, false
	}
	if content.Type == gjson.String {
		if strings.TrimSpace(content.Str) == "" {
			if topLevelOpaque.Exists() && options.agentPlaintextCompat {
				return topLevelOpaque.Str, []string{`{"type":"input_text","text":` + jsonString(topLevelOpaque.Str) + `}`}, true
			}
			return "", nil, false
		}
		if !topLevelOpaque.Exists() {
			return content.Str, nil, true
		}
		if options.agentPlaintextCompat {
			text = content.Str + topLevelOpaque.Str
			return text, []string{
				`{"type":"input_text","text":` + jsonString(content.Str) + `}`,
				`{"type":"input_text","text":` + jsonString(topLevelOpaque.Str) + `}`,
			}, true
		}
		text = content.Str + siwcOpaqueAgentContentMarker
		return text, []string{
			`{"type":"input_text","text":` + jsonString(content.Str) + `}`,
			siwcOpaqueAgentContentPart(),
		}, true
	}
	if !content.Exists() && topLevelOpaque.Exists() && options.agentPlaintextCompat {
		return topLevelOpaque.Str, []string{`{"type":"input_text","text":` + jsonString(topLevelOpaque.Str) + `}`}, true
	}
	if !content.IsArray() {
		return "", nil, false
	}

	var builder strings.Builder
	normalized := make([]string, 0, int(content.Get("#").Int()))
	media := false
	visibleText := false
	opaque := false
	convertedEncrypted := false
	ok = true
	content.ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() {
			ok = false
			return false
		}
		typ := part.Get("type").Str
		switch typ {
		case "input_text", "output_text", "text":
			if !httpToolFieldsOnly(part, "type", "text") || part.Get("text").Type != gjson.String {
				ok = false
				return false
			}
			value := part.Get("text").Str
			_, _ = builder.WriteString(value)
			visibleText = visibleText || strings.TrimSpace(value) != ""
			// agent_message is lowered to a user message, so output_text/text are
			// normalized to input_text rather than retaining an assistant role.
			normalized = append(normalized, `{"type":"input_text","text":`+jsonString(value)+`}`)
		case "input_image", "input_file":
			// The regular SIWC content validator owns media field validation. Keep
			// the complete part and its order instead of dropping child-agent media.
			if hasDuplicateJSONObjectKeys(part) {
				ok = false
				return false
			}
			if _, issue := normalizeSIWCContentPart(part, false, "agent_message.content"); issue != nil {
				ok = false
				return false
			}
			normalized = append(normalized, part.Raw)
			media = true
		case "encrypted_content":
			if !httpToolFieldsOnly(part, "type", "encrypted_content") || part.Get("encrypted_content").Type != gjson.String {
				ok = false
				return false
			}
			value := part.Get("encrypted_content").Str
			convertedEncrypted = true
			if options.agentPlaintextCompat {
				_, _ = builder.WriteString(value)
				normalized = append(normalized, `{"type":"input_text","text":`+jsonString(value)+`}`)
			} else {
				_, _ = builder.WriteString(siwcOpaqueAgentContentMarker)
				normalized = append(normalized, siwcOpaqueAgentContentPart())
				opaque = true
			}
		default:
			ok = false
			return false
		}
		return true
	})
	if !ok {
		return "", nil, false
	}
	if topLevelOpaque.Exists() {
		convertedEncrypted = true
		if options.agentPlaintextCompat {
			_, _ = builder.WriteString(topLevelOpaque.Str)
			normalized = append(normalized, `{"type":"input_text","text":`+jsonString(topLevelOpaque.Str)+`}`)
		} else {
			_, _ = builder.WriteString(siwcOpaqueAgentContentMarker)
			normalized = append(normalized, siwcOpaqueAgentContentPart())
			opaque = true
		}
	}
	text = builder.String()
	if !visibleText && !media && !(options.agentPlaintextCompat && convertedEncrypted) {
		return "", nil, false
	}
	if !media && !opaque {
		return text, nil, visibleText || (options.agentPlaintextCompat && convertedEncrypted)
	}
	return text, normalized, true
}

func siwcAgentMessageFieldsValid(item gjson.Result) bool {
	valid := item.IsObject() && !hasDuplicateJSONObjectKeys(item)
	if !valid {
		return false
	}
	item.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "type", "content":
		case "id", "author", "recipient", "role", "status", "phase":
			if value.Type != gjson.String {
				valid = false
				return false
			}
		case "encrypted_content":
			if value.Type != gjson.String {
				valid = false
				return false
			}
		case "internal_chat_message_metadata_passthrough":
			if !value.IsObject() && value.Type != gjson.Null {
				valid = false
				return false
			}
		default:
			// Do not accept arbitrary metadata: it can carry another task or hide
			// an opaque payload that would be lost during normalization.
			valid = false
			return false
		}
		return valid
	})
	return valid
}

func siwcOpaqueAgentContentPart() string {
	return `{"type":"input_text","text":` + jsonString(siwcOpaqueAgentContentMarker) + `}`
}

func jsonString(value string) string {
	quoted, _ := json.Marshal(value)
	return string(quoted)
}
