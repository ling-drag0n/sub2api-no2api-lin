package gateway

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
)

// 移植自 DeanZFC/sub2api-custom 9db5762d 的客户端搜索预检、历史配对和发现合并。
// 窄转换留在本包，回程复用 shared/apicompat，普通 custom/namespace 不降级。

// A compacted history is not an output-only continuation of the previous turn.
const (
	siwcNoUserInput    = -1
	siwcCompactedInput = -2
)

// Lower only explicitly client-executed search. Existing functions, namespace
// members and custom tools retain their native wire formats. This runs on the
// private decode, before validating ordinary call/output pairs.
func lowerSIWCClientSearch(request map[string]any, prior siwcSearchCalls) (bool, error) {
	tools, ok := request["tools"].([]any)
	if !ok && request["tools"] != nil {
		return false, siwcSearchToolsProblem("tools must be an array")
	}
	input, _ := request["input"].([]any)
	lists := [][]any{tools}
	lastUser := siwcNoUserInput
	for i, raw := range input {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "additional_tools":
			group, _ := item["tools"].([]any)
			lists = append(lists, group)
		case "compaction", "compaction_summary":
			lastUser = siwcCompactedInput
		case "agent_message", "input_text", "input_image", "input_file":
			lastUser = i
		case nil, "message":
			if item["role"] == "user" {
				lastUser = i
			}
		}
	}
	var declaration map[string]any
	var otherSearch, conflict bool
	for _, list := range lists {
		for _, raw := range list {
			tool, _ := raw.(map[string]any)
			if tool["type"] == "tool_search" && tool["execution"] == "client" {
				if declaration != nil {
					return false, siwcSearchToolsProblem("Declare client tool_search only once")
				}
				declaration = tool
			} else if tool["type"] == "tool_search" {
				otherSearch = true
			} else if siwcSearchNameConflict(tool) {
				conflict = true
			}
		}
	}
	if declaration == nil {
		return false, nil
	}
	if conflict || otherSearch {
		return false, siwcSearchToolsProblem("Conflicting tool_search declarations")
	}
	for key, field := range declaration {
		valid := false
		switch key {
		case "type", "execution":
			valid = true
		case "description":
			_, valid = field.(string)
		case "parameters":
			schema, _ := field.(map[string]any)
			valid = schema["type"] == "object"
		}
		if !valid {
			return false, siwcSearchToolsProblem("Invalid client tool_search declaration")
		}
	}
	history, discoveries, err := siwcClientSearchHistory(input, lastUser, prior)
	if err != nil {
		return false, err
	}
	added, err := siwcMergeSearchTools(lists, discoveries)
	if err != nil {
		return false, siwcSearchToolsProblem("Conflicting client tool_search results or declarations")
	}
	if err := lowerSIWCSearchWire(declaration, history); err != nil {
		return false, siwcSearchToolsProblem("Cannot encode tool_search history")
	}
	if len(added) > 0 {
		request["tools"] = append(tools, added...)
	}
	choice, _ := request["tool_choice"].(map[string]any)
	if request["tool_choice"] == "tool_search" || (choice["type"] == "tool_search" && len(choice) == 1) {
		request["tool_choice"] = map[string]any{"type": "function", "name": "tool_search"}
	}
	return true, nil
}

func siwcSearchNameConflict(tool map[string]any) bool {
	name, _ := tool["name"].(string)
	if strings.TrimSpace(name) == "tool_search" {
		return true
	}
	if tool["type"] == "namespace" {
		members, _ := tool["tools"].([]any)
		for _, raw := range members {
			member, _ := raw.(map[string]any)
			name, _ := member["name"].(string)
			if strings.TrimSpace(name) == "tool_search" {
				return true
			}
		}
	}
	return false
}

// Only structured client results from paired calls in the current turn can
// supply declarations. Never parse tools out of free text or replay older
// results as executable definitions.
func siwcClientSearchHistory(input []any, lastUser int, prior siwcSearchCalls) (history []map[string]any, discoveries []any, err error) {
	refs := map[string]bool{}
	searchIDs := map[string]bool{}
	for _, raw := range input {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "item_reference":
			id, _ := item["id"].(string)
			refs[id] = true
		case "tool_search_call", "tool_search_output":
			id, _ := item["call_id"].(string)
			searchIDs[id] = true
		}
	}
	calls := map[string]int{}
	for i, raw := range input {
		item, _ := raw.(map[string]any)
		kind, _ := item["type"].(string)
		id, _ := item["call_id"].(string)
		if kind != "tool_search_call" && kind != "tool_search_output" {
			if id != "" && (prior[id] || searchIDs[id]) {
				return nil, nil, siwcSearchInputProblem(i, "tool_search_history", "shares a call_id with a search. Resend distinct tool calls and results")
			}
			continue
		}
		reject := func() error {
			return siwcSearchInputProblem(i, "tool_search_history", "requires a completed client search call and matching output. Resend the full pair")
		}
		status, hasStatus := item["status"]
		execution, hasExecution := item["execution"]
		if strings.TrimSpace(id) == "" || (execution != "client" && (hasExecution || kind == "tool_search_call")) ||
			(hasStatus && status != "completed") {
			return nil, nil, reject()
		}
		if rawID, exists := item["id"]; exists && rawID != nil {
			if itemID, ok := rawID.(string); !ok || refs[itemID] {
				return nil, nil, reject()
			}
		}
		if id != strings.TrimSpace(id) {
			return nil, nil, reject()
		}
		for key := range item {
			switch key {
			case "type", "id", "call_id", "execution", "status":
			case "arguments":
				if kind != "tool_search_call" {
					return nil, nil, reject()
				}
			case "tools":
				if kind != "tool_search_output" {
					return nil, nil, reject()
				}
			default:
				return nil, nil, reject()
			}
		}
		start, seen := calls[id]
		if kind == "tool_search_call" {
			if text, ok := item["arguments"].(string); ok {
				var args map[string]any
				if decodeOpenAIJSONUseNumber([]byte(text), &args) != nil || args == nil {
					return nil, nil, reject()
				}
				item["arguments"] = args
			}
			if _, ok := item["arguments"].(map[string]any); !ok || seen || prior[id] {
				return nil, nil, reject()
			}
			calls[id] = i
		} else {
			found, ok := item["tools"].([]any)
			continuation := !seen && prior[id]
			if (!seen && !continuation) || start < 0 || !ok {
				return nil, nil, reject()
			}
			calls[id] = -1
			if (continuation && lastUser == siwcNoUserInput) || (seen && lastUser >= 0 && start > lastUser) {
				discoveries = append(discoveries, found...)
			}
		}
		history = append(history, item)
	}
	incomplete := -1
	for _, index := range calls {
		if index >= 0 && (incomplete < 0 || index < incomplete) {
			incomplete = index
		}
	}
	if incomplete >= 0 {
		return nil, nil, siwcSearchInputProblem(incomplete, "tool_search_history", "requires the matching client search result")
	}
	return history, discoveries, nil
}

// Keep native namespaces and custom formats. A name may be repeated only
// with the same effective declaration, ignoring defer_loading.
func siwcMergeSearchTools(lists [][]any, found []any) ([]any, error) {
	if len(found) == 0 {
		return nil, nil
	}
	known := make(map[string]map[string]any)
	// A client may return a different subset of one MCP server on each
	// search. Merge those subsets without editing the original result or
	// expanding an explicit namespace supplied outside search.
	namespaces := make(map[string]map[string]any)
	var added []any
	add := func(raw any, discovered bool) error {
		tool, _ := raw.(map[string]any)
		if !discovered && tool["type"] == "tool_search" {
			return nil
		}
		if discovered && (!siwcDiscoverableTool(tool) || siwcSearchNameConflict(tool)) {
			return errors.New("invalid discovery")
		}
		normalized, err := siwcSearchExplicitTool(tool)
		if err != nil {
			return err
		}
		name, _ := normalized["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		if discovered && normalized["type"] == "namespace" {
			if members, ok := namespaces[name]; ok {
				target := known[name]
				if target["description"] != normalized["description"] {
					return errors.New("conflicting namespace")
				}
				for _, raw := range normalized["tools"].([]any) {
					key := raw.(map[string]any)["name"].(string)
					if existing, ok := members[key]; ok {
						if !reflect.DeepEqual(existing, raw) {
							return errors.New("conflicting namespace member")
						}
						continue
					}
					members[key] = raw
					target["tools"] = append(target["tools"].([]any), raw)
				}
				return nil
			}
		}
		if other, ok := known[name]; ok {
			if !reflect.DeepEqual(other, normalized) {
				return errors.New("conflicting tool")
			}
			return nil
		}
		known[name] = normalized
		if discovered {
			if normalized["type"] == "namespace" {
				members := make(map[string]any)
				for _, raw := range normalized["tools"].([]any) {
					members[raw.(map[string]any)["name"].(string)] = raw
				}
				namespaces[name] = members
			}
			added = append(added, normalized)
		}
		return nil
	}
	for _, list := range lists {
		for _, raw := range list {
			if err := add(raw, false); err != nil {
				return nil, err
			}
		}
	}
	for _, raw := range found {
		if err := add(raw, true); err != nil {
			return nil, err
		}
	}
	return added, nil
}

func siwcDiscoverableTool(tool map[string]any) bool {
	name, _ := tool["name"].(string)
	if name == "" || strings.TrimSpace(name) != name {
		return false
	}
	for key, value := range tool {
		switch key {
		case "type", "name":
		case "defer_loading":
			if _, ok := value.(bool); !ok {
				return false
			}
		case "description":
			if _, ok := value.(string); !ok {
				return false
			}
		case "parameters":
			schema, _ := value.(map[string]any)
			if tool["type"] != "function" || schema == nil || (schema["type"] != nil && schema["type"] != "object") {
				return false
			}
		case "strict":
			if _, ok := value.(bool); tool["type"] != "function" || !ok {
				return false
			}
		case "format":
			if _, ok := value.(map[string]any); tool["type"] != "custom" || !ok {
				return false
			}
		case "tools":
			if tool["type"] != "namespace" {
				return false
			}
		default:
			return false
		}
	}
	switch tool["type"] {
	case "function", "custom":
		return true
	case "namespace":
		members, _ := tool["tools"].([]any)
		names := map[string]bool{}
		for _, raw := range members {
			member, _ := raw.(map[string]any)
			name, _ := member["name"].(string)
			if (member["type"] != "function" && member["type"] != "custom") || names[name] || !siwcDiscoverableTool(member) {
				return false
			}
			names[name] = true
		}
		return len(members) > 0
	}
	return false
}
func siwcSearchToolsProblem(hint string) error {
	return &siwcInputError{"tools", "invalid_tools", hint}
}

func siwcSearchInputProblem(index int, code, hint string) error {
	return &siwcInputError{fmt.Sprintf("input[%d]", index), code, hint}
}

func siwcSearchExplicitTool(raw any) (map[string]any, error) {
	tool, _ := raw.(map[string]any)
	switch tool["type"] {
	case "tool_search":
		for key, value := range tool {
			if key != "type" && !(key == "execution" && value == "server") {
				return nil, errors.New("uses dynamic discovery. " + "Use client tool_search or declare tools explicitly.")
			}
		}
		return nil, nil
	case "web_search", "web_search_preview":
		return tool, nil
	case "namespace", "function", "custom":
		name, _ := tool["name"].(string)
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("requires a tool name")
		}
	default:
		return nil, errors.New("is unsupported. Use functions, custom tools, namespaces or web search.")
	}
	if flag, ok := tool["defer_loading"]; ok {
		if _, ok := flag.(bool); !ok {
			return nil, errors.New("requires boolean defer_loading")
		}
		tool = maps.Clone(tool)
		delete(tool, "defer_loading")
	}
	if tool["type"] != "namespace" {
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
			return nil, fmt.Errorf("namespace[%d] unsupported. Disable tool_search.", i)
		}
		var err error
		explicit[i], err = siwcSearchExplicitTool(member)
		if err != nil {
			return nil, fmt.Errorf("namespace tools[%d] %w", i, err)
		}
	}
	tool = maps.Clone(tool)
	tool["tools"] = explicit
	return tool, nil
}
