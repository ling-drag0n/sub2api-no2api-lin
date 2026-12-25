package gateway

import (
	"encoding/json"
	"strings"
)

// DeanZFC 9db5762d 的 LowerClientToolSearch 窄适配。
// 只改客户端搜索，不调用会同时降级 custom/namespace 的通用适配器。
func lowerSIWCSearchWire(declaration map[string]any, history []map[string]any) error {
	for _, item := range history {
		switch item["type"] {
		case "tool_search_call":
			arguments, err := json.Marshal(item["arguments"])
			if err != nil {
				return siwcSearchToolsProblem("Cannot encode tool_search arguments")
			}
			item["type"], item["name"] = "function_call", "tool_search"
			item["arguments"] = string(arguments)
			delete(item, "execution")
		case "tool_search_output":
			output, err := json.Marshal(item["tools"])
			if err != nil {
				return siwcSearchToolsProblem("Cannot encode tool_search result")
			}
			item["type"], item["output"] = "function_call_output", string(output)
			delete(item, "tools")
			delete(item, "status")
			delete(item, "execution")
		}
		if id, _ := item["id"].(string); id != "" && !strings.HasPrefix(id, "fc") {
			switch {
			case strings.HasPrefix(id, "tsc_"):
				item["id"] = "fc_" + strings.TrimPrefix(id, "tsc_")
			case strings.HasPrefix(id, "ctc_"):
				item["id"] = "fc_" + strings.TrimPrefix(id, "ctc_")
			default:
				delete(item, "id")
			}
		}
	}
	delete(declaration, "execution")
	declaration["type"], declaration["name"] = "function", "tool_search"
	if declaration["description"] == nil {
		declaration["description"] = "Search and load tools from the client for the current task."
	}
	if declaration["parameters"] == nil {
		declaration["parameters"] = json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Search query for tools or connectors to load."},"limit":{"type":"integer","description":"Maximum number of tool groups to return."}},"required":["query"]}`)
	}
	return nil
}
