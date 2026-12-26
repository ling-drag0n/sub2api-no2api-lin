package openai

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

// ApplySIWCReauthorization commits against the grant version captured when
// this authorization started. A late browser response cannot replace a newer
// refresh or authorization, even if both belong to the same SIWC principal.
func (s *OpenAIOAuthService) ApplySIWCReauthorization(ctx context.Context, account *domain.Account, grant map[string]any, expectedVersion int64) (*domain.Account, error) {
	if account == nil || !account.IsOpenAISIWC() || account.IsCredentialShadow() || expectedVersion < 0 {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_ACCOUNT_INVALID", "SIWC reauthorization requires an existing SIWC account")
	}
	candidate := &domain.Account{Credentials: grant}
	if candidate.GetCredential("auth_mode") != domain.OpenAIAuthModeSIWC ||
		candidate.GetCredential("access_token") == "" || candidate.GetCredential("refresh_token") == "" || candidate.GetCredential("id_token") == "" {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_GRANT_INVALID", "SIWC reauthorization requires a complete grant")
	}
	for _, key := range []string{"client_id", "siwc_subject", "siwc_host_id"} {
		if account.GetCredential(key) == "" || candidate.GetCredential(key) != account.GetCredential(key) {
			return nil, infraerrors.BadRequest("OPENAI_SIWC_IDENTITY_INVALID", "SIWC reauthorization does not match the selected registration")
		}
	}
	if !slices.Contains(strings.Fields(candidate.GetCredential("scope")), sharedopenai.SIWCDirectTokenScope) {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_PERMISSION_REQUIRED", "SIWC grant does not enable ChatGPT plan usage")
	}
	if candidate.GetCredential("access_token") == account.GetCredential("access_token") &&
		candidate.GetCredential("refresh_token") == account.GetCredential("refresh_token") {
		return account, nil // Idempotent retry after a successful response was lost.
	}
	if account.GetCredentialAsInt64("_token_version") != expectedVersion {
		return nil, siwcReauthorizationChanged()
	}
	if expires := candidate.GetCredentialAsTime("expires_at"); expires == nil || !expires.After(time.Now()) {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_GRANT_INVALID", "SIWC reauthorization grant has expired")
	}
	writer, ok := s.siwcAccounts.(ports.OpenAIOAuthRefreshSuccessRepository)
	if !ok {
		return nil, siwcRefreshError("OPENAI_SIWC_STORAGE_UNAVAILABLE", "SIWC credential CAS is unavailable")
	}
	credentials := domain.MergeSIWCGrantCredentials(account.Credentials, grant)
	if _, err := account.StampOAuthGrant(credentials, time.Now()); err != nil {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_GRANT_INVALID", "SIWC grant version is invalid")
	}
	applied, err := writer.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, account.ID, account.Credentials, account.ProxyID, credentials)
	if err != nil {
		return nil, err
	}
	if !applied {
		return nil, siwcReauthorizationChanged()
	}
	return s.siwcAccounts.GetByID(ctx, account.ID)
}

func siwcReauthorizationChanged() error {
	return infraerrors.New(http.StatusConflict, "OPENAI_SIWC_ACCOUNT_CHANGED", "SIWC grant changed after authorization started; keep the newer credentials")
}
