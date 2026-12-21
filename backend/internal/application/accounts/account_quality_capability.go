package accounts

import (
	"slices"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	approuting "github.com/DR-lin-eng/sub2api-no2api/internal/application/routing"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

// QualityProbePlatform 提供应答通道的内置候选项，不代表账号授权的模型清单。
type QualityProbePlatform struct {
	Platform       string   `json:"platform"`
	Models         []string `json:"models"`
	OAuth          bool     `json:"oauth"`
	SupportsEffort bool     `json:"supports_effort"`
}

func qualityProbePlatforms() []QualityProbePlatform {
	var options []QualityProbePlatform
	for _, spec := range domain.Platforms() {
		if !qualityTextProbePlatformSupported(spec.ID) {
			continue
		}
		p := QualityProbePlatform{
			Platform:       spec.ID,
			Models:         []string{},
			OAuth:          qualityOAuthPlatform(spec.ID),
			SupportsEffort: qualitySupportsEffort(spec.ID),
		}
		// Ollama 的可用模型完全由账号配置决定，不使用通用目录的默认回退。
		if spec.ID != domain.PlatformOllamaCloud {
			for _, model := range approuting.DefaultModelsListCandidateIDs(spec.ID) {
				if spec.ID == domain.PlatformAntigravity && !strings.HasPrefix(model, "gemini-") {
					continue
				}
				if qualityTextModel(model) {
					p.Models = append(p.Models, model)
				}
			}
		}
		options = append(options, p)
	}
	return options
}

func qualityOAuthPlatform(platform string) bool {
	return platform == domain.PlatformOpenAI || platform == domain.PlatformGemini
}

func qualitySupportsEffort(platform string) bool {
	switch platform {
	case domain.PlatformOpenAI, domain.PlatformGemini, domain.PlatformAntigravity, domain.PlatformDeepseek, domain.PlatformZhipu:
		return true
	default:
		return false
	}
}

func qualityTextProbePlatformSupported(platform string) bool {
	switch platform {
	case domain.PlatformOpenAI, domain.PlatformGemini, domain.PlatformAntigravity, domain.PlatformOllamaCloud:
		return true
	default:
		return domain.IsCNProvider(platform)
	}
}

// 只纳入会发送所选题目、能区分正文和思考内容并能确认完整结束的测试通道。
// 返回请求模型和实际映射模型，发起测试时仍传前者，避免重复映射。
func qualityTextProbeModel(account *domain.Account, model string) (requested, mapped string, ok bool) {
	if account == nil || account.IsCredentialShadow() || account.IsSyntheticUITest() || !qualityTextProbePlatformSupported(account.Platform) {
		return "", "", false
	}
	requested = strings.TrimSpace(model)
	switch {
	case account.IsGemini(), account.Platform == domain.PlatformAntigravity:
		// Antigravity 只有原生 Gemini API Key 分支复用了可确认终态的文本解析器。
		if account.Platform == domain.PlatformAntigravity {
			if account.Type != domain.AccountTypeAPIKey || !strings.HasPrefix(requested, "gemini-") {
				return "", "", false
			}
		} else if account.Type != domain.AccountTypeOAuth && account.Type != domain.AccountTypeAPIKey && account.Type != domain.AccountTypeServiceAccount {
			return "", "", false
		}
		if requested == "" {
			requested = geminiDefaultTestModel(account)
		}
		mapped = geminiConnectionTestModel(account, requested)
	default:
		if account.Type != domain.AccountTypeAPIKey && (!account.IsOpenAI() || !account.IsOAuth()) {
			return "", "", false
		}
		if requested == "" && account.IsCNProvider() {
			// 不把 OpenAI 默认模型发往其他平台。
			models := approuting.DefaultModelsListCandidateIDs(account.Platform)
			if len(models) == 0 {
				return "", "", false
			}
			requested = models[0]
		}
		requested = openAIConnectionTestModel(account, requested)
		mapped = account.GetMappedModel(requested)
	}
	if account.IsOllamaCloud() {
		// 该平台的默认测试模型已是可出站目标名，不一定是映射表的键。
		if isOllamaClefModel(mapped) || !slices.Contains(account.GetOllamaCloudOutboundModels(), mapped) {
			return "", "", false
		}
	} else if !account.IsModelSupported(requested) {
		return "", "", false
	}
	if !qualityTextModel(mapped) {
		return "", "", false
	}
	return requested, mapped, true
}

func qualityTextModel(model string) bool {
	name := strings.ToLower(domain.LastOpenAIModelSegment(model))
	if name == "" || domain.IsOpenAIImageGenerationModel(name) || gatewayprotocol.IsGeminiImageOutputModel(name) {
		return false
	}
	// 只排除明确的非答题通道，不要求自定义文本模型出现在内置目录。
	for _, prefix := range []string{"dall-e-", "imagen-", "text-embedding-", "embedding-", "tts-", "whisper-"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	if strings.HasPrefix(name, "gemini-") {
		for _, segment := range strings.Split(name, "-") {
			switch segment {
			case "tts", "embedding", "audio", "live":
				return false
			}
		}
	}
	return true
}

// Clef 使用 System One 结构化判断协议，不能用来回答文本巡检题。按映射后的模型判断。
func isOllamaClefModel(mapped string) bool {
	base, _, _ := strings.Cut(mapped, ":")
	return strings.EqualFold(base, "clef") || strings.EqualFold(base, "clef-2")
}

// 与手动测试共用默认模型选择。映射仍由调用方执行一次。
func openAIConnectionTestModel(account *domain.Account, model string) string {
	if model != "" {
		return model
	}
	if account.IsOllamaCloud() {
		if models := account.GetOllamaCloudOutboundModels(); len(models) > 0 {
			return slices.Min(models)
		}
	}
	if !account.IsOpenCodeGo() {
		if fallback := account.ModelRoutedDefaultTestModel(); fallback != "" {
			return fallback
		}
	}
	return openai.DefaultTestModel
}

// 测试时 Gemini 静态凭据只做精确映射，OAuth 使用原模型名。
func geminiConnectionTestModel(account *domain.Account, model string) string {
	if model == "" {
		model = geminiDefaultTestModel(account)
	}
	if account.Type == domain.AccountTypeAPIKey || account.Type == domain.AccountTypeServiceAccount {
		if mapped, ok := account.GetModelMapping()[model]; ok {
			return mapped
		}
	}
	return model
}

func qualityResponseIncomplete(event map[string]any) bool {
	response, ok := event["response"].(map[string]any)
	if !ok {
		response = event
	}
	status, _ := response["status"].(string)
	return status != "" && status != "completed" || response["incomplete_details"] != nil || response["error"] != nil
}
