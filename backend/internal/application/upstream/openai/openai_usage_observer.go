package openai

import (
	"context"
	"encoding/json"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
)

func (s *OpenAIQuotaService) observeManagedUsage(ctx context.Context, accountID int64) (<-chan OpenAIUsagePushEvent, func(), error) {
	channel := make(chan OpenAIUsagePushEvent, 1)
	last := ""
	// 页面可能早于首次业务调用打开。沿用数据库观察节奏，发现本机后台流后
	// 将同一通道交给它；不创建上游订阅，也不延长账号活跃期。
	observe := func(ctx context.Context) (func(), error) {
		account, err := s.usagePushAccount(ctx, accountID)
		if err != nil {
			return nil, err
		}
		s.usagePushMu.Lock()
		stream := s.usagePushStreams[accountID]
		s.usagePushMu.Unlock()
		canReplay := true
		if stream != nil && stream.background {
			// 仅交接时解析母账号。查库和计算身份都在锁外，附着前复核同一条流。
			_, identity, err := s.usagePushOwner(ctx, account)
			if err != nil {
				return nil, err
			}
			s.usagePushMu.Lock()
			canReplay = s.usagePushStreams[accountID] == stream && stream.identity == identity
			if canReplay && stream.failedAt.IsZero() {
				defer s.usagePushMu.Unlock()
				return s.attachUsageObserverLocked(accountID, stream, channel)
			}
			s.usagePushMu.Unlock()
		}

		raw, _ := json.Marshal(account.Extra[openAIQuotaRateLimitSnapshotKey])
		if string(raw) != last {
			last = string(raw)
			if !canReplay {
				// 持久化快照没有身份，旧流退场后也不重放这份旧值。
				return nil, nil
			}
			var quota gatewayprotocol.OpenAIQuotaUsage
			if json.Unmarshal(raw, &quota) == nil && quota.FetchedAt > 0 {
				sendLatestUsageEvent(channel, OpenAIUsagePushEvent{Type: "quota", Transport: "polling", Quota: &quota})
			}
		}
		return nil, nil
	}

	release, err := observe(ctx)
	if err != nil {
		return nil, nil, err
	}
	if release != nil {
		return channel, release, nil
	}
	watchCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for release == nil {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
			}
			callCtx, stop := context.WithTimeout(watchCtx, 5*time.Second)
			release, err = observe(callCtx)
			stop()
			if err != nil {
				sendLatestUsageEvent(channel, OpenAIUsagePushEvent{Type: "fallback", Transport: "polling"})
				return
			}
		}
	}()
	return channel, func() {
		cancel()
		<-done // 等待交接完成，避免漏掉刚注册的观察通道。
		if release != nil {
			release()
		}
	}, nil
}
