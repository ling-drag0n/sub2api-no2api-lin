package gateway

import (
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// PrepareOpenAIRefreshBlock 在刷新失败的条件写入前读取本机代次，不跨数据库操作持锁。
// 提交后若管理员已清错、删除账号或有更新的停调，迟到的通知不再覆盖运行态。
func (s *OpenAIGatewayService) PrepareOpenAIRefreshBlock(account *domain.Account, until time.Time, reason string) func() {
	if s == nil || account == nil || account.ID <= 0 || !account.IsOpenAIOAuth() {
		return func() {}
	}
	id := account.ID
	before, _ := s.openaiAccountRuntimeBlockGeneration.Load(id)
	return func() {
		mu := s.openAIAccountRuntimeBlockLock(id)
		mu.Lock()
		defer mu.Unlock()
		current, _ := s.openaiAccountRuntimeBlockGeneration.Load(id)
		if current != before || (!until.IsZero() && !until.After(time.Now())) {
			return
		}
		_, _ = s.blockAccountSchedulingLocked(account, until, reason)
	}
}
