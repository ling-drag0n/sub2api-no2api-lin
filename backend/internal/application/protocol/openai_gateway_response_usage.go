package protocol

import (
	"strconv"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/tidwall/gjson"
)

func ExtractOpenAIUsageFromJSONBytes(body []byte) (domain.OpenAIUsage, bool) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return domain.OpenAIUsage{}, false
	}
	// 诊断、服务层和计量必须取自同一个响应对象，不能跨包装层拼接。
	root := jsonview.ParseRaw(body)
	for _, path := range [...]string{"", "response", "data", "data.response"} {
		response := root
		if path != "" {
			response = root.Get(path)
		}
		usage, ok := OpenAIUsageFromGJSON(response.Get("usage"))
		if !ok {
			continue
		}
		usage.ServiceTier = NormalizeOpenAIServiceTier(strings.Clone(response.Get("service_tier").Str))
		usage.CacheDiagnostics = OpenAIUpstreamCacheDiagnostics(response.Get("prompt_cache_diagnostics"))
		MergeHostedImageGenToolUsage(response.Get("tool_usage.image_gen"), &usage)
		return usage, true
	}
	return domain.OpenAIUsage{}, false
}

// OpenAIUpstreamCacheDiagnostics 只接收公开枚举和非负整数；不保留原文、响应 ID 或未知错误说明。
func OpenAIUpstreamCacheDiagnostics(value gjson.Result) *domain.UpstreamCacheDiagnostics {
	kind := value.Get("type").Str
	switch kind {
	case "cache_hit", "comparison_response_not_found", "unavailable":
		return &domain.UpstreamCacheDiagnostics{Type: strings.Clone(kind)}
	case "cache_miss":
	default:
		return nil
	}
	d := &domain.UpstreamCacheDiagnostics{Type: "cache_miss"}
	switch reason := value.Get("reason").Str; reason {
	case "model_changed", "prompt_cache_key_changed", "service_tier_changed", "tools_changed",
		"text_format_changed", "reasoning_effort_changed", "verbosity_changed", "context_compacted", "input_changed":
		d.Reason = strings.Clone(reason)
	}
	count := func(name string) *int64 {
		v := value.Get(name)
		if v.Type != gjson.Number {
			return nil
		}
		n, err := strconv.ParseInt(v.Raw, 10, 64)
		if err != nil || n < 0 {
			return nil
		}
		return &n
	}
	d.CacheMissedTokens = count("cache_missed_tokens")
	d.ComparisonReusableTokens = count("comparison_reusable_tokens")
	return d
}

func MergeHostedImageGenToolUsage(imageGen gjson.Result, usage *domain.OpenAIUsage) {
	if !imageGen.Exists() || !imageGen.IsObject() {
		return
	}
	if usage.ImageOutputTokens == 0 {
		if v := imageGen.Get("output_tokens_details.image_tokens").Int(); v > 0 {
			usage.ImageOutputTokens = int(v)
		}
	}
	if usage.ImageInputTokens == 0 {
		if v := imageGen.Get("input_tokens_details.image_tokens").Int(); v > 0 {
			usage.ImageInputTokens = int(v)
		}
	}
}

func OpenAIUsageFromGJSON(value gjson.Result) (domain.OpenAIUsage, bool) {
	if !value.Exists() || !value.IsObject() {
		return domain.OpenAIUsage{}, false
	}
	inputTokens := value.Get("input_tokens").Int()
	if inputTokens == 0 {
		inputTokens = value.Get("prompt_tokens").Int()
	}
	outputTokens := value.Get("output_tokens").Int()
	if outputTokens == 0 {
		outputTokens = value.Get("completion_tokens").Int()
	}
	cacheReadTokens, cacheReadPresent := apicompat.CacheReadTokensFromUsage(value)
	cacheCreationTokens := OpenAICacheCreationTokensFromUsage(value)
	cache30m, cache12h := OpenAICacheCreationTTLTokensFromUsage(value, cacheCreationTokens)
	imageOutputTokens := value.Get("output_tokens_details.image_tokens").Int()
	if imageOutputTokens == 0 {
		imageOutputTokens = value.Get("completion_tokens_details.image_tokens").Int()
	}
	// 图片输入 token（如 gpt-image-2 的 /v1/images/edits 带图请求），
	// 上游在 input_tokens_details.image_tokens 单独回传，用于图/文输入分价计费。
	// 普通文本请求该字段为 0，走原路径行为不变。
	imageInputTokens := FirstPositiveGJSONInt(
		value.Get("input_tokens_details.image_tokens"),
		value.Get("prompt_tokens_details.image_tokens"),
	)
	return domain.OpenAIUsage{
		ReasoningTokens:             apicompat.ReasoningTokensFromUsage(value),
		InputTokens:                 int(inputTokens),
		ImageInputTokens:            imageInputTokens,
		OutputTokens:                int(outputTokens),
		CacheCreationInputTokens:    cacheCreationTokens,
		CacheReadInputTokens:        cacheReadTokens,
		CacheReadInputTokensPresent: cacheReadPresent,
		ImageOutputTokens:           int(imageOutputTokens),
		CacheCreation30mInputTokens: cache30m,
		CacheCreation12hInputTokens: cache12h,
	}, true
}

// openAICacheCreationTTLTokensFromUsage reads the reported 30m/12h write split.
// Missing, partial or inconsistent details keep the aggregate's legacy price;
// request-side TTL hints never prove which lifetime was written.
func OpenAICacheCreationTTLTokensFromUsage(value gjson.Result, aggregate int) (int, int) {
	return apicompat.CacheCreationTTLTokensFromUsage(value, aggregate)
}

func OpenAICacheCreationTokensFromUsage(value gjson.Result) int {
	for _, nested := range []gjson.Result{
		value.Get("input_tokens_details.cache_write_tokens"),
		value.Get("prompt_tokens_details.cache_write_tokens"),
		value.Get("input_tokens_details.cache_creation_tokens"),
		value.Get("prompt_tokens_details.cache_creation_tokens"),
	} {
		if nested.Exists() {
			return max(int(nested.Int()), 0)
		}
	}

	return FirstPositiveGJSONInt(
		value.Get("cache_write_tokens"),
		value.Get("cache_creation_input_tokens"),
		value.Get("cache_write_input_tokens"),
		value.Get("cache_creation_tokens"),
	)
}
