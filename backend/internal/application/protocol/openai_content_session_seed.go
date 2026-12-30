package protocol

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// contentSessionSeedPrefix prevents collisions between content-derived seeds
// and explicit session IDs (e.g. "sess-xxx" or "compat_cc_xxx").
const ContentSessionSeedPrefix = "compat_cs_"

// contentStablePrefixSessionSeedPrefix distinguishes cache identities derived
// only from request fields that remain stable across independent prompts.
const contentStablePrefixSessionSeedPrefix = "compat_csp_"

// deriveOpenAIContentSessionSeed builds a stable session seed from an
// OpenAI-format request body. Only fields constant across conversation turns
// are included: model, tools/functions definitions, the leading
// system/developer prompt prefix, instructions (Responses API), and the first
// user message. System messages appended after the first user turn are
// deliberately ignored because clients commonly add dynamic context there.
// Supports both Chat Completions (messages) and Responses API (input).
func DeriveOpenAIContentSessionSeed(body []byte) string {
	return DeriveOpenAIRequestContentSessionSeed(nil, body)
}

// deriveOpenAIRequestContentSessionSeed is deriveOpenAIContentSessionSeed for
// the body of the request behind c. The request body index already holds the
// first occurrence of every top-level member, so the body is not scanned again.
func DeriveOpenAIRequestContentSessionSeed(c *gin.Context, body []byte) string {
	return deriveOpenAIContentSessionSeed(c, body, false)
}

// DeriveOpenAIChatContentSessionSeed 仅用于 Chat 选号；Responses、Messages 保留原生工具语义。
func DeriveOpenAIChatContentSessionSeed(c *gin.Context, body []byte) string {
	return deriveOpenAIContentSessionSeed(c, body, true)
}

func deriveOpenAIContentSessionSeed(c *gin.Context, body []byte, chat bool) string {
	if len(body) == 0 {
		return ""
	}

	const (
		modelField = iota
		toolsField
		functionsField
		instructionsField
		messagesField
		inputField
		webSearchField
		contentSessionSeedFieldCount
		allContentSessionSeedFields = 1<<contentSessionSeedFieldCount - 1
	)
	var fields [contentSessionSeedFieldCount]gjson.Result
	var seen uint8
	collect := func(key string, value gjson.Result) bool {
		field := -1
		switch key {
		case "model":
			field = modelField
		case "tools":
			field = toolsField
		case "functions":
			field = functionsField
		case "instructions":
			field = instructionsField
		case "messages":
			field = messagesField
		case "input":
			field = inputField
		case "web_search_options":
			field = webSearchField
		}
		if field < 0 {
			return true
		}
		mask := uint8(1 << field)
		if seen&mask == 0 {
			fields[field] = value
			seen |= mask
		}
		return seen != allContentSessionSeedFields
	}
	if c != nil {
		index := OpenAIRequestBodyIndexFor(c, body)
		if !index.Object {
			return ""
		}
		for i := range index.Fields {
			if !collect(index.Fields[i].Key, index.Fields[i].Value) {
				break
			}
		}
	} else {
		// Match gjson.GetBytes by starting at the first root container, even when
		// malformed input has a non-JSON prefix.
		rootOffset := -1
		for i := 0; i < len(body) && rootOffset < 0; i++ {
			switch body[i] {
			case '{':
				rootOffset = i
			case '[':
				return ""
			}
		}
		if rootOffset < 0 {
			return ""
		}
		root := body[rootOffset:]
		nextKeyOffset := 1
		jsonview.ParseRaw(root).ForEach(func(key, value gjson.Result) bool {
			if key.Index < nextKeyOffset || key.Index > len(root) {
				return false
			}
			// Result.ForEach can continue after the root '}' on malformed input.
			// The separator range excludes braces inside the preceding parsed value.
			if bytes.IndexByte(root[nextKeyOffset:key.Index], '}') >= 0 {
				return false
			}
			nextKeyOffset = value.Index + len(value.Raw)
			return collect(key.Str, value)
		})
	}

	var b strings.Builder

	if model := fields[modelField].String(); model != "" {
		_, _ = b.WriteString("model=")
		_, _ = b.WriteString(model)
	}

	tools, funcs := fields[toolsField], fields[functionsField]
	if chat && fields[messagesField].IsArray() {
		if converted, ok := chatSessionTools(tools, funcs, fields[webSearchField]); ok {
			tools, funcs = converted, gjson.Result{}
		}
	}
	if tools.IsArray() && tools.Raw != "[]" {
		_, _ = b.WriteString("|tools=")
		_, _ = b.WriteString(NormalizeCompatSeedJSON(json.RawMessage(tools.Raw)))
	}

	if funcs.IsArray() && funcs.Raw != "[]" {
		_, _ = b.WriteString("|functions=")
		_, _ = b.WriteString(NormalizeCompatSeedJSON(json.RawMessage(funcs.Raw)))
	}

	if instr := fields[instructionsField].String(); instr != "" {
		_, _ = b.WriteString("|instructions=")
		_, _ = b.WriteString(instr)
	}

	firstUserCaptured := false

	msgs := fields[messagesField]
	if msgs.Exists() && msgs.IsArray() {
		systemPrefixOpen := true
		msgs.ForEach(func(_, msg gjson.Result) bool {
			role := msg.Get("role").String()
			switch role {
			case "system", "developer":
				if !systemPrefixOpen {
					return true
				}
				_, _ = b.WriteString("|system=")
			case "user":
				_, _ = b.WriteString("|first_user=")
			default:
				systemPrefixOpen = false
				return true
			}
			content := msg.Get("content")
			raw := json.RawMessage(content.Raw)
			if chat && content.IsArray() {
				if converted, err := apicompat.ChatInputContentToResponses(raw); err == nil {
					raw = converted
				}
			}
			_, _ = b.WriteString(NormalizeCompatSeedJSON(raw))
			return role != "user"
		})
	} else if inp := fields[inputField]; inp.Exists() {
		if inp.Type == gjson.String {
			_, _ = b.WriteString("|input=")
			_, _ = b.WriteString(inp.String())
		} else if inp.IsArray() {
			systemPrefixOpen := true
			inp.ForEach(func(_, item gjson.Result) bool {
				role := item.Get("role").String()
				switch role {
				case "system", "developer":
					if systemPrefixOpen {
						_, _ = b.WriteString("|system=")
						if c := item.Get("content"); c.Exists() {
							_, _ = b.WriteString(NormalizeCompatSeedJSON(json.RawMessage(c.Raw)))
						}
					}
				case "user":
					systemPrefixOpen = false
					if !firstUserCaptured {
						_, _ = b.WriteString("|first_user=")
						if c := item.Get("content"); c.Exists() {
							_, _ = b.WriteString(NormalizeCompatSeedJSON(json.RawMessage(c.Raw)))
						}
						firstUserCaptured = true
					}
				default:
					systemPrefixOpen = false
				}
				if !firstUserCaptured && item.Get("type").String() == "input_text" {
					_, _ = b.WriteString("|first_user=")
					if text := item.Get("text").String(); text != "" {
						_, _ = b.WriteString(text)
					}
					firstUserCaptured = true
				}
				// Later items only matter while the first user turn is missing
				// or a bare input_text item left the system prefix open.
				return !firstUserCaptured || systemPrefixOpen
			})
		}
	}

	if b.Len() == 0 {
		return ""
	}
	return ContentSessionSeedPrefix + b.String()
}

// 只解码工具片段，不为选号解析整段历史。格式错误交由原请求校验处理。
func chatSessionTools(tools, functions, search gjson.Result) (gjson.Result, bool) {
	if !tools.Exists() && !functions.Exists() && !search.Exists() {
		return gjson.Result{}, true
	}
	req := apicompat.ChatCompletionsRequest{WebSearchOptions: json.RawMessage(search.Raw)}
	if tools.Exists() && json.Unmarshal([]byte(tools.Raw), &req.Tools) != nil ||
		functions.Exists() && json.Unmarshal([]byte(functions.Raw), &req.Functions) != nil {
		return gjson.Result{}, false
	}
	converted := req.ResponsesTools()
	if len(converted) == 0 {
		return gjson.Result{}, true
	}
	raw, err := json.Marshal(converted)
	return jsonview.ParseRaw(raw), err == nil
}

// deriveOpenAIAnchoredContentSessionSeed returns the legacy content-derived
// seed only when it contains a meaningful user/input anchor. This preserves
// the existing session derivation while preventing model-only requests from
// becoming a tenant-wide cache routing identity.
func DeriveOpenAIAnchoredContentSessionSeed(body []byte) string {
	if !hasOpenAIContentSessionUserAnchor(body) {
		return ""
	}
	return DeriveOpenAIContentSessionSeed(body)
}

func hasOpenAIContentSessionUserAnchor(body []byte) bool {
	if len(body) == 0 {
		return false
	}

	if messages := gjson.GetBytes(body, "messages"); messages.Exists() && messages.IsArray() {
		anchored := false
		messages.ForEach(func(_, message gjson.Result) bool {
			if strings.TrimSpace(message.Get("role").String()) != "user" {
				return true
			}
			anchored = hasMeaningfulOpenAIContent(message.Get("content"))
			return false
		})
		return anchored
	}

	input := gjson.GetBytes(body, "input")
	if !input.Exists() {
		return false
	}
	if input.Type == gjson.String {
		return strings.TrimSpace(input.String()) != ""
	}
	if !input.IsArray() {
		return false
	}

	anchored := false
	input.ForEach(func(_, item gjson.Result) bool {
		if strings.TrimSpace(item.Get("role").String()) == "user" {
			anchored = hasMeaningfulOpenAIContent(item.Get("content"))
			return false
		}
		if strings.TrimSpace(item.Get("type").String()) == "input_text" {
			anchored = strings.TrimSpace(item.Get("text").String()) != ""
			return false
		}
		return true
	})
	return anchored
}

func hasMeaningfulOpenAIContent(content gjson.Result) bool {
	if !content.Exists() || content.Type == gjson.Null {
		return false
	}
	if content.Type == gjson.String {
		return strings.TrimSpace(content.String()) != ""
	}
	if !content.IsArray() {
		normalized, ok := normalizeNonEmptyCompatSeedJSON(content)
		return ok && strings.TrimSpace(normalized) != ""
	}

	meaningful := false
	content.ForEach(func(_, item gjson.Result) bool {
		if item.Type == gjson.String {
			meaningful = strings.TrimSpace(item.String()) != ""
		} else if text := item.Get("text"); text.Exists() {
			meaningful = strings.TrimSpace(text.String()) != ""
		} else if item.IsObject() || item.IsArray() {
			// 非文本块只需判断是否非空，图片数据留给摘要计算流式读取。
			item.ForEach(func(_, _ gjson.Result) bool {
				meaningful = true
				return false
			})
		} else {
			meaningful = item.Type != gjson.Null
		}
		return !meaningful
	})
	return meaningful
}

// deriveOpenAIStablePrefixSessionSeed builds a seed from the reusable prefix
// of an OpenAI-format request. User and assistant content are deliberately
// excluded so independent prompts with the same system/tool prefix can share
// an upstream prompt-cache routing identity.
//
// An empty result means the request has no meaningful stable prefix. Callers
// must then use a narrower fallback instead of grouping all requests by tenant
// and model alone.
func DeriveOpenAIStablePrefixSessionSeed(body []byte) string {
	if len(body) == 0 {
		return ""
	}

	var b strings.Builder
	hasStablePrefix := false
	appendJSON := func(label string, value gjson.Result) {
		normalized, ok := normalizeNonEmptyCompatSeedJSON(value)
		if !ok {
			return
		}
		_, _ = b.WriteString("|")
		_, _ = b.WriteString(label)
		_, _ = b.WriteString("=")
		_, _ = b.WriteString(normalized)
		hasStablePrefix = true
	}

	if tools := gjson.GetBytes(body, "tools"); tools.Exists() && tools.IsArray() {
		appendJSON("tools", tools)
	}
	if funcs := gjson.GetBytes(body, "functions"); funcs.Exists() && funcs.IsArray() {
		appendJSON("functions", funcs)
	}
	if instructions := gjson.GetBytes(body, "instructions"); strings.TrimSpace(instructions.String()) != "" {
		appendJSON("instructions", instructions)
	}

	appendSystemMessages := func(items gjson.Result) {
		items.ForEach(func(_, item gjson.Result) bool {
			role := strings.TrimSpace(item.Get("role").String())
			switch role {
			case "system", "developer":
				appendJSON(role, item.Get("content"))
			default:
				return false
			}
			return true
		})
	}

	if messages := gjson.GetBytes(body, "messages"); messages.Exists() && messages.IsArray() {
		appendSystemMessages(messages)
	} else if input := gjson.GetBytes(body, "input"); input.Exists() && input.IsArray() {
		appendSystemMessages(input)
	}

	if !hasStablePrefix {
		return ""
	}
	return contentStablePrefixSessionSeedPrefix + b.String()
}

func normalizeNonEmptyCompatSeedJSON(value gjson.Result) (string, bool) {
	if !value.Exists() || value.Type == gjson.Null {
		return "", false
	}
	normalized := NormalizeCompatSeedJSON(json.RawMessage(value.Raw))
	switch normalized {
	case "", `""`, "[]", "{}", "null":
		return "", false
	default:
		return normalized, true
	}
}
