//go:build unit

package admin

import (
	"context"
	"errors"
	"testing"
	"time"

	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type qualityImportRepo struct {
	longContextBillingRepoStub
	bindErr error
}

func (r *qualityImportRepo) BindGroups(context.Context, int64, []int64) error {
	return r.bindErr
}

type qualityImportQueue struct {
	appaccounts.QualityProbeQueue
	due []appaccounts.QualityProbeDue
	err error
}

func (q *qualityImportQueue) Schedule(_ context.Context, due []appaccounts.QualityProbeDue) error {
	q.due = append(q.due, due...)
	return q.err
}

func TestAuthorizationGuardSchedulesQualityAfterCacheSync(t *testing.T) {
	queue := &qualityImportQueue{}
	cache := &guardPrivacySchedulerCache{err: errors.New("cache unavailable")}
	guard := &AuthorizationGuardAccounts{
		admin: &adminServiceImpl{qualityQueue: queue}, tokenCache: &guardPrivacyTokenCache{}, cache: cache,
	}
	account := &domain.Account{
		ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive,
		Extra: map[string]any{"privacy_mode": domain.PrivacyModeTrainingOff},
	}
	require.Error(t, guard.AfterCommit(t.Context(), account))
	require.Empty(t, queue.due)

	cache.err = nil
	require.NoError(t, guard.AfterCommit(t.Context(), account))
	require.Len(t, queue.due, 1)
	require.Equal(t, account.ID, queue.due[0].AccountID)

	recovered := *account
	recovered.Extra = map[string]any{domain.AccountQualityLastCheckedExtraKey: time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)}
	recovered.Credentials = map[string]any{"_token_version": time.Now().UnixMilli()}
	require.NoError(t, guard.AfterCommit(t.Context(), &recovered))
	require.Len(t, queue.due, 2, "旧号换授权后也要入队")
	require.False(t, recovered.Schedulable, "排期本身不解除暂停")

	unresolved := recovered
	unresolved.Status = domain.StatusError
	require.NoError(t, guard.AfterCommit(t.Context(), &unresolved))
	require.Len(t, queue.due, 2, "未恢复的异常账号不入队")
}

func TestCreateAccountSchedulesQualityProbeOnlyAfterBinding(t *testing.T) {
	input := &CreateAccountInput{
		Name: "test", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "fixture"}, GroupIDs: []int64{7}, SkipMixedChannelCheck: true,
	}
	repo := &qualityImportRepo{bindErr: errors.New("bind failed")}
	queue := &qualityImportQueue{}
	svc := &adminServiceImpl{accountRepo: repo, qualityQueue: queue}
	_, err := svc.CreateAccount(t.Context(), input)
	require.ErrorIs(t, err, repo.bindErr)
	require.Empty(t, queue.due)

	repo.bindErr = nil
	queue.err = errors.New("queue unavailable")
	start := time.Now()
	account, err := svc.CreateAccount(t.Context(), input)
	require.NoError(t, err, "入队失败不能把已创建的账号报告为导入失败")
	require.Len(t, queue.due, 1)
	require.Equal(t, account.ID, queue.due[0].AccountID)
	require.WithinRange(t, queue.due[0].DueAt, start, time.Now())

	_, err = svc.UpdateAccount(t.Context(), account.ID, &UpdateAccountInput{Name: "updated"})
	require.NoError(t, err)
	require.Len(t, queue.due, 1, "更新已有账号不触发首测")
}
