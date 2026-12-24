package repository

import (
	"context"
	"math"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	dbpredicate "github.com/DR-lin-eng/sub2api-no2api/ent/predicate"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"

	entsql "entgo.io/ent/dialect/sql"
)

func (r *accountRepository) quotaPauseSettings(ctx context.Context) (domain.OpsOpenAIAccountQuotaAutoPauseSettings, error) {
	values, err := NewSettingRepository(r.client).GetMultiple(ctx, []string{
		domain.SettingKeyOpsAdvancedSettings, domain.SettingKeyAccountInspectionSettings,
	})
	if err != nil {
		return domain.OpsOpenAIAccountQuotaAutoPauseSettings{}, err
	}
	return appsettings.ResolveOpenAIQuotaAutoPauseSettings(values), nil
}

type quotaPauseSet struct {
	ids        []int64
	firstUntil *time.Time
}

// 只预选可能达到阈值或有独立策略的候选。窗口有效期、豁免、预热和用卡由调度器统一判定。
func (r *accountRepository) quotaPausedAccounts(ctx context.Context, active *dbent.AccountQuery, now time.Time) (quotaPauseSet, error) {
	settings, err := r.quotaPauseSettings(ctx)
	if err != nil {
		return quotaPauseSet{}, err
	}
	q := active.Clone().Where(dbaccount.PlatformEQ(domain.PlatformOpenAI), dbaccount.TypeEQ(domain.AccountTypeOAuth),
		func(s *entsql.Selector) {
			extra := s.C(dbaccount.FieldExtra)
			candidate := func(window string, threshold float64) string {
				if threshold <= 0 {
					threshold = 1
				}
				key := "codex_" + window + "_used_percent"
				return jsonNumericPathExists(extra, key, ">=", math.Floor(threshold*100)) +
					" OR jsonb_typeof(" + extra + "->'" + key + "') = 'string'"
			}
			s.Where(entsql.ExprP("(" + extra + " ?| ARRAY['auto_pause_5h_threshold','auto_pause_7d_threshold'] OR " +
				extra + "->'auto_reset_credit_enabled' = 'true'::jsonb OR " +
				candidate("5h", settings.DefaultThreshold5h) + " OR " + candidate("7d", settings.DefaultThreshold7d) + ")"))
		}).Order(dbent.Asc(dbaccount.FieldID))

	const batch = 256
	var paused quotaPauseSet
	var after int64
	for {
		rows, err := q.Clone().Where(dbaccount.IDGT(after)).Select(dbaccount.FieldID, dbaccount.FieldParentAccountID, dbaccount.FieldExtra).Limit(batch).All(ctx)
		if err != nil {
			return quotaPauseSet{}, err
		}
		for _, row := range rows {
			a := domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, ParentAccountID: row.ParentAccountID, Extra: row.Extra}
			d := scheduler.EvaluateOpenAIQuotaPause(&a, settings, now)
			if d.Window == "" {
				continue
			}
			paused.ids = append(paused.ids, row.ID)
			if !d.NextChange.IsZero() && (paused.firstUntil == nil || d.NextChange.Before(*paused.firstUntil)) {
				until := d.NextChange.UTC()
				paused.firstUntil = &until
			}
		}
		if len(rows) < batch {
			return paused, nil
		}
		after = rows[len(rows)-1].ID
	}
}

// 整个 ID 集合作为一个参数传递，避免大账号池超过 PostgreSQL 参数上限。
func quotaPausedIDsPredicate(ids []int64) dbpredicate.Account {
	return func(s *entsql.Selector) {
		s.Where(entsql.P(func(b *entsql.Builder) {
			b.Ident(s.C(dbaccount.FieldID)).WriteString(" = ANY(").Arg(pgsql.Array(ids)).WriteByte(')')
		}))
	}
}
