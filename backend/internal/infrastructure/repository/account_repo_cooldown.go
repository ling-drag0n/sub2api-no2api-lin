package repository

import (
	"time"

	entsql "entgo.io/ent/dialect/sql"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	dbpredicate "github.com/DR-lin-eng/sub2api-no2api/ent/predicate"
)

func schedulableRateLimitPredicate(now time.Time) dbpredicate.Account {
	return dbaccount.Or(dbaccount.RateLimitResetAtIsNil(), dbaccount.RateLimitResetAtLTE(now))
}

func tempUnschedulablePredicate() dbpredicate.Account {
	return func(s *entsql.Selector) {
		col := s.C(dbaccount.FieldTempUnschedulableUntil)
		s.Where(entsql.Or(entsql.IsNull(col), entsql.LTE(col, entsql.Expr("NOW()"))))
	}
}

// 分组容量和巡检更新使用相同的账号冷却条件。
const accountOutsideCooldownSQL = `(a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at <= NOW())
				AND (a.overload_until IS NULL OR a.overload_until <= NOW())
				AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until <= NOW())`
