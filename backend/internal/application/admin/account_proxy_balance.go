package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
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

type ProxyBalancePreview struct {
	PlanToken        string                    `json:"plan_token"`
	Changed          int                       `json:"changed"`
	Unchanged        int                       `json:"unchanged"`
	SkippedBound     int                       `json:"skipped_bound"`
	SkippedShadows   int                       `json:"skipped_shadows"`
	ClearedFallbacks int                       `json:"cleared_fallbacks"`
	OverriddenEgress int                       `json:"overridden_egress"`
	Loads            []domain.ProxyBalanceLoad `json:"loads"`
}

// 快照只含分配依据，按 ID 升序。不用账号 updated_at，避免正常用量刷新使预览失效。
type ProxyBalanceSnapshot struct {
	Accounts      []domain.ProxyBalanceAccount
	Loads         []domain.ProxyBalanceLoad
	ProxyVersions []string
}

// 预览是只读操作。执行时由仓储锁定范围，在同一事务内重算、校验，再批量写入。
type AccountProxyBalanceRepository interface {
	ReadProxyBalance(ctx context.Context, accountIDs, proxyIDs []int64) (*ProxyBalanceSnapshot, error)
	ApplyProxyBalance(ctx context.Context, accountIDs, proxyIDs []int64, decide func(*ProxyBalanceSnapshot) ([]domain.ProxyBalanceChange, error)) error
}

type AccountProxyBalanceService struct {
	repo AccountProxyBalanceRepository
}

func NewAccountProxyBalanceService(repo AccountProxyBalanceRepository) *AccountProxyBalanceService {
	return &AccountProxyBalanceService{repo: repo}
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
	preview, _, err := planAccountProxyBalance(in, snapshot)
	return preview, err
}

func (s *AccountProxyBalanceService) Apply(ctx context.Context, in ProxyBalanceInput, token string) (int, error) {
	if err := in.normalize(); err != nil {
		return 0, err
	}
	if len(token) != sha256.Size*2 {
		return 0, infraerrors.BadRequest("INVALID_PROXY_BALANCE_TOKEN", "a preview token is required")
	}
	var changed int
	err := s.repo.ApplyProxyBalance(ctx, in.AccountIDs, in.ProxyIDs, func(snapshot *ProxyBalanceSnapshot) ([]domain.ProxyBalanceChange, error) {
		preview, changes, err := planAccountProxyBalance(in, snapshot)
		if err != nil {
			return nil, err
		}
		if preview.PlanToken != token {
			return nil, ErrProxyBalanceStale
		}
		changed = len(changes)
		return changes, nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

func planAccountProxyBalance(in ProxyBalanceInput, snapshot *ProxyBalanceSnapshot) (*ProxyBalancePreview, []domain.ProxyBalanceChange, error) {
	if len(snapshot.Accounts) != len(in.AccountIDs) {
		return nil, nil, ErrProxyBalanceStale
	}
	if len(snapshot.Loads) != len(in.ProxyIDs) {
		return nil, nil, ErrProxyBalancePool
	}
	plan, err := domain.PlanProxyBalance(snapshot.Accounts, snapshot.Loads, in.Mode == "rebalance")
	if err != nil {
		return nil, nil, err
	}
	// 仅作乐观并发版本，不是授权令牌；客户端不能指定账号到代理的映射。
	digest := sha256.New()
	if err := json.NewEncoder(digest).Encode([]any{in.Mode, snapshot, plan.Changes}); err != nil {
		return nil, nil, err
	}
	return &ProxyBalancePreview{
		PlanToken:        hex.EncodeToString(digest.Sum(nil)),
		Changed:          len(plan.Changes),
		Unchanged:        plan.Unchanged,
		SkippedBound:     plan.SkippedBound,
		SkippedShadows:   plan.SkippedShadows,
		ClearedFallbacks: plan.ClearedFallbacks,
		OverriddenEgress: plan.OverriddenEgress,
		Loads:            plan.Loads,
	}, plan.Changes, nil
}
