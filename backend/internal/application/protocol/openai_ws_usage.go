package protocol

import (
	"strconv"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/tidwall/gjson"
)

// ObserveOpenAIWSUsage 在同一份已校验的事件上收集计量和上游执行证据。
// 工具已经执行但还没有可结算的 token 时，也不能重放业务请求。
func ObserveOpenAIWSUsage(message []byte, eventType string, terminal bool, usage *domain.OpenAIUsage, images *OpenAIImageOutputCounter) (progress bool) {
	if strings.HasSuffix(eventType, ".delta") {
		return false
	}
	root := ProjectOpenAIImageAccounting(jsonview.ParseRaw(message))
	response := ProjectOpenAIImageAccounting(root.Response)
	images.addEventOutput(root, response)
	if eventType == "response.output_item.done" && strings.HasSuffix(root.item.Get("type").Str, "_call") {
		progress = true
	}
	// 错误中的 data 可能是请求回显。仅普通响应接受既有的 data 包装。
	failure := eventType == "error" || eventType == "response.failed" || eventType == ""
	if !failure && !strings.HasPrefix(eventType, "response.") {
		return false
	}
	views := []openAIImageAccountingView{root, response}
	if !failure && root.data.Exists() {
		images.AddDataArray(root.data)
		if root.data.IsObject() {
			data := ProjectOpenAIImageAccounting(root.data)
			views = append(views, data, ProjectOpenAIImageAccounting(data.Response))
		}
	}
	observed := false
	var envelope gjson.Result
	for _, view := range views {
		if view.Output.IsArray() && view.Output.Get("0").Exists() ||
			view.toolUsage.IsObject() && len(view.toolUsage.Map()) > 0 {
			progress = true
		}
		if view.Duplicate {
			continue
		}
		// 一旦命中非零用量，后续包装层就不再参与诊断归属。
		if !observed && view.Object.Exists() {
			envelope = view.Object
		}
		image := view.toolUsage.Get("image_gen")
		if image.IsObject() && validWSUsageCounters(image, 0) {
			images.reportedCount = max(images.reportedCount, int(image.Get("images").Int()))
		} else {
			image = gjson.Result{}
		}
		if !view.usage.IsObject() || !validWSUsageCounters(view.usage, 0) {
			continue
		}
		images.reportedCount = max(images.reportedCount, int(view.usage.Get("images").Int()))
		if view.usage.Get("total_tokens").Int() > 0 {
			// 只有总量也能证明请求已执行，但无法据此拆分输入、输出价格。
			progress = true
		}
		if observed {
			continue
		}
		snapshot, _ := OpenAIUsageFromGJSON(view.usage)
		snapshot.ServiceTier = NormalizeOpenAIServiceTier(strings.Clone(view.Object.Get("service_tier").String()))
		MergeHostedImageGenToolUsage(image, &snapshot)
		mergeWSUsageSnapshot(usage, snapshot, terminal)
		observed = snapshot.HasObservedTokens()
	}
	if (eventType == "response.completed" || eventType == "response.done") && usage.HasObservedTokens() {
		// 仅借用进度帧计量时才从完成帧回退取诊断。response 优先于旁路 data。
		if !observed && !response.Duplicate && response.Object.Exists() {
			envelope = response.Object
		}
		usage.CacheDiagnostics = OpenAIUpstreamCacheDiagnostics(envelope.Get("prompt_cache_diagnostics"))
	}
	return progress
}

// gjson.Int 会转换布尔值、字符串并截断小数。只检查计量字段和其明细。
func validWSUsageCounters(value gjson.Result, depth int) bool {
	valid := true
	seen := make(map[string]struct{})
	value.ForEach(func(key, v gjson.Result) bool {
		if _, duplicate := seen[key.Str]; duplicate {
			valid = false
			return false
		}
		seen[key.Str] = struct{}{}
		switch {
		case strings.HasSuffix(key.Str, "_tokens"), key.Str == "images", key.Str == "thoughtsTokenCount":
			_, err := strconv.ParseUint(v.Raw, 10, strconv.IntSize-1)
			valid = v.Type == gjson.Number && err == nil
		case depth < 2 && strings.HasSuffix(key.Str, "_details") && v.IsObject():
			valid = validWSUsageCounters(v, depth+1)
		}
		return valid
	})
	return valid
}

// 中间事件是累计快照，不能相加。非零终态优先，空终态不能抹去前面的计量。
func mergeWSUsageSnapshot(dst *domain.OpenAIUsage, next domain.OpenAIUsage, terminal bool) {
	if (terminal && next.HasObservedTokens()) || (!dst.HasObservedTokens() && !dst.CacheReadInputTokensPresent) {
		*dst = next
		return
	}
	// 中间帧可单独上报缓存零值；它是观测证据，不是已计费或已执行的证据。
	if !terminal {
		dst.CacheReadInputTokensPresent = dst.CacheReadInputTokensPresent || next.CacheReadInputTokensPresent
	}
	if !next.HasObservedTokens() {
		return
	}
	dst.InputTokens = max(dst.InputTokens, next.InputTokens)
	dst.OutputTokens = max(dst.OutputTokens, next.OutputTokens)
	dst.CacheReadInputTokens = max(dst.CacheReadInputTokens, next.CacheReadInputTokens)
	dst.ImageInputTokens = max(dst.ImageInputTokens, next.ImageInputTokens)
	dst.ImageOutputTokens = max(dst.ImageOutputTokens, next.ImageOutputTokens)
	// 写入总量和 TTL 拆分必须来自同一快照。相同总量只补明细。
	hasTTL := next.CacheCreation30mInputTokens > 0 || next.CacheCreation12hInputTokens > 0
	if next.CacheCreationInputTokens > dst.CacheCreationInputTokens ||
		next.CacheCreationInputTokens == dst.CacheCreationInputTokens && hasTTL {
		dst.CacheCreationInputTokens = next.CacheCreationInputTokens
		dst.CacheCreation30mInputTokens = next.CacheCreation30mInputTokens
		dst.CacheCreation12hInputTokens = next.CacheCreation12hInputTokens
	}
	if next.ReasoningTokens != nil && (dst.ReasoningTokens == nil || *next.ReasoningTokens > *dst.ReasoningTokens) {
		dst.ReasoningTokens = next.ReasoningTokens
	}
	if next.ServiceTier != nil {
		dst.ServiceTier = next.ServiceTier
	}
}
