//go:build integration

package repository

import (
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
)

func (s *UsageLogRepoSuite) TestGetAccountHourlyUsageStatsBatchInspectionHealth() {
	fixtureID := uuid.NewString()
	user := mustCreateUser(s.T(), s.client, &service.User{
		Email: fmt.Sprintf("inspection-health-%s@example.com", fixtureID),
	})
	apiKey := mustCreateApiKey(s.T(), s.client, &service.APIKey{
		UserID: user.ID,
		Key:    "sk-inspection-health-" + fixtureID,
		Name:   "inspection-health",
	})

	now := time.Now().UTC().Truncate(time.Millisecond)
	resumedAt := now.Add(-10 * time.Minute)
	mainAccount := mustCreateAccount(s.T(), s.client, &service.Account{
		Name:     "inspection-health-main-" + fixtureID,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Extra: map[string]any{
			"account_inspection_resumed_at": resumedAt.UnixMilli(),
		},
	})
	dirtyAccount := mustCreateAccount(s.T(), s.client, &service.Account{
		Name:     "inspection-health-dirty-" + fixtureID,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Extra: map[string]any{
			"account_inspection_resumed_at": "123456",
		},
	})

	insertUsage := func(account *service.Account, createdAt time.Time, firstTokenMs int) {
		firstToken := firstTokenMs
		_, err := s.repo.Create(s.ctx, &service.UsageLog{
			UserID:       user.ID,
			APIKeyID:     apiKey.ID,
			AccountID:    account.ID,
			RequestID:    uuid.NewString(),
			Model:        "gpt-health",
			InputTokens:  1,
			OutputTokens: 1,
			TotalCost:    0.1,
			ActualCost:   0.1,
			FirstTokenMs: &firstToken,
			CreatedAt:    createdAt,
		})
		s.Require().NoError(err)
	}

	insertError := func(accountID int64, createdAt time.Time, statusCode, upstreamStatusCode any, errorType, owner, source string, businessLimited bool) {
		_, err := s.repo.sql.ExecContext(s.ctx, `
			INSERT INTO ops_error_logs (
				account_id, error_phase, error_type, severity, status_code,
				is_business_limited, is_count_tokens, error_owner, error_source,
				upstream_status_code, resolved, created_at
			) VALUES ($1, 'upstream', $2, 'P2', $3, $4, FALSE, $5, $6, $7, FALSE, $8)
		`, accountID, errorType, statusCode, businessLimited, owner, source, upstreamStatusCode, createdAt)
		s.Require().NoError(err)
	}

	old := resumedAt.Add(-time.Minute)
	after := resumedAt.Add(time.Minute)
	insertUsage(mainAccount, old, 100)
	insertUsage(mainAccount, after, 200)
	insertUsage(dirtyAccount, after, 300)

	// The pre-resume provider failure is excluded from Health, while the later
	// provider 503 and 401 are real account failures and are included.
	insertError(mainAccount.ID, old, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "upstream_error", "provider", "upstream_http", false)
	insertError(mainAccount.ID, after, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "upstream_error", "provider", "upstream_http", false)
	insertError(mainAccount.ID, after, http.StatusUnauthorized, http.StatusUnauthorized, "authentication_error", "provider", "upstream_http", false)

	// Rate limits, client-owned 400s, business-limited rows, recovered 200s,
	// and explicit request/model incompatibilities are excluded.
	insertError(mainAccount.ID, after, http.StatusTooManyRequests, http.StatusTooManyRequests, "rate_limit_error", "provider", "upstream_http", false)
	insertError(mainAccount.ID, after, 529, 529, "overloaded_error", "provider", "upstream_http", false)
	insertError(mainAccount.ID, after, http.StatusBadRequest, http.StatusBadRequest, "invalid_request_error", "client", "client_request", false)
	insertError(mainAccount.ID, after, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "upstream_error", "provider", "upstream_http", true)
	insertError(mainAccount.ID, after, http.StatusOK, http.StatusServiceUnavailable, "upstream_error", "provider", "upstream_http", false)
	insertError(mainAccount.ID, after, http.StatusBadRequest, http.StatusBadRequest, "invalid_request_error", "provider", "upstream_http", false)
	insertError(mainAccount.ID, after, http.StatusNotFound, http.StatusNotFound, "not_found_error", "provider", "upstream_http", false)

	insertUsage(dirtyAccount, old, 400)
	insertError(dirtyAccount.ID, after, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "upstream_error", "provider", "upstream_http", false)

	start := now.Add(-20 * time.Minute)
	end := now.Add(5 * time.Minute)
	stats, err := s.repo.GetAccountHourlyUsageStatsBatch(s.ctx, []int64{mainAccount.ID, dirtyAccount.ID}, start, end)
	s.Require().NoError(err)

	main := stats[mainAccount.ID]
	s.Require().NotNil(main)
	s.Require().Equal(int64(2), main.SuccessfulRequests, "raw metrics retain both usage rows")
	s.Require().Equal(int64(11), main.TotalRequests, "raw metrics retain their existing error semantics")
	s.Require().NotNil(main.Health)
	s.Require().Equal(int64(1), main.Health.SuccessfulRequests, "Health uses the resumed-at boundary")
	s.Require().Equal(int64(2), main.Health.FailedRequests, "only provider 503/401 failures count")
	s.Require().Equal(int64(3), main.Health.TotalRequests())
	s.Require().InDelta(1.0/3.0, main.Health.SuccessRate(), 1e-9)
	s.Require().NotNil(main.Health.AvgFirstTokenMs)
	s.Require().InDelta(200, *main.Health.AvgFirstTokenMs, 1e-9)

	dirty := stats[dirtyAccount.ID]
	s.Require().NotNil(dirty)
	s.Require().NotNil(dirty.Health)
	s.Require().Equal(int64(2), dirty.Health.SuccessfulRequests, "non-numeric JSON values do not move the boundary")
	s.Require().Equal(int64(1), dirty.Health.FailedRequests)
	s.Require().Equal(int64(3), dirty.Health.TotalRequests())
	s.Require().NotNil(dirty.Health.AvgFirstTokenMs)
	s.Require().InDelta(350, *dirty.Health.AvgFirstTokenMs, 1e-9)

}
