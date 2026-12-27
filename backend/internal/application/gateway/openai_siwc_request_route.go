package gateway

import (
	"context"
	"errors"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/tidwall/gjson"
)

// siwcRequestRouteClass is the request-level protocol contract used before
// account selection. Learned capability evidence remains account-scoped.
type siwcRequestRouteClass uint8

const (
	siwcRequestRouteNative siwcRequestRouteClass = iota
	siwcRequestRouteCodexRequired
	siwcRequestRouteInvalid
)

type siwcRequestRoute struct {
	class                      siwcRequestRouteClass
	requiresAgentPlaintextMode bool
}

// siwcRequestProfile is the immutable request-level view shared by account
// selection and capability veto checks. Keeping the route and capability mask
// together prevents the two callers from scanning the same request body with
// different results.
type siwcRequestProfile struct {
	route siwcRequestRoute
	mask  SIWCCapabilityMask
}

type siwcRequestRouteContextKey struct{}

func siwcRequestRouteFromContext(ctx context.Context) (siwcRequestRoute, bool) {
	if ctx == nil {
		return siwcRequestRoute{}, false
	}
	route, ok := ctx.Value(siwcRequestRouteContextKey{}).(siwcRequestRoute)
	return route, ok
}

// inspectSIWCRequestProfile runs request classification and capability
// extraction as one operation. The common native path scans the body once;
// planner-dependent input errors may inspect the normalized plan once more.
func inspectSIWCRequestProfile(body []byte) siwcRequestProfile {
	mask := ExtractSIWCCapabilities(body)
	return siwcRequestProfile{
		route: classifySIWCRequestRouteWithMask(body, mask),
		mask:  mask,
	}
}

// classifySIWCRequestRoute is kept as a small compatibility wrapper for
// callers/tests that only need the route classification.
func classifySIWCRequestRoute(body []byte) siwcRequestRoute {
	return inspectSIWCRequestProfile(body).route
}

// classifySIWCRequestRouteWithMask runs the outbound SIWC planner only for
// request shapes that need tool/input-specific interpretation. Ordinary text
// and function requests stay on the bounded capability scan hot path.
func classifySIWCRequestRouteWithMask(body []byte, capabilities SIWCCapabilityMask) siwcRequestRoute {
	if len(body) == 0 || !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return siwcRequestRoute{class: siwcRequestRouteInvalid}
	}
	if siwcRouteHasMalformedEnvelope(body) {
		return siwcRequestRoute{class: siwcRequestRouteInvalid}
	}
	if !siwcRouteNeedsPlanning(body, capabilities) {
		return siwcRequestRoute{class: siwcRequestRouteNative}
	}

	plan, err := prepareSIWCRequestPlanWithOptions(body, siwcTransportHTTP, false, nil, siwcRequestOptions{})
	if err != nil {
		var problem *siwcInputError
		if !errors.As(err, &problem) {
			return siwcRequestRoute{class: siwcRequestRouteInvalid}
		}
		return classifySIWCInputProblem(problem)
	}
	if ExtractSIWCCapabilities(plan.body)&SIWCCapabilityUnsupportedInput != 0 {
		return siwcRequestRoute{class: siwcRequestRouteCodexRequired}
	}
	return siwcRequestRoute{class: siwcRequestRouteNative}
}

func siwcRouteHasMalformedEnvelope(body []byte) bool {
	tools := gjson.GetBytes(body, "tools")
	if tools.Exists() {
		if !tools.IsArray() {
			return true
		}
		malformed := false
		tools.ForEach(func(_, tool gjson.Result) bool {
			if !tool.IsObject() || strings.TrimSpace(tool.Get("type").String()) == "" {
				malformed = true
				return false
			}
			switch tool.Get("type").String() {
			case "function", "custom":
				name := tool.Get("name")
				if name.Type != gjson.String || strings.TrimSpace(name.String()) == "" {
					malformed = true
					return false
				}
			case "namespace":
				members := tool.Get("tools")
				if !members.IsArray() || len(members.Array()) == 0 {
					malformed = true
					return false
				}
			}
			if flag := tool.Get("defer_loading"); flag.Exists() && flag.Type != gjson.True && flag.Type != gjson.False {
				malformed = true
				return false
			}
			return true
		})
		if malformed {
			return true
		}
	}
	input := gjson.GetBytes(body, "input")
	if input.Exists() && input.Type != gjson.String && input.Type != gjson.Null && !input.IsArray() && !input.IsObject() {
		return true
	}
	if input.IsArray() {
		malformed := false
		input.ForEach(func(_, item gjson.Result) bool {
			if !item.IsObject() {
				malformed = true
				return false
			}
			return true
		})
		return malformed
	}
	return false
}

func siwcRouteNeedsPlanning(body []byte, capabilities SIWCCapabilityMask) bool {
	for _, field := range []string{"background", "conversation", "prompt"} {
		if gjson.GetBytes(body, field).Exists() {
			return true
		}
	}
	if capabilities&SIWCCapabilityUnsupportedInput != 0 {
		return true
	}
	tools := gjson.GetBytes(body, "tools")
	if tools.Exists() {
		if !tools.IsArray() {
			return true
		}
		needsPlan := false
		tools.ForEach(func(_, tool gjson.Result) bool {
			switch tool.Get("type").String() {
			case "tool_search", "namespace":
				needsPlan = true
			case "function", "custom", "web_search", "web_search_preview":
			default:
				needsPlan = true
			}
			return !needsPlan
		})
		if needsPlan {
			return true
		}
	}
	choice := gjson.GetBytes(body, "tool_choice")
	if siwcToolChoiceNeedsPlanning(choice) {
		return true
	}
	input := gjson.GetBytes(body, "input")
	if input.IsArray() {
		needsPlan := false
		input.ForEach(func(_, item gjson.Result) bool {
			needsPlan = item.Get("type").String() == "additional_tools"
			return !needsPlan
		})
		return needsPlan
	}
	return input.Get("type").String() == "additional_tools"
}

func siwcToolChoiceNeedsPlanning(choice gjson.Result) bool {
	if !choice.Exists() {
		return false
	}
	if choice.Type == gjson.String {
		return choice.Str == "tool_search"
	}
	if !choice.IsObject() {
		return false
	}
	if choice.Get("type").String() == "tool_search" {
		return true
	}
	tools := choice.Get("tools")
	if !tools.IsArray() {
		return false
	}
	needsPlan := false
	tools.ForEach(func(_, entry gjson.Result) bool {
		needsPlan = entry.String() == "tool_search" || entry.Get("type").String() == "tool_search"
		return !needsPlan
	})
	return needsPlan
}

func classifySIWCInputProblem(problem *siwcInputError) siwcRequestRoute {
	if problem == nil {
		return siwcRequestRoute{class: siwcRequestRouteInvalid}
	}
	hint := strings.ToLower(problem.hint)
	switch problem.code {
	case "unsupported_input":
		return siwcRequestRoute{class: siwcRequestRouteCodexRequired}
	case "opaque_history":
		return siwcRequestRoute{
			class:                      siwcRequestRouteCodexRequired,
			requiresAgentPlaintextMode: isBareSIWCAgentMessageProblem(problem.param),
		}
	case "invalid_content":
		if strings.Contains(hint, "supported text, image or file") {
			return siwcRequestRoute{class: siwcRequestRouteCodexRequired}
		}
	case "invalid_tools":
		if strings.Contains(hint, "unsupported") ||
			strings.Contains(hint, "dynamic discovery") ||
			strings.Contains(hint, "cannot select tool_search") ||
			strings.Contains(hint, "cannot resolve tool_search") {
			return siwcRequestRoute{class: siwcRequestRouteCodexRequired}
		}
	case "unsupported_request":
		return siwcRequestRoute{class: siwcRequestRouteCodexRequired}
	}
	return siwcRequestRoute{class: siwcRequestRouteInvalid}
}

func isBareSIWCAgentMessageProblem(param string) bool {
	return strings.HasPrefix(param, "input[") && strings.HasSuffix(param, "]") && !strings.Contains(param, ".")
}

// Non-SIWC accounts are never filtered here. Only SIWC candidates are
// removed when the request requires another protocol track.
func siwcAccountAllowedByRequestRoute(ctx context.Context, account *domain.Account) bool {
	if account == nil || !account.IsOpenAISIWC() {
		return true
	}
	route, ok := siwcRequestRouteFromContext(ctx)
	if !ok || route.class != siwcRequestRouteCodexRequired {
		return true
	}
	return route.requiresAgentPlaintextMode && account.GetExtraBool(siwcAgentPlaintextCompatExtraKey)
}
