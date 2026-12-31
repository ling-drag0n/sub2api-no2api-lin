package gateway

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
)

const siwcSearchHint = "Use client tool_search or declare tools explicitly"

type siwcToolChange uint8

const (
	siwcToolsUnchanged siwcToolChange = iota
	siwcToolsRewritten
	siwcToolsAppended // 仅此状态表示在 input 末尾新建了工具组。
)

// 移植自 DeanZFC/sub2api-custom 9db5762d 的静态工具声明契约。
// 客户端搜索先由 lowerSIWCClientSearch 降级；此处实体化声明并移除旧搜索标记。
func normalizeSIWCTools(request map[string]any) (siwcToolChange, error) {
	if siwcSearchChoice(request["tool_choice"]) {
		return siwcToolsUnchanged, &siwcInputError{"tool_choice", "invalid_tools", "cannot select tool_search. " + siwcSearchHint}
	}
	var state siwcToolDeclarations
	var kept, moved []any
	current := make(siwcToolSet)
	placed := make(siwcToolSet)
	tools, ok := request["tools"].([]any)
	if !ok && request["tools"] != nil {
		return siwcToolsUnchanged, &siwcInputError{"tools", "invalid_tools", "tools must be an array"}
	}
	for i, raw := range tools {
		tool, err := state.unique(raw, current)
		if err != nil {
			return siwcToolsUnchanged, siwcDeclarationError(fmt.Sprintf("tools[%d]", i), err)
		}
		if tool == nil {
			continue
		}
		switch tool["type"] {
		case "function", "custom":
			moved = append(moved, tool)
			state.changed = true
		default:
			if tool["type"] == "namespace" {
				placed[siwcToolName(tool)] = tool
			}
			kept = append(kept, tool)
		}
	}

	// 保留历史工具的位置和引用，等价时使用本次请求的显式声明。
	// 只复制工具组和外层切片，整份请求校验通过后再写回。
	input, _ := request["input"].([]any)
	var target map[string]any
	var emptied []int
	for i, raw := range input {
		item, _ := raw.(map[string]any)
		if item["type"] != "additional_tools" {
			continue
		}
		declarations, ok := item["tools"].([]any)
		if !ok {
			return siwcToolsUnchanged, &siwcInputError{fmt.Sprintf("input[%d].tools", i), "invalid_tools", "additional_tools.tools must be an array"}
		}
		if target == nil {
			input = append([]any(nil), input...)
		}
		explicit := make([]any, 0, len(declarations))
		for j, declaration := range declarations {
			tool, err := state.unique(declaration, placed)
			if err != nil {
				return siwcToolsUnchanged, siwcDeclarationError(fmt.Sprintf("input[%d].tools[%d]", i, j), err)
			}
			if tool == nil {
				continue
			}
			if preferred := current[siwcToolName(tool)]; preferred != nil {
				if !sameSIWCToolContract(preferred, tool) {
					return siwcToolsUnchanged, siwcSearchToolsProblem(errSIWCToolConflict.Error())
				}
				tool = preferred
			}
			explicit = append(explicit, tool)
		}
		item = maps.Clone(item)
		item["tools"] = explicit
		input[i] = item
		if target == nil {
			target = item
		}
		if len(declarations) > 0 && len(explicit) == 0 {
			emptied = append(emptied, i)
		}
	}
	if state.search && !state.static {
		return siwcToolsUnchanged, &siwcInputError{"tools", "invalid_tools", "Cannot resolve tool_search without explicit tools. " + siwcSearchHint}
	}
	if !state.changed {
		return siwcToolsUnchanged, nil
	}
	change := siwcToolsRewritten
	if target == nil && len(moved) > 0 {
		var err error
		input, err = appendOpenAIResponsesLiteAdditionalTools(request["input"], moved)
		if err != nil {
			return siwcToolsUnchanged, &siwcInputError{"input", "invalid_input", "provide a string or array of input items"}
		}
		change = siwcToolsAppended
	} else if target != nil {
		targetTools, _ := target["tools"].([]any)
		for _, raw := range moved {
			tool, _ := raw.(map[string]any)
			if placed[siwcToolName(tool)] == nil {
				targetTools = append(targetTools, tool)
			}
		}
		target["tools"] = targetTools
		// 首组可能刚接收了新函数。仅移除仍为空且没有引用或额外元数据的组。
		keptInput, start := input[:0], 0
		for _, i := range emptied {
			item, _ := input[i].(map[string]any)
			itemTools, _ := item["tools"].([]any)
			if len(itemTools) > 0 {
				continue
			}
			for key := range item {
				if key != "tools" && key != "type" && (key != "role" || item[key] != "developer") {
					return siwcToolsUnchanged, &siwcInputError{fmt.Sprintf("input[%d]", i), "invalid_tools", "cannot remove a referenced tool group. Start a new session."}
				}
			}
			keptInput = append(keptInput, input[start:i]...)
			start = i + 1
		}
		input = append(keptInput, input[start:]...)
	}
	if len(moved) > 0 || target != nil {
		request["input"] = input
	}
	if len(tools) > 0 {
		if len(kept) == 0 {
			delete(request, "tools")
		} else {
			request["tools"] = kept
		}
	}
	return change, nil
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
	if tool["type"] == "function" {
		for _, alias := range []string{"inputSchema", "input_schema"} {
			schema, ok := tool[alias]
			if !ok {
				continue
			}
			if prior, exists := tool["parameters"]; exists && !reflect.DeepEqual(prior, schema) {
				return nil, errors.New("conflicting function parameter schemas")
			}
			tool = maps.Clone(tool)
			tool["parameters"] = schema
			delete(tool, alias)
			s.changed = true
		}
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
	explicit := make([]any, 0, len(members))
	names := make(siwcToolSet, len(members))
	for i, raw := range members {
		member, _ := raw.(map[string]any)
		if member["type"] != "function" && member["type"] != "custom" {
			return nil, fmt.Errorf("namespace[%d] unsupported: disable tool_search", i)
		}
		member, err := s.unique(member, names)
		if err != nil {
			return nil, fmt.Errorf("namespace tools[%d] %w", i, err)
		}
		if member != nil {
			explicit = append(explicit, member)
		}
	}
	tool = maps.Clone(tool)
	tool["tools"] = explicit
	return tool, nil
}

var errSIWCToolConflict = errors.New("conflicting tool declarations, supply a single definition per tool")

func siwcDeclarationError(path string, err error) error {
	if errors.Is(err, errSIWCToolConflict) {
		return siwcSearchToolsProblem(errSIWCToolConflict.Error())
	}
	return &siwcInputError{path, "invalid_tools", err.Error()}
}

type siwcToolSet map[string]map[string]any

func siwcToolName(tool map[string]any) string {
	name, _ := tool["name"].(string)
	return strings.TrimSpace(name)
}

func (s *siwcToolDeclarations) unique(raw any, seen siwcToolSet) (map[string]any, error) {
	tool, err := s.explicit(raw)
	if err != nil || tool == nil {
		return nil, err
	}
	name := siwcToolName(tool)
	if name == "" {
		return tool, nil
	}
	if prior := seen[name]; prior != nil {
		if !sameSIWCToolContract(prior, tool) {
			return nil, errSIWCToolConflict
		}
		s.changed = true
		return nil, nil
	}
	seen[name] = tool
	return tool, nil
}

// 只在重名时构造比较视图。仅忽略声明说明和成员顺序，参数、格式、strict 原样比较。
func sameSIWCToolContract(left, right map[string]any) bool {
	return reflect.DeepEqual(siwcToolContract(left), siwcToolContract(right))
}

func siwcToolContract(tool map[string]any) map[string]any {
	contract := maps.Clone(tool)
	delete(contract, "description")
	if tool["type"] == "namespace" {
		members, _ := tool["tools"].([]any)
		byName := make(siwcToolSet, len(members))
		for _, raw := range members {
			member, _ := raw.(map[string]any)
			byName[siwcToolName(member)] = siwcToolContract(member)
		}
		contract["tools"] = byName
	}
	return contract
}
