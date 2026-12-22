//go:build unit

package gateway

import (
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestOpenAIRefreshRuntimeBlockRespectsNewerState(t *testing.T) {
	account := &domain.Account{ID: 22, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
	const reason = "token_refresh_non_retryable"
	t.Run("unchanged", func(t *testing.T) {
		s := &OpenAIGatewayService{}
		block := s.PrepareOpenAIRefreshBlock(account, time.Time{}, reason)
		require.False(t, s.IsOpenAIAccountRuntimeBlocked(account))
		block()
		require.True(t, s.IsOpenAIAccountRuntimeBlocked(account))
		got, _ := s.openaiAccountRuntimeBlockReason.Load(account.ID)
		require.Equal(t, reason, got)
	})
	for _, tc := range []struct {
		name   string
		change func(*OpenAIGatewayService, int64)
	}{
		{"reauthorized", (*OpenAIGatewayService).ClearAccountSchedulingBlock},
		{"deleted", (*OpenAIGatewayService).DeleteAccountRuntimeState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &OpenAIGatewayService{}
			block := s.PrepareOpenAIRefreshBlock(account, time.Time{}, reason)
			tc.change(s, account.ID)
			block()
			require.False(t, s.IsOpenAIAccountRuntimeBlocked(account))
		})
	}
	t.Run("different account is independent", func(t *testing.T) {
		s := &OpenAIGatewayService{}
		block := s.PrepareOpenAIRefreshBlock(account, time.Time{}, reason)
		s.ClearAccountSchedulingBlock(account.ID + 1)
		block()
		require.True(t, s.IsOpenAIAccountRuntimeBlocked(account))
	})
	t.Run("later block keeps its reason and duration", func(t *testing.T) {
		s := &OpenAIGatewayService{}
		block := s.PrepareOpenAIRefreshBlock(account, time.Time{}, reason)
		until := time.Now().Add(20 * time.Second)
		s.BlockAccountScheduling(account, until, "429")
		block()
		got, _ := s.openaiAccountRuntimeBlockReason.Load(account.ID)
		require.Equal(t, "429", got)
		end, _ := s.openaiAccountRuntimeBlockUntil.Load(account.ID)
		require.Equal(t, until, end)
	})
	t.Run("cooldown uses persisted deadline", func(t *testing.T) {
		s := &OpenAIGatewayService{}
		until := time.Now().Add(10 * time.Minute)
		block := s.PrepareOpenAIRefreshBlock(account, until, "token_refresh_retry_exhausted")
		block()
		end, _ := s.openaiAccountRuntimeBlockUntil.Load(account.ID)
		require.Equal(t, until, end)
		_, temporary := s.openaiAccountRuntimeTempUnsched.Load(account.ID)
		require.True(t, temporary)
	})
	t.Run("expired cooldown does not create a fresh bridge", func(t *testing.T) {
		s := &OpenAIGatewayService{}
		block := s.PrepareOpenAIRefreshBlock(account, time.Now().Add(-time.Second), "token_refresh_retry_exhausted")
		block()
		require.False(t, s.IsOpenAIAccountRuntimeBlocked(account))
	})
}
