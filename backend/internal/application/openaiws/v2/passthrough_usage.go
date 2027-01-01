package openai_ws_v2

import (
	"bytes"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/tidwall/gjson"
)

type relayUsageSnapshot struct {
	usage      Usage
	responseID string
	bareError  bool
}

func (s *relayUsageSnapshot) bind(responseID, eventType string) {
	// 无 ID 的 error 可紧接权威 response.failed，但不能带入下一轮。
	differentResponse := responseID != "" && s.responseID != "" && responseID != s.responseID
	unrelatedError := s.bareError && (eventType == "response.created" ||
		isTerminalEvent(eventType) && eventType != "response.failed" && (responseID == "" || s.responseID == ""))
	if differentResponse || unrelatedError {
		*s = relayUsageSnapshot{}
	}
	if responseID != "" {
		s.responseID = responseID
	}
	if eventType == "error" {
		s.bareError = true
	}
}

func parseUsageAndAccumulate(
	state *relayState,
	message []byte,
	eventType string,
	onParseFailure func(eventType string, usageRaw string),
) Usage {
	if state == nil || len(message) == 0 {
		return Usage{}
	}
	requireTotals := isTerminalEvent(eventType) || eventType == "error"
	hasUsage := bytes.Contains(message, []byte(`"usage"`))
	if !requireTotals && !hasUsage {
		return Usage{}
	}
	root := jsonview.ParseRaw(message)
	var parsedUsage Usage
	var nestedUsage bool
	if hasUsage {
		counts := root.Get("response.usage")
		nestedUsage = counts.Exists()
		if !nestedUsage {
			counts = root.Get("usage")
		}
		parsedUsage = parseRelayUsage(root, counts, eventType, requireTotals, onParseFailure)
	}
	if !requireTotals {
		// 进度帧是累计快照，按非零字段更新，不累加到连接账单。
		mergeRelayUsageNonZero(&state.turnUsage.usage, parsedUsage)
		return Usage{}
	}
	if !relayUsageHasTokens(parsedUsage) && relayUsageHasTokens(state.turnUsage.usage) {
		parsedUsage = state.turnUsage.usage
		// 仅借用进度帧计量时，诊断仍来自本轮完成帧的响应对象。
		nestedUsage = root.Get("response").IsObject()
	}
	if eventType == "error" {
		state.turnUsage.usage = parsedUsage
		return Usage{}
	}
	if (eventType == "response.completed" || eventType == "response.done") && relayUsageHasTokens(parsedUsage) {
		path := "prompt_cache_diagnostics"
		if nestedUsage {
			path = "response.prompt_cache_diagnostics"
		}
		parsedUsage.CacheDiagnostics = protocol.OpenAIUpstreamCacheDiagnostics(root.Get(path))
	}
	// 终态非零时整份替换，包括明确为零的缓存和输出。
	return state.settleTurnUsage(parsedUsage)
}

func (state *relayState) settleTurnUsage(parsedUsage Usage) Usage {
	state.turnUsage = relayUsageSnapshot{}
	state.usage.InputTokens += parsedUsage.InputTokens
	state.usage.ImageInputTokens += parsedUsage.ImageInputTokens
	state.usage.OutputTokens += parsedUsage.OutputTokens
	state.usage.ReasoningTokens = apicompat.SumReasoningTokens(state.usage.ReasoningTokens, parsedUsage.ReasoningTokens)
	state.usage.CacheCreationInputTokens += parsedUsage.CacheCreationInputTokens
	state.usage.CacheCreation30mTokens += parsedUsage.CacheCreation30mTokens
	state.usage.CacheCreation12hTokens += parsedUsage.CacheCreation12hTokens
	state.usage.CacheReadInputTokens += parsedUsage.CacheReadInputTokens
	state.usage.CacheReadInputTokensPresent = state.usage.CacheReadInputTokensPresent || parsedUsage.CacheReadInputTokensPresent
	state.usage.ImageOutputTokens += parsedUsage.ImageOutputTokens
	return parsedUsage
}

func parseRelayUsage(root, usageResult gjson.Result, eventType string, requireTotals bool, onParseFailure func(string, string)) Usage {
	if !usageResult.Exists() || usageResult.Type == gjson.Null {
		return Usage{}
	}
	usageRaw := strings.TrimSpace(usageResult.Raw)
	if usageRaw == "" || !strings.HasPrefix(usageRaw, "{") {
		recordUsageParseFailure()
		if onParseFailure != nil {
			onParseFailure(eventType, strings.Clone(usageRaw))
		}
		return Usage{}
	}

	inputResult := usageResult.Get("input_tokens")
	if !inputResult.Exists() {
		inputResult = usageResult.Get("prompt_tokens")
	}
	outputResult := usageResult.Get("output_tokens")
	if !outputResult.Exists() {
		outputResult = usageResult.Get("completion_tokens")
	}
	cachedResult := apicompat.CacheReadTokenField(usageResult, false)
	imageTokens := usageResult.Get("output_tokens_details.image_tokens").Int()
	if imageTokens == 0 {
		imageTokens = usageResult.Get("completion_tokens_details.image_tokens").Int()
	}
	imageInputTokens := usageResult.Get("input_tokens_details.image_tokens").Int()
	if imageInputTokens <= 0 {
		imageInputTokens = usageResult.Get("prompt_tokens_details.image_tokens").Int()
	}
	cacheCreation := openAICacheCreationTokensFromUsage(usageResult)
	reasoning := apicompat.ReasoningTokensFromUsage(usageResult)
	if !inputResult.Exists() && !outputResult.Exists() && !cachedResult.Exists() &&
		imageTokens == 0 && imageInputTokens == 0 && cacheCreation == 0 && reasoning == nil {
		return Usage{}
	}
	imageGen := root.Get("response.tool_usage.image_gen")
	if !imageGen.Exists() {
		imageGen = root.Get("tool_usage.image_gen")
	}
	if imageTokens <= 0 {
		imageTokens = max(imageGen.Get("output_tokens_details.image_tokens").Int(), 0)
	}
	if imageInputTokens <= 0 {
		imageInputTokens = max(imageGen.Get("input_tokens_details.image_tokens").Int(), 0)
	}

	inputTokens, inputOK := parseUsageIntField(inputResult, requireTotals)
	outputTokens, outputOK := parseUsageIntField(outputResult, requireTotals)
	if !inputOK || !outputOK || cachedResult.Exists() && !apicompat.ReportedTokenCount(cachedResult) {
		recordUsageParseFailure()
		if onParseFailure != nil {
			onParseFailure(eventType, strings.Clone(usageRaw))
		}
		// 解析失败时不做部分字段累加，避免计费 usage 出现“半有效”状态。
		return Usage{}
	}
	parsedUsage := Usage{
		ReasoningTokens:             reasoning,
		InputTokens:                 inputTokens,
		ImageInputTokens:            int(imageInputTokens),
		OutputTokens:                outputTokens,
		CacheCreationInputTokens:    cacheCreation,
		CacheReadInputTokens:        int(cachedResult.Int()),
		CacheReadInputTokensPresent: cachedResult.Exists(),
		ImageOutputTokens:           int(imageTokens),
	}
	parsedUsage.CacheCreation30mTokens, parsedUsage.CacheCreation12hTokens = apicompat.CacheCreationTTLTokensFromUsage(usageResult, parsedUsage.CacheCreationInputTokens)
	return parsedUsage
}

func relayUsageHasTokens(u Usage) bool {
	return u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0 ||
		u.ImageInputTokens > 0 || u.ImageOutputTokens > 0 || u.ReasoningTokens != nil && *u.ReasoningTokens > 0
}

func mergeRelayUsageNonZero(dst *Usage, src Usage) {
	if src.InputTokens > 0 {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens > 0 {
		dst.OutputTokens = src.OutputTokens
	}
	if src.ReasoningTokens != nil {
		dst.ReasoningTokens = src.ReasoningTokens
	}
	if src.CacheCreationInputTokens > 0 {
		dst.CacheCreationInputTokens = src.CacheCreationInputTokens
		dst.CacheCreation30mTokens = src.CacheCreation30mTokens
		dst.CacheCreation12hTokens = src.CacheCreation12hTokens
	}
	if src.CacheReadInputTokens > 0 {
		dst.CacheReadInputTokens = src.CacheReadInputTokens
	}
	dst.CacheReadInputTokensPresent = dst.CacheReadInputTokensPresent || src.CacheReadInputTokensPresent
	if src.ImageInputTokens > 0 {
		dst.ImageInputTokens = src.ImageInputTokens
	}
	if src.ImageOutputTokens > 0 {
		dst.ImageOutputTokens = src.ImageOutputTokens
	}
}

func parseUsageIntField(value gjson.Result, required bool) (int, bool) {
	if !value.Exists() {
		return 0, !required
	}
	if value.Type != gjson.Number {
		return 0, false
	}
	return int(value.Int()), true
}

func openAICacheCreationTokensFromUsage(value gjson.Result) int {
	for _, field := range []string{
		"input_tokens_details.cache_write_tokens",
		"prompt_tokens_details.cache_write_tokens",
		"input_tokens_details.cache_creation_tokens",
		"prompt_tokens_details.cache_creation_tokens",
	} {
		result := value.Get(field)
		if result.Exists() {
			return max(int(result.Int()), 0)
		}
	}
	for _, field := range []string{
		"cache_write_tokens",
		"cache_creation_input_tokens",
		"cache_write_input_tokens",
		"cache_creation_tokens",
	} {
		if tokens := int(value.Get(field).Int()); tokens > 0 {
			return tokens
		}
	}
	return 0
}
