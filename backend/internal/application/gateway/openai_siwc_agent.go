package gateway

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/tidwall/gjson"
)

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

// siwcAgentMessageText keeps the historical helper contract for callers that
// only need the textual projection. The request normalizer uses
// siwcAgentMessageContent so supported media parts are not silently dropped.
func siwcAgentMessageText(item gjson.Result) (string, bool) {
	text, _, ok := siwcAgentMessageContent(item)
	return text, ok && strings.TrimSpace(text) != ""
}

// siwcAgentMessageContent converts one Codex multi-agent item into a message
// projection. A plain agent_message is safe to lower only when every content
// part is understood. A single encrypted_content part is accepted only for
// the observed collaboration envelope where the value is proven to be
// plaintext; all other opaque history is rejected instead of being silently
// discarded.
//
// The returned parts are already normalized for a user message. When parts is
// nil, text contains the complete textual content and can remain a JSON string.
func siwcAgentMessageContent(item gjson.Result) (text string, parts []string, ok bool) {
	if !item.IsObject() || !siwcAgentMessageFieldsValid(item) {
		return "", nil, false
	}

	content := item.Get("content")
	if content.Type == gjson.String {
		return content.Str, nil, strings.TrimSpace(content.Str) != ""
	}
	if !content.IsArray() {
		return "", nil, false
	}

	// Codex multi_agent_v2 commonly puts a readable envelope in input_text and
	// the delegated task in encrypted_content. The latter is not decrypted here;
	// it is accepted only when its exact envelope, ownership and prose checks
	// prove that the provider exposed plaintext in that field. Legal media may
	// occur before or after this pair and remains in its original order.
	envelopeText, envelopeHeader, envelopePayload, hasEnvelope, envelopeOK := siwcAgentEnvelope(item, content)
	if hasEnvelope && !envelopeOK {
		return "", nil, false
	}

	var builder strings.Builder
	normalized := make([]string, 0, int(content.Get("#").Int()))
	media := false
	ok = true
	partIndex := 0
	content.ForEach(func(_, part gjson.Result) bool {
		index := partIndex
		partIndex++
		if !part.IsObject() {
			ok = false
			return false
		}
		if hasEnvelope {
			if index == envelopePayload {
				return true
			}
			if index == envelopeHeader {
				_, _ = builder.WriteString(envelopeText)
				normalized = append(normalized, `{"type":"input_text","text":`+jsonString(envelopeText)+`}`)
				return true
			}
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
			ok = false
			return false
		default:
			ok = false
			return false
		}
		return true
	})
	if !ok {
		return "", nil, false
	}
	text = builder.String()
	if strings.TrimSpace(text) == "" && !media {
		return "", nil, false
	}
	if !media {
		return text, nil, strings.TrimSpace(text) != ""
	}
	return text, normalized, true
}

func siwcAgentEnvelope(item, content gjson.Result) (text string, headerIndex, payloadIndex int, present, valid bool) {
	headerIndex, payloadIndex = -1, -1
	for index, part := range content.Array() {
		if !part.IsObject() {
			continue
		}
		switch part.Get("type").Str {
		case "input_text":
			value := part.Get("text")
			if value.Type == gjson.String && strings.HasPrefix(value.Str, "Message Type: ") {
				if headerIndex >= 0 || !httpToolFieldsOnly(part, "type", "text") {
					return "", -1, -1, true, false
				}
				headerIndex = index
			}
		case "encrypted_content":
			if payloadIndex >= 0 || !httpToolFieldsOnly(part, "type", "encrypted_content") || part.Get("encrypted_content").Type != gjson.String {
				return "", -1, -1, true, false
			}
			payloadIndex = index
		}
	}
	if payloadIndex < 0 {
		return "", -1, -1, false, false
	}
	if headerIndex < 0 || payloadIndex <= headerIndex {
		return "", headerIndex, payloadIndex, true, false
	}
	parts := content.Array()
	header := parts[headerIndex].Get("text").Str
	payload := parts[payloadIndex].Get("encrypted_content").Str
	if !siwcPlainAgentPayload(item, header, payload) {
		return "", headerIndex, payloadIndex, true, false
	}
	return header + payload, headerIndex, payloadIndex, true, true
}

func siwcAgentMessageFieldsValid(item gjson.Result) bool {
	valid := item.IsObject() && !hasDuplicateJSONObjectKeys(item)
	item.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "type", "content":
		case "id", "author", "recipient", "role", "status", "phase":
			valid = value.Type == gjson.String
		case "internal_chat_message_metadata_passthrough":
			valid = value.IsObject() || value.Type == gjson.Null
		default:
			// Do not accept arbitrary metadata: it can carry another task or hide
			// an opaque payload that would be lost during normalization.
			valid = false
		}
		return valid
	})
	return valid
}

func siwcPlainAgentPayload(item gjson.Result, header, payload string) bool {
	header = strings.ReplaceAll(header, "\r\n", "\n")
	lines := strings.Split(header, "\n")
	if len(lines) != 5 ||
		(lines[0] != "Message Type: NEW_TASK" &&
			lines[0] != "Message Type: MESSAGE" &&
			lines[0] != "Message Type: FINAL_ANSWER") ||
		!strings.HasPrefix(lines[1], "Task name: /root") ||
		!strings.HasPrefix(lines[2], "Sender: /root") ||
		lines[3] != "Payload:" || lines[4] != "" {
		return false
	}
	taskName := strings.TrimPrefix(lines[1], "Task name: ")
	sender := strings.TrimPrefix(lines[2], "Sender: ")
	if !siwcAgentPath(taskName) || !siwcAgentPath(sender) ||
		taskName != item.Get("recipient").Str || sender != item.Get("author").Str {
		return false
	}
	if strings.Contains(payload, "gAAAAA") || !siwcAgentProse(payload) {
		return false
	}
	for _, r := range payload {
		if r == unicode.ReplacementChar || (!unicode.IsPrint(r) && r != '\n' && r != '\r' && r != '\t') {
			return false
		}
	}
	return true
}

func siwcAgentPath(value string) bool {
	if value == "/root" {
		return true
	}
	if !strings.HasPrefix(value, "/root/") {
		return false
	}
	for _, part := range strings.Split(strings.TrimPrefix(value, "/root/"), "/") {
		if part == "" {
			return false
		}
		for _, r := range part {
			if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
				return false
			}
		}
	}
	return true
}

func siwcAgentProse(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && !siwcAgentEncodedBlob(value)
}

func siwcAgentEncodedBlob(value string) bool {
	if strings.ContainsAny(value, " \t\r\n") || len(value) < 8 {
		return false
	}
	// Unpadded short task identifiers such as "task-123" and numeric results
	// are valid agent payloads. Only inspect padded values or long opaque blobs
	// as base64 candidates; the envelope and ownership checks remain primary.
	if !strings.Contains(value, "=") && len(value) < 32 {
		return false
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		decoded, err := encoding.DecodeString(value)
		if err == nil && len(decoded) >= 4 {
			return true
		}
	}
	return false
}

func jsonString(value string) string {
	quoted, _ := json.Marshal(value)
	return string(quoted)
}
