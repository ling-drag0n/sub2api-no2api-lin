//go:build unit

package scheduler

import (
	"context"
	"net/http"
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

// 记录额度写入，验证影子账号会跳过母账号的全局响应头。
type updateExtraSpyRepo struct {
	*testutil.SparkShadowRepoStub
	updateExtraCalled bool
}

func (r *updateExtraSpyRepo) SaveOpenAIUsageSnapshot(ctx context.Context, target gatewayprotocol.OpenAIUsageSnapshotTarget, updates map[string]any) (bool, error) {
	return true, r.UpdateExtra(ctx, target.AccountID, updates)
}

func (r *updateExtraSpyRepo) UpdateExtra(_ context.Context, _ int64, _ map[string]any) error {
	r.updateExtraCalled = true
	return nil
}

// TestPersistOpenAICodexSnapshot_SkipsShadow 验证外审第7轮 P1:影子 codex_* 仅由 QueryUsage
// (/wham/usage bengalfox)更新,不能被 429 路径的 x-codex-* 全局头快照污染。
func TestPersistOpenAICodexSnapshot_SkipsShadow(t *testing.T) {
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "50")
	parentID := int64(1)

	t.Run("shadow_skipped", func(t *testing.T) {
		spy := &updateExtraSpyRepo{SparkShadowRepoStub: testutil.NewSparkShadowRepoStub()}
		s := &RateLimitService{accountRepo: spy}
		shadow := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, ParentAccountID: &parentID}
		s.PersistOpenAICodexSnapshot(context.Background(), shadow, headers)
		require.False(t, spy.updateExtraCalled, "影子不应写 codex_* 头快照")
	})

	t.Run("normal_account_writes", func(t *testing.T) {
		spy := &updateExtraSpyRepo{SparkShadowRepoStub: testutil.NewSparkShadowRepoStub()}
		s := &RateLimitService{accountRepo: spy}
		normal := &domain.Account{ID: 9, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
		s.PersistOpenAICodexSnapshot(context.Background(), normal, headers)
		require.True(t, spy.updateExtraCalled, "普通账号应写 codex_* 头快照(反向对照)")
	})
}
