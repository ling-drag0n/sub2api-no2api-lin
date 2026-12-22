package openai

import (
	"context"
	"fmt"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// Only sanitized quota data crosses the admin socket. Signed upstream socket
// URLs and authentication headers stay inside the service.
type OpenAIUsagePushEvent struct {
	Type      string                            `json:"type"`
	Transport string                            `json:"transport"`
	Reason    string                            `json:"reason,omitempty"`
	Quota     *gatewayprotocol.OpenAIQuotaUsage `json:"quota,omitempty"`
}

type openAIUsagePushStream struct {
	identity   string
	listeners  map[chan OpenAIUsagePushEvent]struct{}
	cancel     context.CancelFunc
	last       *OpenAIUsagePushEvent
	failedAt   time.Time
	done       chan struct{}
	background bool
}

// 这是单槽额度快照而非计费队列。交接观察者时也只保留最新一帧。
// 调用方持有 usagePushMu，或仍是该观察通道的唯一写入方。
func sendLatestUsageEvent(listener chan OpenAIUsagePushEvent, event OpenAIUsagePushEvent) {
	select {
	case <-listener:
	default:
	}
	listener <- event
}

// SubscribeUsage observes the background-owned stream. Production browsers
// never start or stop upstream WS connections. Non-owner nodes read persisted
// snapshots so viewing an account cannot create a second upstream subscription.
func (s *OpenAIQuotaService) SubscribeUsage(ctx context.Context, accountID int64) (<-chan OpenAIUsagePushEvent, func(), error) {
	if s != nil && s.usageSyncManaged.Load() {
		return s.observeManagedUsage(ctx, accountID)
	}
	return s.subscribeUsage(ctx, accountID, false)
}

func (s *OpenAIQuotaService) usagePushAccount(ctx context.Context, accountID int64) (*domain.Account, error) {
	if s == nil || s.accountRepo == nil {
		return nil, usageInvalid("usage account is unavailable")
	}
	requested, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || requested == nil {
		return nil, usageInvalid("usage account is unavailable")
	}
	if requested.Status != domain.StatusActive {
		return nil, usageInvalid("usage push is limited to active accounts")
	}
	if !requested.IsOpenAIOAuth() {
		return nil, usageInvalid("usage push requires an OpenAI OAuth account")
	}
	return requested, nil
}

func (s *OpenAIQuotaService) usagePushOwner(ctx context.Context, requested *domain.Account) (*domain.Account, string, error) {
	owner, err := gatewayprotocol.ResolveCredentialAccount(ctx, s.accountRepo, requested)
	if err != nil {
		return nil, "", err
	}
	if owner.Status != domain.StatusActive {
		return nil, "", usageInvalid("usage push is limited to active accounts")
	}
	if err := validateUsageOwner(ctx, owner); err != nil {
		return nil, "", err
	}
	identity := usageSyncIdentity(owner)
	if identity == "" {
		return nil, "", fmt.Errorf("usage account identity unavailable")
	}
	return owner, identity, nil
}

func (s *OpenAIQuotaService) subscribeUsage(ctx context.Context, accountID int64, background bool) (<-chan OpenAIUsagePushEvent, func(), error) {
	requested, err := s.usagePushAccount(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	owner, identity, err := s.usagePushOwner(ctx, requested)
	if err != nil {
		return nil, nil, err
	}
	s.usagePushMu.Lock()
	defer s.usagePushMu.Unlock()
	if s.usagePushStreams == nil {
		s.usagePushStreams = make(map[int64]*openAIUsagePushStream)
	}
	for id, entry := range s.usagePushStreams {
		if len(entry.listeners) == 0 && !entry.failedAt.IsZero() && time.Since(entry.failedAt) >= time.Minute {
			delete(s.usagePushStreams, id)
		}
	}
	stream := s.usagePushStreams[accountID]
	if stream != nil && stream.identity != identity {
		stream.cancel()
		for listener := range stream.listeners {
			sendLatestUsageEvent(listener, OpenAIUsagePushEvent{Type: "fallback", Transport: "polling"})
		}
		delete(s.usagePushStreams, accountID)
		stream = nil
	}
	if stream != nil && !stream.failedAt.IsZero() {
		if !background {
			return nil, nil, fmt.Errorf("usage push is cooling down")
		}
		// Background workers own retry scheduling. A failed stream must be
		// replaced before the next attempt; otherwise the worker would attach
		// to a completed channel and never perform a new handshake.
		stream.cancel()
		delete(s.usagePushStreams, accountID)
		stream = nil
	}
	if stream == nil {
		if !background && len(s.usagePushStreams) >= 256 {
			return nil, nil, fmt.Errorf("usage push capacity reached")
		}
		// 握手期间重读凭据时也必须属于创建流时的主体。
		streamCtx, cancel := context.WithCancel(context.WithValue(ctx, usageExpectedOwnerKey{}, owner))
		stream = &openAIUsagePushStream{identity: identity, listeners: make(map[chan OpenAIUsagePushEvent]struct{}), cancel: cancel, done: make(chan struct{}), background: background}
		s.usagePushStreams[accountID] = stream
		target := usageSnapshotTarget(accountID, owner)
		go s.runSharedUsagePush(streamCtx, target, stream)
	}
	channel := make(chan OpenAIUsagePushEvent, 1)
	release, err := s.attachUsageObserverLocked(accountID, stream, channel)
	if err != nil {
		return nil, nil, err
	}
	return channel, release, nil
}

func (s *OpenAIQuotaService) attachUsageObserverLocked(accountID int64, stream *openAIUsagePushStream, channel chan OpenAIUsagePushEvent) (func(), error) {
	if len(stream.listeners) >= 17 {
		return nil, usageInvalid("too many usage observers")
	}
	stream.listeners[channel] = struct{}{}
	if stream.last != nil {
		sendLatestUsageEvent(channel, *stream.last)
	}
	return func() {
		s.usagePushMu.Lock()
		if _, exists := stream.listeners[channel]; !exists {
			s.usagePushMu.Unlock()
			return
		}
		delete(stream.listeners, channel)
		if len(stream.listeners) == 0 {
			if stream.background {
				s.usagePushMu.Unlock()
				return
			}
			stream.cancel()
			if stream.failedAt.IsZero() && s.usagePushStreams[accountID] == stream {
				delete(s.usagePushStreams, accountID)
			}
			done := stream.done
			s.usagePushMu.Unlock()
			if done != nil {
				<-done
			}
			return
		}
		s.usagePushMu.Unlock()
	}, nil
}

func usageSnapshotTarget(accountID int64, owner *domain.Account) gatewayprotocol.OpenAIUsageSnapshotTarget {
	return gatewayprotocol.OpenAIUsageSnapshotTarget{
		AccountID: accountID, OwnerID: owner.ID,
		Workspace: quotaWorkspaceID(owner), User: strings.TrimSpace(owner.GetChatGPTUserID()),
	}
}

func (s *OpenAIQuotaService) runSharedUsagePush(ctx context.Context, target gatewayprotocol.OpenAIUsageSnapshotTarget, stream *openAIUsagePushStream) {
	defer close(stream.done)
	publishLocked := func(event OpenAIUsagePushEvent) {
		stream.last = &event
		for listener := range stream.listeners {
			sendLatestUsageEvent(listener, event)
		}
	}
	err := s.runUsagePush(ctx, target, func(event OpenAIUsagePushEvent) {
		s.usagePushMu.Lock()
		defer s.usagePushMu.Unlock()
		if ctx.Err() == nil {
			publishLocked(event)
		}
	})
	// 一次性发布终态，避免后台收到失败后取消连接，又用普通 fallback 覆盖故障原因。
	s.usagePushMu.Lock()
	defer s.usagePushMu.Unlock()
	if s.usagePushStreams[target.AccountID] != stream {
		return // 凭据替换时已通知原观察者。
	}
	fallback := OpenAIUsagePushEvent{Type: "fallback", Transport: "polling"}
	if ctx.Err() != nil || err == errUsageOwnerChanged {
		delete(s.usagePushStreams, target.AccountID)
	} else if err != nil {
		stream.failedAt = time.Now()
		fallback.Reason = "upstream_unavailable"
	}
	publishLocked(fallback)
}
