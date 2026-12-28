package accounts

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// AccountQualityDegradedAccount is the credential-safe projection used by the
// admin degraded-account export. It intentionally contains only the local
// account ID, the provider email and the reason that made the account visible.
type AccountQualityDegradedAccount struct {
	AccountID     int64      `json:"account_id"`
	Email         string     `json:"email"`
	QualityStatus string     `json:"quality_status"`
	Reason        string     `json:"reason"`
	HTTPStatus    *int       `json:"http_status,omitempty"`
	ErrorMessage  string     `json:"error_message,omitempty"`
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
}

type AccountQualityDegradedAccountsResponse struct {
	Items []AccountQualityDegradedAccount `json:"items"`
	Total int                             `json:"total"`
}

// 旧记录包含自由文本，只接受明确的错误前缀，不能把 reasoning token 数、账号 ID
// 或响应正文中的 401 当成 HTTP 状态。
var qualityHTTP401Pattern = regexp.MustCompile(`(?i)^(?:(?:Authentication failed|Chat Completions authentication failed|Token revoked|Unauthorized)\s*\(401\)(?:\s|:|$)|(?:[A-Za-z][A-Za-z ]* )?API(?: \(/v1/chat/completions\))? returned\s+401(?:\s|:|$)|HTTP(?: status)?\s+401(?:\s|:|$)|OAuth\s+401(?:\s|:|$))`)

// ListDegradedQualityAccounts returns current OAuth quality-degraded accounts
// plus OAuth accounts whose latest recorded quality/upstream error is HTTP 401.
// API-key and service-account records are excluded even if legacy metadata
// contains a degraded marker.
func (s *AccountQualityMonitoringService) ListDegradedQualityAccounts(ctx context.Context) (*AccountQualityDegradedAccountsResponse, error) {
	if s == nil || s.accountRepo == nil {
		return nil, ErrAccountInspectionUnavailable
	}
	accounts, err := s.accountRepo.ListAllWithFilters(ctx, "", domain.AccountTypeOAuth, "", "", 0, "")
	if err != nil {
		return nil, fmt.Errorf("list degraded quality accounts: %w", err)
	}
	state, err := s.loadState(ctx)
	if err != nil {
		return nil, fmt.Errorf("load quality state for degraded accounts: %w", err)
	}
	stateByID := make(map[int64]appsettings.AccountInspectionAccountResult, len(state.Results))
	for _, result := range state.Results {
		stateByID[result.AccountID] = result
	}
	items := make([]AccountQualityDegradedAccount, 0)
	for _, account := range accounts {
		if account.Type != domain.AccountTypeOAuth || (account.Platform != domain.PlatformOpenAI && account.Platform != domain.PlatformGemini) {
			continue
		}
		qualityStatus := qualityAccountStatus(account.Extra)
		unauthorized := qualityAccount401Error(account)
		checkedAt := qualityAccountLastCheckedAt(account.Extra)
		// 运行进度可能还在等待条件写入，或来自早于账号快照的上一轮。
		if stateResult, ok := stateByID[account.ID]; ok && checkedAt == nil && stateResult.QualityCompletedAt != nil {
			checkedAt = stateResult.QualityCompletedAt
			if qualityStatus == "" {
				qualityStatus = stateResult.QualityStatus
			}
			if account.ErrorMessage == "" && !unauthorized && qualityContains401(stateResult.QualityError) {
				unauthorized = true
			}
		}
		// 完整重授权前的探针 401 只留在历史中；当前账号的新错误仍优先。
		if unauthorized && account.ErrorMessage == "" && checkedAt != nil &&
			account.GetCredentialAsInt64("_oauth_granted_at") > checkedAt.UnixMilli() {
			unauthorized = false
		}
		if qualityStatus != "degraded" && !unauthorized {
			continue
		}
		reason := "degraded"
		status := qualityStatus
		if unauthorized {
			reason = "unauthorized"
			if status == "" || status == "healthy" {
				status = "error"
			}
		}
		if status == "" {
			status = "degraded"
		}
		entry := AccountQualityDegradedAccount{AccountID: account.ID, Email: accountQualityEmail(account), QualityStatus: status, Reason: reason}
		if unauthorized {
			code := 401
			entry.HTTPStatus, entry.ErrorMessage = &code, "HTTP 401 Unauthorized"
		}
		if checkedAt == nil {
			checkedAt = stateByID[account.ID].QualityStartedAt
		}
		entry.LastCheckedAt = checkedAt
		items = append(items, entry)
	}
	return &AccountQualityDegradedAccountsResponse{Items: items, Total: len(items)}, nil
}

func qualityAccountStatus(extra map[string]any) string {
	if extra == nil {
		return ""
	}
	status, _ := extra[accountQualityStatusExtraKey].(string)
	return strings.ToLower(strings.TrimSpace(status))
}

func accountQualityEmail(account domain.Account) string {
	for _, key := range []string{"email", "email_address", "account_email"} {
		if value := strings.TrimSpace(account.GetCredential(key)); value != "" {
			return value
		}
	}
	for _, key := range []string{"user", "account", "profile"} {
		if nested, ok := account.Credentials[key].(map[string]any); ok {
			for _, emailKey := range []string{"email", "email_address"} {
				if value, ok := nested[emailKey].(string); ok && strings.TrimSpace(value) != "" {
					return strings.TrimSpace(value)
				}
			}
		}
	}
	return ""
}

func qualityAccount401Error(account domain.Account) bool {
	if message := strings.TrimSpace(account.ErrorMessage); message != "" {
		return qualityContains401(message)
	}
	// 历史按时间追加。只看最新一次错误字段，题目、答案和已恢复的旧错误都不是当前状态。
	message, _ := latestQualityEntry(account.Extra)["error"].(string)
	return qualityContains401(message)
}

func latestQualityEntry(extra map[string]any) map[string]any {
	var last map[string]any
	switch history := extra[accountQualityHistoryExtraKey].(type) {
	case []any:
		if len(history) > 0 {
			last, _ = history[len(history)-1].(map[string]any)
		}
	case []map[string]any:
		if len(history) > 0 {
			last = history[len(history)-1]
		}
	}
	return last
}

func qualityContains401(value string) bool {
	for _, stage := range strings.Split(value, "; stage2: ") {
		message := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(stage), "stage1: "), "stage2: ")
		if qualityHTTP401Pattern.MatchString(message) {
			return true
		}
	}
	return false
}

func qualityAccountLastCheckedAt(extra map[string]any) *time.Time {
	if extra == nil {
		return nil
	}
	raw, _ := extra[accountQualityLastCheckedExtraKey].(string)
	value, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if err != nil {
		return nil
	}
	value = value.UTC()
	return &value
}
