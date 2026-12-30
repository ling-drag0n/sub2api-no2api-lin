package scheduler

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type imageCapabilitySnapshotStub struct {
	accounts map[int64]*domain.Account
}

func (s imageCapabilitySnapshotStub) GetAccount(_ context.Context, id int64) (*domain.Account, error) {
	return s.accounts[id], nil
}

func TestIsAccountRequestCompatibleReason_ShadowUsesImageOwnerCapability(t *testing.T) {
	parentID := int64(801)
	shadow := &domain.Account{
		ID:              802,
		ParentAccountID: &parentID,
		Platform:        domain.PlatformOpenAI,
		Type:            domain.AccountTypeOAuth,
		Status:          domain.StatusActive,
		Schedulable:     true,
		Concurrency:     1,
	}

	for _, tc := range []struct {
		name           string
		parent         *domain.Account
		wantCompatible bool
		wantReason     string
	}{
		{
			name: "public SIWC is rejected",
			parent: &domain.Account{
				ID:          parentID,
				Platform:    domain.PlatformOpenAI,
				Type:        domain.AccountTypeOAuth,
				Status:      domain.StatusActive,
				Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC},
			},
			wantCompatible: false,
			wantReason:     "image_capability_mismatch",
		},
		{
			name: "custom relay SIWC is accepted",
			parent: &domain.Account{
				ID:          parentID,
				Platform:    domain.PlatformOpenAI,
				Type:        domain.AccountTypeOAuth,
				Status:      domain.StatusActive,
				Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC},
				Extra:       map[string]any{"custom_base_url_enabled": true, "custom_base_url": "https://relay.example/v1"},
			},
			wantCompatible: true,
		},
		{
			name: "ordinary OAuth is accepted",
			parent: &domain.Account{
				ID:       parentID,
				Platform: domain.PlatformOpenAI,
				Type:     domain.AccountTypeOAuth,
				Status:   domain.StatusActive,
			},
			wantCompatible: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &DefaultOpenAIAccountScheduler{
				schedulerSnapshot: imageCapabilitySnapshotStub{
					accounts: map[int64]*domain.Account{parentID: tc.parent},
				},
			}
			compatible, reason := s.IsAccountRequestCompatibleReason(context.Background(), shadow, domain.OpenAIAccountScheduleRequest{
				RequiredImageCapability: domain.OpenAIImagesCapabilityNative,
			})
			require.Equal(t, tc.wantCompatible, compatible)
			require.Equal(t, tc.wantReason, reason)
		})
	}
}

func TestIsAccountRequestCompatibleReason_ShadowImageOwnerMissingFailsClosed(t *testing.T) {
	parentID := int64(811)
	shadow := &domain.Account{
		ID:              812,
		ParentAccountID: &parentID,
		Platform:        domain.PlatformOpenAI,
		Type:            domain.AccountTypeOAuth,
		Status:          domain.StatusActive,
		Schedulable:     true,
	}

	s := &DefaultOpenAIAccountScheduler{
		schedulerSnapshot: imageCapabilitySnapshotStub{accounts: map[int64]*domain.Account{}},
	}
	compatible, reason := s.IsAccountRequestCompatibleReason(context.Background(), shadow, domain.OpenAIAccountScheduleRequest{
		RequiredImageCapability: domain.OpenAIImagesCapabilityBasic,
	})
	require.False(t, compatible)
	require.Equal(t, "shadow_parent_unhealthy", reason)
}
