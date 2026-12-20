package admin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
)

const (
	maxBalanceAccounts = 20000
	maxBalanceProxies  = 2000
)

var (
	ErrProxyBalanceForced = infraerrors.Conflict("PROXY_BALANCE_FORCED", "global proxy auto-assignment is enabled")
	ErrProxyBalanceStale  = infraerrors.Conflict("PROXY_BALANCE_STALE", "selection or proxy allocation changed; preview again")
	ErrProxyBalancePool   = infraerrors.Conflict("PROXY_BALANCE_PROXY_UNAVAILABLE", "one or more selected proxies are no longer available")
)

type ProxyBalanceInput struct {
	AccountIDs []int64 `json:"account_ids"`
	ProxyIDs   []int64 `json:"proxy_ids"`
	Mode       string  `json:"mode"`
}

// ProxyBalanceTarget 只能包含选择器已公开的字段，不传代理凭据或它们的摘要。
type ProxyBalanceTarget struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
}

type ProxyBalancePreview struct {
	PlanToken        string                    `json:"plan_token"`
	Changed          int                       `json:"changed"`
	Unchanged        int                       `json:"unchanged"`
	SkippedBound     int                       `json:"skipped_bound"`
	SkippedShadows   int                       `json:"skipped_shadows"`
	ClearedFallbacks int                       `json:"cleared_fallbacks"`
	OverriddenEgress int                       `json:"overridden_egress"`
	Loads            []domain.ProxyBalanceLoad `json:"loads"`
	Targets          []ProxyBalanceTarget      `json:"targets"`
}

// 快照只含分配依据，按 ID 升序。不用账号 updated_at，避免正常用量刷新使预览失效。
type ProxyBalanceSnapshot struct {
	Accounts      []domain.ProxyBalanceAccount
	Loads         []domain.ProxyBalanceLoad
	Targets       []ProxyBalanceTarget
	ProxyVersions []string
}

type ProxyBalanceDecision func(*ProxyBalanceSnapshot) (domain.ProxyBalancePlan, error)

// 预览是只读操作。执行时由仓储锁定范围，在同一事务内重算、校验，再批量写入。
type AccountProxyBalanceRepository interface {
	ReadProxyBalance(ctx context.Context, accountIDs, proxyIDs []int64) (*ProxyBalanceSnapshot, error)
	ApplyProxyBalance(ctx context.Context, accountIDs, proxyIDs []int64, decide ProxyBalanceDecision) error
}

type AccountProxyBalanceService struct {
	repo    AccountProxyBalanceRepository
	planKey [sha256.Size]byte
}

func NewAccountProxyBalanceService(repo AccountProxyBalanceRepository, cfg *config.Config) *AccountProxyBalanceService {
	s := &AccountProxyBalanceService{repo: repo}
	// 预览版本包含凭据变化，使用用途隔离的服务端密钥，不把可直接比对的口令摘要交给浏览器。
	// 正常启动后各实例共享已引导的 secret；没有运行配置时只接受本实例签发的预览。
	if cfg != nil && cfg.JWT.Secret != "" {
		s.planKey = sha256.Sum256([]byte("sub2api/account-proxy-balance/v1\x00" + cfg.JWT.Secret))
	} else {
		_, _ = rand.Read(s.planKey[:])
	}
	return s
}

func normalizeBalanceIDs(ids []int64, max int) []int64 {
	if len(ids) == 0 || len(ids) > max {
		return nil
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	if ids[0] <= 0 {
		return nil
	}
	return slices.Compact(ids)
}

func (in *ProxyBalanceInput) normalize() error {
	in.AccountIDs = normalizeBalanceIDs(in.AccountIDs, maxBalanceAccounts)
	in.ProxyIDs = normalizeBalanceIDs(in.ProxyIDs, maxBalanceProxies)
	if len(in.AccountIDs) == 0 || len(in.ProxyIDs) == 0 || (in.Mode != "unbound" && in.Mode != "rebalance") {
		return infraerrors.BadRequest("INVALID_PROXY_BALANCE", "expected 1–20000 account IDs, 1–2000 proxy IDs and mode unbound or rebalance")
	}
	return nil
}

func (s *AccountProxyBalanceService) Preview(ctx context.Context, in ProxyBalanceInput) (*ProxyBalancePreview, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	snapshot, err := s.repo.ReadProxyBalance(ctx, in.AccountIDs, in.ProxyIDs)
	if err != nil {
		return nil, err
	}
	plan, token, err := s.plan(in, snapshot)
	if err != nil {
		return nil, err
	}
	return &ProxyBalancePreview{
		PlanToken:        token,
		Changed:          len(plan.Changes),
		Unchanged:        plan.Unchanged,
		SkippedBound:     plan.SkippedBound,
		SkippedShadows:   plan.SkippedShadows,
		ClearedFallbacks: plan.ClearedFallbacks,
		OverriddenEgress: plan.OverriddenEgress,
		Loads:            plan.Loads,
		Targets:          snapshot.Targets,
	}, nil
}

func (s *AccountProxyBalanceService) Apply(ctx context.Context, in ProxyBalanceInput, token string) (int, error) {
	if err := in.normalize(); err != nil {
		return 0, err
	}
	if len(token) != sha256.Size*2 {
		return 0, infraerrors.BadRequest("INVALID_PROXY_BALANCE_TOKEN", "a preview token is required")
	}
	var changed int
	err := s.repo.ApplyProxyBalance(ctx, in.AccountIDs, in.ProxyIDs, func(snapshot *ProxyBalanceSnapshot) (domain.ProxyBalancePlan, error) {
		plan, current, err := s.plan(in, snapshot)
		if err != nil {
			return domain.ProxyBalancePlan{}, err
		}
		if !hmac.Equal([]byte(current), []byte(token)) {
			return domain.ProxyBalancePlan{}, ErrProxyBalanceStale
		}
		changed = len(plan.Changes)
		return plan, nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

func (s *AccountProxyBalanceService) plan(in ProxyBalanceInput, snapshot *ProxyBalanceSnapshot) (domain.ProxyBalancePlan, string, error) {
	if snapshot == nil || len(snapshot.Accounts) != len(in.AccountIDs) {
		return domain.ProxyBalancePlan{}, "", ErrProxyBalanceStale
	}
	for i, id := range in.AccountIDs {
		if snapshot.Accounts[i].ID != id {
			return domain.ProxyBalancePlan{}, "", ErrProxyBalanceStale
		}
	}
	if len(snapshot.Loads) != len(in.ProxyIDs) || len(snapshot.Targets) != len(in.ProxyIDs) || len(snapshot.ProxyVersions) != len(in.ProxyIDs) {
		return domain.ProxyBalancePlan{}, "", ErrProxyBalancePool
	}
	for i, id := range in.ProxyIDs {
		if snapshot.Targets[i].ID != id || snapshot.Loads[i].ProxyID != id || snapshot.ProxyVersions[i] == "" {
			return domain.ProxyBalancePlan{}, "", ErrProxyBalancePool
		}
	}
	plan, err := domain.PlanProxyBalance(snapshot.Accounts, snapshot.Loads, in.Mode == "rebalance")
	if err != nil {
		return domain.ProxyBalancePlan{}, "", err
	}
	// 仅作乐观并发版本，不是授权令牌；客户端不能指定账号到代理的映射。
	digest := hmac.New(sha256.New, s.planKey[:])
	if err := json.NewEncoder(digest).Encode([]any{in.Mode, snapshot, plan.Changes}); err != nil {
		return domain.ProxyBalancePlan{}, "", err
	}
	return plan, hex.EncodeToString(digest.Sum(nil)), nil
}
