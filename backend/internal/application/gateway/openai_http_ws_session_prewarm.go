package gateway

import (
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

// 全会话只在新建连接的首轮预热。重连、官方客户端和显式控制帧沿用原请求。
func (a *openAIWSForwardAttempt) shouldPrewarmHTTPWSSession(lease *openaiws.OpenAIWSConnLease) bool {
	if a.attempt > 1 || lease.Reused() || currentHTTPWSSession(a.c).recovering ||
		openai.IsCodexOfficialClientByHeaders(a.c.GetHeader("User-Agent"), a.c.GetHeader("originator")) {
		return false
	}
	_, generate := a.payload["generate"]
	_, parent := a.payload["parent_response_id"]
	return !generate && !parent && a.previousResponseID == ""
}
