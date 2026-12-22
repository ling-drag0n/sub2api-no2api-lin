package repository

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	dbpredicate "github.com/DR-lin-eng/sub2api-no2api/ent/predicate"
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"

	entsql "entgo.io/ent/dialect/sql"
)

// 同一窗只能有一个判断结果。NULL 表示没有观测，过期值是 false 而不是仍然满额。
func oauthQuotaPredicate(available bool) dbpredicate.Account {
	return dbpredicate.Account(func(s *entsql.Selector) {
		extra := s.C(dbaccount.FieldExtra)
		five, week := codexWindowState(s, "5h"), codexWindowState(s, "7d")
		sessionEnd := s.C(dbaccount.FieldSessionWindowEnd)
		exhausted := []string{
			"COALESCE(" + five + ", false)", "COALESCE(" + week + ", false)",
			jsonQuotaWindowPredicate(extra, "session_window_utilization", 1, "("+sessionEnd+" IS NULL OR "+sessionEnd+" > NOW())"),
			jsonQuotaWindowPredicate(extra, "passive_usage_7d_utilization", 1, jsonFutureUnixPredicate(extra, "passive_usage_7d_reset")),
			jsonQuotaWindowPredicate(extra, "passive_usage_7d_oi_utilization", 1, jsonFutureUnixPredicate(extra, "passive_usage_7d_oi_reset")),
			jsonQuotaWindowPredicate(extra, "grok_billing_snapshot.usage_percent", 100, grokBillingWindowActivePredicate(extra)),
			jsonQuotaWindowPredicate(extra, "grok_billing_snapshot.used_percent", 100, grokBillingWindowActivePredicate(extra)),
		}
		match := "(" + strings.Join(exhausted, " OR ") + ")"
		if available {
			known := []string{five + " IS NOT NULL", week + " IS NOT NULL"}
			for _, key := range []string{"session_window_utilization", "passive_usage_7d_utilization", "passive_usage_7d_oi_utilization", "grok_billing_snapshot.usage_percent", "grok_billing_snapshot.used_percent"} {
				known = append(known, jsonNumericPathExists(extra, key, ">=", 0))
			}
			match = "((" + strings.Join(known, " OR ") + ") AND NOT " + match + ")"
		}
		s.Where(entsql.ExprP(match))
	})
}

func openAIQuotaWithResetPredicate() dbpredicate.Account {
	return dbpredicate.Account(func(s *entsql.Selector) {
		extra := s.C(dbaccount.FieldExtra)
		s.Where(entsql.ExprP(jsonResetCreditAvailablePredicate(extra)))
	})
}

func openAIQuotaWindowExhaustedPredicate(window string) dbpredicate.Account {
	return dbpredicate.Account(func(s *entsql.Selector) {
		s.Where(entsql.ExprP(codexWindowState(s, window)))
	})
}

// 新写入的规范字段已经按窗择新。无规范值的历史账号才读取所属桶或原始响应头，
// 不能把母账号的 Spark、代码审查等辅助额度当作主额度。
func codexWindowState(s *entsql.Selector, window string) string {
	extra := s.C(dbaccount.FieldExtra)
	parent := s.C(dbaccount.FieldParentAccountID)
	minMinutes, maxMinutes, fallback := 240, 360, "secondary"
	if window == "7d" {
		minMinutes, maxMinutes, fallback = 10000, 10160, "primary"
	}
	// SQL 的 CASE 短路：常规账号不需要展开完整快照。
	key := "codex_" + window
	known := jsonNumericPathExists(extra, key+"_used_percent", ">=", 0)
	full := jsonQuotaWindowPredicate(extra, key+"_used_percent", 100, jsonQuotaWindowActivePredicate(extra, key+"_reset_at", key+"_reset_after_seconds"))
	legacy := []string{}
	for _, alias := range []string{"primary", "secondary"} {
		prefix := "codex_" + alias
		duration := jsonPathExists(extra, fmt.Sprintf("$.%s_window_minutes ? (@ >= %d && @ <= %d)", prefix, minMinutes, maxMinutes))
		if alias == fallback {
			duration = "(" + duration + " OR NOT " + jsonPathExists(extra, "$."+prefix+"_window_minutes") + ")"
		}
		legacy = append(legacy, "WHEN "+duration+" AND "+jsonNumericPathExists(extra, prefix+"_used_percent", ">=", 0)+" THEN "+
			jsonQuotaWindowPredicate(extra, prefix+"_used_percent", 100, jsonQuotaWindowActivePredicate(extra, prefix+"_reset_at", prefix+"_reset_after_seconds")))
	}
	snapshot := codexSnapshotWindowState(extra, parent, minMinutes, maxMinutes)
	return "(CASE WHEN " + known + " THEN " + full + " ELSE COALESCE(" + snapshot + ", (CASE " + strings.Join(legacy, " ") + " END)) END)"
}

func codexSnapshotWindowState(extra, parent string, minMinutes, maxMinutes int) string {
	return fmt.Sprintf(`(WITH source AS (
		SELECT %[1]s->'codex_rate_limit_snapshot' AS snap,
		       %[1]s #> '{codex_rate_limit_snapshot,rate_limits_by_limit_id}' AS limits
	), main AS (
		SELECT CASE WHEN %[2]s IS NOT NULL THEN COALESCE(
			jsonb_path_query_first(snap, '$.additional_rate_limits[*] ? (@.metered_feature == "codex_bengalfox").rate_limit'),
			limits->'codex_bengalfox')
			WHEN limits ? 'codex' THEN limits->'codex'
			WHEN limits IS NULL OR limits = '{}'::jsonb OR snap #>> '{rate_limit,limit_id}' = 'codex' THEN snap->'rate_limit'
		END AS b FROM source
	), sample AS (
		SELECT jsonb_path_query_first(jsonb_build_array(b->'primary', b->'secondary', b->'primary_window', b->'secondary_window', b),
			'$[*] ? (@.used_percent >= 0 && ((@.window_duration_mins >= %[3]d && @.window_duration_mins <= %[4]d)
			|| (@.limit_window_seconds >= %[5]d && @.limit_window_seconds <= %[6]d)))') AS w FROM main
	)
	SELECT w->'used_percent' >= '100'::jsonb AND
		COALESCE(COALESCE(w->'resets_at', w->'reset_at') > to_jsonb(EXTRACT(EPOCH FROM NOW())), true)
	FROM sample)`, extra, parent, minMinutes, maxMinutes, minMinutes*60, maxMinutes*60)
}

func jsonPathExists(extra, path string) string {
	return "jsonb_path_exists(" + extra + ", '" + path + "')"
}

func jsonNumericPathExists(extra, path, operator string, threshold float64) string {
	thresholdText := strconv.FormatFloat(threshold, 'f', -1, 64)
	return jsonPathExists(extra, "$."+path+" ? (@ "+operator+" "+thresholdText+")")
}

func jsonQuotaWindowPredicate(extra, key string, threshold float64, activePredicate string) string {
	return "(" + jsonNumericPathExists(extra, key, ">=", threshold) + " AND " + activePredicate + ")"
}

func jsonQuotaWindowActivePredicate(extra, resetAtKey, resetAfterKey string) string {
	prefix := strings.TrimSuffix(resetAtKey, "_reset_at")
	observed := "COALESCE(" + extra + "->>'" + prefix + "_observed_at', CASE WHEN NOT " + extra +
		" ?| ARRAY['codex_5h_observed_at','codex_7d_observed_at'] THEN " + extra + "->>'codex_usage_updated_at' END)"
	reset := codexTimestampSQL(extra + "->>'" + resetAtKey + "'")
	relative := "CASE WHEN jsonb_typeof(" + extra + "->'" + resetAfterKey + "') = 'number' THEN " +
		codexTimestampSQL(observed) + " + (" + extra + "->>'" + resetAfterKey + "')::double precision * INTERVAL '1 second' END"
	return "COALESCE(" + reset + " > NOW(), " + relative + " > NOW(), true)"
}

func jsonResetCreditAvailablePredicate(extra string) string {
	positiveCount := "(" +
		jsonNumericPathExists(extra, "codex_reset_credit_snapshot.available_count", ">", 0) + " OR " +
		jsonNumericPathExists(extra, "codex_reset_credit_snapshot.availableCount", ">", 0) + ")"
	credits := extra + " #> '{codex_reset_credit_snapshot,credits}'"
	expiresAt := "COALESCE(credit #>> '{expires_at}', credit #>> '{expiresAt}')"
	return "(" + positiveCount + " AND EXISTS (SELECT 1 FROM jsonb_array_elements(" +
		"CASE WHEN jsonb_typeof(" + credits + ") = 'array' THEN " + credits + " ELSE '[]'::jsonb END" +
		") AS credit WHERE " + expiresAt + " <> '' AND CASE WHEN " + expiresAt +
		" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T' THEN (" + expiresAt + ")::timestamptz > NOW() ELSE TRUE END))"
}

func grokBillingWindowActivePredicate(extra string) string {
	return "(" +
		jsonFutureTimestampPredicatePath(extra, "grok_billing_snapshot,period_end") +
		" AND " +
		jsonFutureTimestampPredicatePath(extra, "grok_billing_snapshot,billing_period_end") +
		")"
}

func jsonFutureTimestampPredicatePath(extra, path string) string {
	jsonValue := extra + " #> '{" + path + "}'"
	textValue := extra + " #>> '{" + path + "}'"
	return "(CASE WHEN jsonb_typeof(" + jsonValue + ") = 'string' AND " + textValue + " ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T' THEN (" + textValue + ")::timestamptz > NOW() ELSE TRUE END)"
}

func jsonFutureUnixPredicate(extra, key string) string {
	jsonValue := extra + " #> '{" + key + "}'"
	textValue := extra + " #>> '{" + key + "}'"
	return "(CASE WHEN jsonb_typeof(" + jsonValue + ") = 'number' AND " + textValue + " ~ '^[0-9]+(\\.[0-9]+)?$' THEN (" + textValue + ")::numeric > EXTRACT(EPOCH FROM NOW()) ELSE TRUE END)"
}

func applyOAuthQuotaFilter(q *dbent.AccountQuery, filter string) (*dbent.AccountQuery, error) {
	normalized, err := appaccounts.NormalizeAccountOAuthQuotaFilter(filter)
	if err != nil {
		return nil, err
	}
	filter = normalized
	switch filter {
	case "":
		return q, nil
	case appaccounts.AccountOAuthQuotaFilterExhausted:
		// The filter is specifically for OAuth accounts. Combining it with an
		// explicit non-OAuth type in the UI correctly yields an empty result.
		return q.Where(
			dbaccount.TypeEQ(domain.AccountTypeOAuth),
			oauthQuotaPredicate(false),
		), nil
	case appaccounts.AccountOAuthQuotaFilterHasQuota:
		return q.Where(
			dbaccount.TypeEQ(domain.AccountTypeOAuth),
			oauthQuotaPredicate(true),
		), nil
	case appaccounts.AccountOAuthQuotaFilterWithReset:
		return q.Where(
			dbaccount.PlatformEQ(domain.PlatformOpenAI),
			dbaccount.TypeEQ(domain.AccountTypeOAuth),
			openAIQuotaWithResetPredicate(),
		), nil
	case appaccounts.AccountOAuthQuotaFilter5hExhausted:
		return q.Where(
			dbaccount.PlatformEQ(domain.PlatformOpenAI),
			dbaccount.TypeEQ(domain.AccountTypeOAuth),
			openAIQuotaWindowExhaustedPredicate("5h"),
		), nil
	case appaccounts.AccountOAuthQuotaFilter7dExhausted:
		return q.Where(
			dbaccount.PlatformEQ(domain.PlatformOpenAI),
			dbaccount.TypeEQ(domain.AccountTypeOAuth),
			openAIQuotaWindowExhaustedPredicate("7d"),
		), nil
	default:
		return nil, errors.New("invalid OAuth quota filter")
	}
}
