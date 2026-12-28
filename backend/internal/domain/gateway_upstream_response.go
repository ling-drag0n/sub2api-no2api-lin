package domain

// HasMeteredWSUsage 表示上游已经产生用量。即使同时返回可重试错误，也只能结算当前尝试。
func (r *OpenAIForwardResult) HasMeteredWSUsage() bool {
	return r != nil && r.OpenAIWSMode && (r.ImageCount > 0 || r.Usage.HasObservedTokens())
}

func (u *OpenAIUsage) HasObservedTokens() bool {
	return u != nil && (u.InputTokens > 0 || u.OutputTokens > 0 ||
		u.CacheReadInputTokens > 0 || u.CacheCreationInputTokens > 0 ||
		u.ImageInputTokens > 0 || u.ImageOutputTokens > 0 || u.ImageCacheReadTokens > 0 ||
		(u.ReasoningTokens != nil && *u.ReasoningTokens > 0))
}

func (u *ClaudeUsage) HasObservedTokens() bool {
	if u == nil {
		return false
	}
	return u.InputTokens > 0 || u.OutputTokens > 0 ||
		u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0 ||
		u.CacheCreation5mTokens > 0 || u.CacheCreation1hTokens > 0 ||
		u.ImageOutputTokens > 0
}
