package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/identity"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/ctxkey"

	"github.com/google/uuid"
)

type openAIWSTurnPricing struct {
	mu sync.Mutex
	at time.Time
}

func openAIWSAttemptUsageContext(parent context.Context) context.Context {
	if parent == nil {
		parent = context.Background()
	}
	// Relay turn numbers restart on account failover. Give every upstream proxy
	// attempt its own namespace so completed turns cannot collide after a retry.
	return context.WithValue(parent, ctxkey.UsageBillingRequestID, uuid.NewString())
}

func openAIWSTurnUsageContext(parent context.Context, turn int) context.Context {
	if parent == nil {
		parent = context.Background()
	}
	requestID, _ := parent.Value(ctxkey.UsageBillingRequestID).(string)
	if strings.TrimSpace(requestID) == "" {
		requestID = uuid.NewString()
	}
	// The turn number is assigned by the relay, never taken from client frames.
	return context.WithValue(parent, ctxkey.UsageBillingRequestID, fmt.Sprintf("%s:turn:%d", requestID, turn))
}

func (p *openAIWSTurnPricing) freeze(at time.Time) {
	p.mu.Lock()
	p.at = at
	p.mu.Unlock()
}

func (p *openAIWSTurnPricing) current() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.at
}

// openAIWSTurnAPIKeyLookup 是后续 turn 重取 API Key 认证快照的入口
// （APIKeyService.GetByKey：经 L1/L2 认证缓存，未命中才回源）。
type openAIWSTurnAPIKeyLookup interface {
	GetByKey(ctx context.Context, key string) (*domain.APIKey, error)
}

// openAIWSTurnBillingAPIKeys 按 turn 号保存每个 turn 计费用的 API Key 快照。
//
// API Key 认证快照只在建连时取一次。若连接内所有 turn 共用它，分组定价（倍率、
// 高峰、图片定价、利润门参数）会停留在建连时刻：管理员调价后，已打开的长连接
// 在客户端重连前一直按旧价计费、按旧售价过利润门，而 HTTP 请求每次都经认证缓存
// 取快照，缓存失效后即生效。
//
// 因此后续 turn 在 BeforeTurn（与 HTTP 请求进入认证中间件同位）经同一认证缓存
// 重取快照，采用其中的分组，作为该 turn 利润门准入与用量计费共同的分组；同时采用
// Key 的 5h/1d/7d 金额窗口上限，使新加或调整的上限像 HTTP 一样在下一 turn 生效。
// 连接固定在已调度的组。撤销、停用和换组都要求重连，只有查询服务临时故障沿用连接快照。
//
// 首轮沿用刚经认证中间件取得的建连快照；没有经过 BeforeTurn 的 turn 回退建连
// 快照。只保留当前与上一个 turn：下一 turn 的 BeforeTurn 先于上一 turn 的
// AfterTurn 执行时，上一 turn 仍取到自己的快照。
type openAIWSTurnBillingAPIKeys struct {
	mu   sync.Mutex
	keys map[int]*domain.APIKey
}

// begin 在 BeforeTurn 重装利润门前调用：后续 turn 重取计费分组并按 turn 记下，
// 返回换入该分组的上下文供本 turn 的利润门使用。
func (k *openAIWSTurnBillingAPIKeys) begin(ctx context.Context, apiKeyService *identity.APIKeyService, turn int, conn *domain.APIKey) (context.Context, *domain.APIKey) {
	turnKey := conn
	if turn > 1 && apiKeyService != nil {
		turnKey = refreshOpenAIWSTurnBillingAPIKey(ctx, apiKeyService, conn)
		if turnKey == nil {
			return ctx, nil
		}
	}
	k.set(turn, turnKey)
	return domain.WithTurnBillingRate(withOpenAIWSTurnBillingGroup(ctx, turnKey), turnKey), turnKey
}

func (k *openAIWSTurnBillingAPIKeys) set(turn int, key *domain.APIKey) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.keys == nil {
		k.keys = make(map[int]*domain.APIKey, 2)
	}
	for t := range k.keys {
		if t < turn-1 {
			delete(k.keys, t)
		}
	}
	k.keys[turn] = key
}

func (k *openAIWSTurnBillingAPIKeys) forTurn(turn int, conn *domain.APIKey) *domain.APIKey {
	k.mu.Lock()
	defer k.mu.Unlock()
	if key := k.keys[turn]; key != nil {
		return key
	}
	return conn
}

// 已确认的撤权返回 nil。保留仍在候选列表且符合授权、倍率上限的原连接组，不转移已建立的上游连接。
func refreshOpenAIWSTurnBillingAPIKey(ctx context.Context, lookup openAIWSTurnAPIKeyLookup, conn *domain.APIKey) *domain.APIKey {
	if lookup == nil || conn == nil || conn.Key == "" || conn.GroupID == nil || conn.Group == nil {
		return conn
	}
	latest, err := lookup.GetByKey(ctx, conn.Key)
	if err != nil {
		if errors.Is(err, domain.ErrAPIKeyNotFound) {
			return nil
		}
		return conn
	}
	if latest == nil || latest.ID != conn.ID || latest.UserID != conn.UserID || !latest.IsActive() ||
		latest.IsExpired() || latest.IsQuotaExhausted() || (latest.User != nil && !latest.User.IsActive()) {
		return nil
	}
	var group *domain.Group
	if len(latest.GroupBindings) != 0 {
		for _, binding := range domain.EligibleAPIKeyGroupBindings(latest) {
			if binding.GroupID == *conn.GroupID {
				group = binding.Group
				break
			}
		}
	} else if latest.GroupID != nil && *latest.GroupID == *conn.GroupID {
		group = latest.Group
	}
	if group == nil || !group.IsActive() || group.ID != *conn.GroupID || group.Platform != conn.Group.Platform ||
		group.SubscriptionType != conn.Group.SubscriptionType ||
		(latest.User != nil && !group.IsSubscriptionType() && !latest.User.CanBindGroup(group.ID, group.IsExclusive)) {
		return nil
	}
	turnKey := *latest
	id := group.ID
	turnKey.GroupID, turnKey.Group = &id, group
	if turnKey.User == nil {
		turnKey.User = conn.User
	}
	return &turnKey
}

// 桥接只能在连接已选定的组内重选账号。让本轮的调度与计费共用刚刷新的分组，
// 不能沿用握手时引用旧 Key 的路由状态，也不修改已提交计费的上一轮快照。
func openAIWSBridgeTurn(ctx context.Context, key *domain.APIKey) (context.Context, *domain.APIKey) {
	if key.GroupID == nil || key.Group == nil {
		return ctx, key
	}
	selected := domain.APIKeyRuntimeGroupBinding{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: *key.GroupID}}
	for _, binding := range key.GroupBindings {
		if binding.GroupID == *key.GroupID {
			selected = binding
			break
		}
	}
	selected.Group = key.Group
	turn := *key
	turn.SetGroupBindings([]domain.APIKeyRuntimeGroupBinding{selected})
	ctx = domain.WithAPIKeyGroupRouting(ctx, &turn)
	ctx = domain.WithSelectedAPIKeyGroup(ctx, turn.GroupID)
	return domain.WithHeaderOverrideRequestScope(ctx, turn.UserID, turn.ID, turn.GroupID), &turn
}

// withOpenAIWSTurnBillingGroup 把本 turn 的计费分组换进认证分组上下文，使利润门
// 的售价与本 turn 计费同源。上下文里没有同 ID 的认证分组时不改动。
func withOpenAIWSTurnBillingGroup(ctx context.Context, turnKey *domain.APIKey) context.Context {
	if turnKey == nil || turnKey.Group == nil {
		return ctx
	}
	current, ok := ctx.Value(ctxkey.Group).(*domain.Group)
	if !ok || current == nil || current == turnKey.Group || current.ID != turnKey.Group.ID {
		return ctx
	}
	return context.WithValue(ctx, ctxkey.Group, turnKey.Group)
}
