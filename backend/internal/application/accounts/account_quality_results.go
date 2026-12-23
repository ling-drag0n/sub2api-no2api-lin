package accounts

import (
	"cmp"
	"sort"
	"strconv"
	"strings"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
)

func filterQualityResults(results []appsettings.AccountInspectionAccountResult, filter AccountInspectionListFilter) []appsettings.AccountInspectionAccountResult {
	search := strings.ToLower(strings.TrimSpace(filter.Search))
	var exactID int64
	idText, byID := strings.CutPrefix(search, "#")
	if byID {
		var err error
		exactID, err = strconv.ParseInt(strings.TrimSpace(idText), 10, 64)
		if err != nil {
			return nil
		}
	}
	status := strings.ToLower(strings.TrimSpace(filter.Status))
	answer := strings.ToLower(strings.TrimSpace(filter.Answer))
	action := strings.ToLower(strings.TrimSpace(filter.Action))
	out := make([]appsettings.AccountInspectionAccountResult, 0, len(results))
	for _, result := range results {
		if filter.Type != "" && !strings.EqualFold(filter.Type, "all") && !strings.EqualFold(result.Type, filter.Type) {
			continue
		}
		if status != "" && status != "all" && !strings.EqualFold(result.QualityStatus, status) {
			continue
		}
		if answer != "" && answer != "all" && !strings.EqualFold(result.QualityAnswerOutcome, answer) {
			continue
		}
		if action != "" && action != "all" && !qualityActionMatches(result.QualityAction, action) {
			continue
		}
		if byID {
			if result.AccountID != exactID {
				continue
			}
		} else if search != "" && !strings.Contains(strings.ToLower(result.Name), search) &&
			!strings.Contains(strconv.FormatInt(result.AccountID, 10), search) {
			continue
		}
		out = append(out, result)
	}
	sortQualityResults(out, filter.SortBy, filter.SortOrder)
	return out
}

func qualityActionMatches(value, filter string) bool {
	if filter == "none" {
		return strings.TrimSpace(value) == "" || strings.EqualFold(value, "none")
	}
	return strings.EqualFold(value, filter)
}

func sortQualityResults(results []appsettings.AccountInspectionAccountResult, field, order string) {
	if field == "" {
		return
	}
	desc := strings.EqualFold(order, "desc")
	sort.Slice(results, func(i, j int) bool {
		a, b := &results[i], &results[j]
		var diff int
		switch field {
		case "name":
			diff = cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		case "account_id":
			diff = cmp.Compare(a.AccountID, b.AccountID)
		case "quality_status":
			diff = cmp.Compare(a.QualityStatus, b.QualityStatus)
		case "quality_answer_outcome":
			if (a.QualityAnswerOutcome == "") != (b.QualityAnswerOutcome == "") {
				return a.QualityAnswerOutcome != ""
			}
			diff = cmp.Compare(a.QualityAnswerOutcome, b.QualityAnswerOutcome)
		case "quality_action":
			diff = cmp.Compare(cmp.Or(a.QualityAction, "none"), cmp.Or(b.QualityAction, "none"))
		case "quality_reasoning_tokens":
			left, right := a.QualityReasoningTokens, b.QualityReasoningTokens
			if left != nil && right != nil {
				diff = cmp.Compare(*left, *right)
			} else if left != right {
				return left != nil
			}
		case "quality_latency_ms":
			// 0 在响应中会被省略，运行中的阶段耗时也不是最终值。
			left := a.QualityLatencyMs > 0 && a.QualityStatus != "running"
			right := b.QualityLatencyMs > 0 && b.QualityStatus != "running"
			if left != right {
				return left
			}
			if left {
				diff = cmp.Compare(a.QualityLatencyMs, b.QualityLatencyMs)
			}
		default:
			return false
		}
		if diff == 0 {
			return a.AccountID < b.AccountID
		}
		if desc {
			return diff > 0
		}
		return diff < 0
	})
}
