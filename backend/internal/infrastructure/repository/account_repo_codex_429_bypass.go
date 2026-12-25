package repository

import (
	"fmt"
	"time"

	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	dbpredicate "github.com/DR-lin-eng/sub2api-no2api/ent/predicate"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/codexsimulation"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
)

const codexPrewarmContinuation429TempReasonSQL = `COALESCE(a.temp_unschedulable_reason, '') ~ '"status_code"[[:space:]]*:[[:space:]]*429[[:space:]]*([,}])'`

func codexPrewarmContinuationSIWCAuthModeSQL(credentialsColumn string) string {
	return `LOWER(BTRIM(COALESCE(` + credentialsColumn + `->>'auth_mode', ''))) = 'siwc'`
}

func codexPrewarmContinuationEnabledAccountSQL() string {
	base := `(a.platform = 'openai'
		AND a.type = 'oauth'
		AND NOT (` + codexPrewarmContinuationSIWCAuthModeSQL("a.credentials") + `)`
	if codexsimulation.PrewarmContinuationEnabled() {
		return base + `)`
	}
	return base + `
		AND COALESCE(a.extra, '{}'::jsonb) @> '{"codex_prewarm_continuation_enabled":true}'::jsonb)`
}

func codexPrewarmContinuationSIWCAccountPredicate() dbpredicate.Account {
	return dbpredicate.Account(func(s *entsql.Selector) {
		credentialsColumn := s.C(dbaccount.FieldCredentials)
		s.Where(entsql.ExprP(codexPrewarmContinuationSIWCAuthModeSQL(credentialsColumn)))
	})
}

func accountSchedulableRateLimitSQL() string {
	return `(a.rate_limit_reset_at IS NULL
		OR a.rate_limit_reset_at <= NOW()
		OR ` + codexPrewarmContinuationEnabledAccountSQL() + `)`
}

func accountSchedulableTempUnschedulableSQL() string {
	return `(a.temp_unschedulable_until IS NULL
		OR a.temp_unschedulable_until <= NOW()
		OR (` + codexPrewarmContinuationEnabledAccountSQL() + `
			AND ` + codexPrewarmContinuation429TempReasonSQL + `))`
}

func codexPrewarmContinuationEnabledAccountPredicate() dbpredicate.Account {
	enabled := []dbpredicate.Account{
		dbaccount.PlatformEQ(domain.PlatformOpenAI),
		dbaccount.TypeEQ(domain.AccountTypeOAuth),
		dbaccount.Not(codexPrewarmContinuationSIWCAccountPredicate()),
	}
	if codexsimulation.PrewarmContinuationEnabled() {
		return dbaccount.And(enabled...)
	}
	enabled = append(enabled,
		dbpredicate.Account(func(s *entsql.Selector) {
			s.Where(sqljson.ValueEQ(
				dbaccount.FieldExtra,
				true,
				sqljson.Path(domain.CodexPrewarmContinuationExtraKey),
			))
		}),
	)
	return dbaccount.And(enabled...)
}

func codexPrewarmContinuationDisabledAccountPredicate() dbpredicate.Account {
	disabled := []dbpredicate.Account{
		dbaccount.PlatformNEQ(domain.PlatformOpenAI),
		dbaccount.TypeNEQ(domain.AccountTypeOAuth),
		codexPrewarmContinuationSIWCAccountPredicate(),
	}
	if codexsimulation.PrewarmContinuationEnabled() {
		return dbaccount.Or(disabled...)
	}
	disabled = append(disabled,
		dbpredicate.Account(func(s *entsql.Selector) {
			extraColumn := s.C(dbaccount.FieldExtra)
			s.Where(entsql.ExprP(fmt.Sprintf(
				`NOT (COALESCE(%s, '{}'::jsonb) @> '{"%s":true}'::jsonb)`,
				extraColumn,
				domain.CodexPrewarmContinuationExtraKey,
			)))
		}),
	)
	return dbaccount.Or(disabled...)
}

func codexPrewarmContinuation429TempReasonPredicate() dbpredicate.Account {
	return dbpredicate.Account(func(s *entsql.Selector) {
		reasonColumn := s.C(dbaccount.FieldTempUnschedulableReason)
		s.Where(entsql.ExprP(fmt.Sprintf(
			`COALESCE(%s, '') ~ '"status_code"[[:space:]]*:[[:space:]]*429[[:space:]]*([,}])'`,
			reasonColumn,
		)))
	})
}

func schedulableRateLimitPredicate(now time.Time) dbpredicate.Account {
	return dbaccount.Or(
		dbaccount.RateLimitResetAtIsNil(),
		dbaccount.RateLimitResetAtLTE(now),
		codexPrewarmContinuationEnabledAccountPredicate(),
	)
}

func schedulableTempUnschedulablePredicate() dbpredicate.Account {
	return dbaccount.Or(
		tempUnschedulablePredicate(),
		dbaccount.And(
			codexPrewarmContinuationEnabledAccountPredicate(),
			codexPrewarmContinuation429TempReasonPredicate(),
		),
	)
}

func activeHardTempUnschedulablePredicate() dbpredicate.Account {
	return dbaccount.And(
		dbaccount.TempUnschedulableUntilNotNil(),
		dbpredicate.Account(func(s *entsql.Selector) {
			column := s.C(dbaccount.FieldTempUnschedulableUntil)
			s.Where(entsql.GT(column, entsql.Expr("NOW()")))
		}),
		dbaccount.Or(
			codexPrewarmContinuationDisabledAccountPredicate(),
			dbaccount.Not(codexPrewarmContinuation429TempReasonPredicate()),
		),
	)
}
