package gateway

import (
	"errors"
	"fmt"
	"maps"
	"strings"
)

const siwcSearchHint = "Use client tool_search or declare tools explicitly"

// 移植自 DeanZFC/sub2api-custom 9db5762d 的静态工具声明契约。
// 客户端搜索先由 lowerSIWCClientSearch 降级；此处实体化声明并移除旧搜索标记。
func normalizeSIWCTools(request map[string]any) (bool, error) {
	if siwcSearchChoice(request["tool_choice"]) {
		return false, &siwcInputError{"tool_choice", "invalid_tools", "cannot select tool_search. " + siwcSearchHint}
	}
	var state siwcToolDeclarations
	var kept, moved []any
	tools, ok := request["tools"].([]any)
	if !ok && request["tools"] != nil {
		return false, &siwcInputError{"tools", "invalid_tools", "tools must be an array"}
	}
	for i, raw := range tools {
		tool, err := state.explicit(raw)
		if err != nil {
			return false, &siwcInputError{fmt.Sprintf("tools[%d]", i), "invalid_tools", err.Error()}
		}
		if tool == nil {
			continue
		}
		switch tool["type"] {
		case "function", "custom":
			moved = append(moved, tool)
			state.changed = true
		default:
			kept = append(kept, tool)
		}
	}

	// 合并器会原地更新第一个 carrier；只复制 carrier 及其外层切片，
	// 不复制大段消息或工具输出，并确保任何失败都不改变原请求。
	input, _ := request["input"].([]any)
	cloned := false
	var searchOnly []int
	for i, raw := range input {
		item, _ := raw.(map[string]any)
		if item["type"] != "additional_tools" {
			continue
		}
		declarations, ok := item["tools"].([]any)
		if !ok {
			return false, &siwcInputError{fmt.Sprintf("input[%d].tools", i), "invalid_tools", "additional_tools.tools must be an array"}
		}
		if !cloned {
			input = append([]any(nil), input...)
			cloned = true
		}
		explicit := make([]any, 0, len(declarations))
		for j, declaration := range declarations {
			tool, err := state.explicit(declaration)
			if err != nil {
				return false, &siwcInputError{fmt.Sprintf("input[%d].tools[%d]", i, j), "invalid_tools", err.Error()}
			}
			if tool != nil {
				explicit = append(explicit, tool)
			}
		}
		item = maps.Clone(item)
		item["tools"] = explicit
		input[i] = item
		if len(declarations) > 0 && len(explicit) == 0 {
			searchOnly = append(searchOnly, i)
		}
	}
	if state.search && !state.static {
		return false, &siwcInputError{"tools", "invalid_tools", "Cannot resolve tool_search without explicit tools. " + siwcSearchHint}
	}
	if len(moved) > 0 || cloned {
		var err error
		source := request["input"]
		if cloned {
			source = input
		}
		input, err = appendOpenAIResponsesLiteAdditionalTools(source, moved)
		if err != nil {
			// 共享合并器的错误含调用方工具名，替换为固定错误。
			return false, &siwcInputError{"tools", "invalid_tools", "The request has conflicting tool declarations. Supply a single definition per tool."}
		}
		// 第一个旧搜索组可能已经接收合并的函数。只删除仍为空、
		// 且不含引用 ID 或其他元数据的搜索组，保留消息顺序。
		keptInput, start := input[:0], 0
		for _, i := range searchOnly {
			item, ok := input[i].(map[string]any)
			if !ok {
				return false, &siwcInputError{fmt.Sprintf("input[%d]", i), "invalid_tools", "additional_tools must be an object"}
			}
			itemTools, ok := item["tools"].([]any)
			if !ok {
				return false, &siwcInputError{fmt.Sprintf("input[%d].tools", i), "invalid_tools", "additional_tools.tools must be an array"}
			}
			if len(itemTools) > 0 {
				continue
			}
			for key := range item {
				if key != "tools" && key != "type" && (key != "role" || item[key] != "developer") {
					return false, &siwcInputError{fmt.Sprintf("input[%d]", i), "invalid_tools", "cannot remove a referenced tool_search group. Start a new session."}
				}
			}
			keptInput = append(keptInput, input[start:i]...)
			start = i + 1
		}
		input = append(keptInput, input[start:]...)
	}
	if !state.changed {
		return false, nil
	}
	if len(moved) > 0 || cloned {
		request["input"] = input
	}
	if len(tools) > 0 {
		if len(kept) == 0 {
			delete(request, "tools")
		} else {
			request["tools"] = kept
		}
	}
	return true, nil
}

func siwcSearchChoice(raw any) bool {
	choice, _ := raw.(map[string]any)
	if raw == "tool_search" || choice["type"] == "tool_search" {
		return true
	}
	allowed, _ := choice["tools"].([]any)
	for _, entry := range allowed {
		tool, _ := entry.(map[string]any)
		if entry == "tool_search" || tool["type"] == "tool_search" {
			return true
		}
	}
	return false
}

type siwcToolDeclarations struct {
	search  bool
	static  bool
	changed bool
}

func (s *siwcToolDeclarations) explicit(raw any) (map[string]any, error) {
	tool, _ := raw.(map[string]any)
	switch tool["type"] {
	case "tool_search":
		for key, value := range tool {
			if key != "type" && (key != "execution" || value != "server") {
				return nil, errors.New("uses dynamic discovery: " + siwcSearchHint)
			}
		}
		s.search, s.changed = true, true
		return nil, nil
	case "web_search", "web_search_preview":
		return tool, nil
	case "namespace", "function", "custom":
		name, _ := tool["name"].(string)
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("requires a tool name")
		}
	default:
		return nil, errors.New("is unsupported: use functions, custom tools, namespaces or web search")
	}
	if flag, ok := tool["defer_loading"]; ok {
		if _, ok := flag.(bool); !ok {
			return nil, errors.New("requires boolean defer_loading")
		}
		tool = maps.Clone(tool)
		delete(tool, "defer_loading")
		s.changed = true
	}
	if tool["type"] != "namespace" {
		s.static = true
		return tool, nil
	}
	members, ok := tool["tools"].([]any)
	if !ok || len(members) == 0 {
		return nil, errors.New("requires explicit namespace tools")
	}
	explicit := make([]any, len(members))
	for i, raw := range members {
		member, _ := raw.(map[string]any)
		if member["type"] != "function" && member["type"] != "custom" {
			return nil, fmt.Errorf("namespace[%d] unsupported: disable tool_search", i)
		}
		var err error
		explicit[i], err = s.explicit(member)
		if err != nil {
			return nil, fmt.Errorf("namespace tools[%d] %w", i, err)
		}
	}
	tool = maps.Clone(tool)
	tool["tools"] = explicit
	return tool, nil
}
