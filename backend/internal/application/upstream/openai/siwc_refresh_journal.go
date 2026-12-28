package openai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/maputil"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

const siwcRefreshJournalKey = "_siwc_refresh"

type siwcRefreshJournal struct {
	OperationID string `json:"operation_id"`
	Fingerprint string `json:"fingerprint"`
	State       string `json:"state"`
	Receipt     string `json:"receipt,omitempty"`
	ErrorCode   string `json:"error_code,omitempty"`
}

type siwcRefreshReceipt struct {
	AccountID   int64                       `json:"account_id"`
	OperationID string                      `json:"operation_id"`
	Fingerprint string                      `json:"fingerprint"`
	ReceivedAt  time.Time                   `json:"received_at"`
	Token       *sharedopenai.TokenResponse `json:"token"`
}

// siwcRefreshWithJournal owns the irreversible rotation and its persistence.
// The journal lives in the existing credential document: full-document CAS is
// the owner fence, and the encrypted receipt is saved before identity checking.
func (s *OpenAIOAuthService) siwcRefreshWithJournal(ctx context.Context, account *domain.Account, proxyURL string) (*domain.OpenAITokenInfo, error) {
	if account == nil || account.ID <= 0 || s.siwcAccounts == nil || s.siwcSecrets == nil {
		return nil, siwcRefreshError("OPENAI_SIWC_STORAGE_UNAVAILABLE", "SIWC durable refresh storage is unavailable")
	}
	writer, ok := s.siwcAccounts.(ports.OpenAIOAuthRefreshSuccessRepository)
	if !ok {
		return nil, siwcRefreshError("OPENAI_SIWC_STORAGE_UNAVAILABLE", "SIWC credential CAS is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	current, err := s.siwcAccounts.GetByID(ctx, account.ID)
	if err != nil || current == nil || !current.IsOpenAISIWC() || current.IsCredentialShadow() {
		return nil, siwcRefreshError("OPENAI_SIWC_ACCOUNT_CHANGED", "SIWC account state changed")
	}
	if current.GetCredential("client_id") != account.GetCredential("client_id") ||
		current.GetCredential("refresh_token") != account.GetCredential("refresh_token") ||
		current.GetCredential("siwc_subject") != account.GetCredential("siwc_subject") ||
		current.GetCredential("siwc_host_id") != account.GetCredential("siwc_host_id") ||
		(current.ProxyID == nil) != (account.ProxyID == nil) ||
		current.ProxyID != nil && account.ProxyID != nil && *current.ProxyID != *account.ProxyID {
		return nil, siwcRefreshError("OPENAI_SIWC_ACCOUNT_CHANGED", "SIWC grant was replaced")
	}
	*account = *domain.SnapshotOAuthRefreshAccount(current)
	if !sharedopenai.IsSIWCIssuedClientID(current.GetCredential("client_id")) || current.GetCredential("refresh_token") == "" || current.GetCredential("siwc_subject") == "" {
		return nil, siwcRefreshError("OPENAI_SIWC_IDENTITY_INVALID", "SIWC stored grant requires a verified subject and issued client")
	}
	if s.siwcIdentityVerifier == nil {
		return nil, siwcRefreshError("OPENAI_SIWC_IDENTITY_UNAVAILABLE", "SIWC identity verifier is unavailable")
	}
	journal, err := readSIWCRefreshJournal(current)
	if err != nil {
		return nil, err
	}
	fingerprint := siwcGrantFingerprint(current)
	if journal != nil {
		if journal.Fingerprint != fingerprint {
			return nil, siwcRefreshError("OPENAI_SIWC_ACCOUNT_CHANGED", "SIWC refresh journal belongs to another grant")
		}
		if journal.Receipt == "" {
			return nil, siwcPendingRefreshError(journal)
		}
		return s.recoverSIWCRefresh(ctx, account, current, journal, writer)
	}
	if earliest := siwcRefreshNotBefore(current); earliest != nil && time.Now().Before(*earliest) {
		return nil, infraerrors.New(http.StatusTooManyRequests, "OPENAI_SIWC_REFRESH_TOO_EARLY", "SIWC refresh is not yet permitted")
	}
	client, ok := s.oauthClient.(ports.OpenAISIWCOAuthClient)
	if !ok {
		return nil, siwcRefreshError("OPENAI_SIWC_UNAVAILABLE", "SIWC OAuth is unavailable")
	}
	op, err := sharedopenai.GenerateUUID()
	if err != nil {
		return nil, siwcRefreshError("OPENAI_SIWC_STORAGE_UNAVAILABLE", "SIWC operation identity is unavailable")
	}
	journal = &siwcRefreshJournal{OperationID: op, Fingerprint: fingerprint, State: "intent"}
	claimed := domain.SnapshotOAuthRefreshAccount(current)
	claimed.Credentials = maputil.ShallowCopyMap(current.Credentials)
	claimed.Credentials[siwcRefreshJournalKey] = *journal
	applied, err := writer.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, current.ID, current.Credentials, current.ProxyID, claimed.Credentials)
	if err != nil || !applied {
		return nil, siwcRefreshError("OPENAI_SIWC_REFRESH_BUSY", "SIWC refresh was claimed or account state changed")
	}
	*account = *domain.SnapshotOAuthRefreshAccount(claimed)
	// Cancellation here proves that this caller has not sent the POST. Only in
	// this pre-send branch can the original refresh token be made retryable.
	if err := ctx.Err(); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		applied, restored, rollbackErr := s.rollbackSIWCRefreshIntent(cleanup, current.ID, op, fingerprint, writer)
		if restored != nil {
			*account = *domain.SnapshotOAuthRefreshAccount(restored)
		}
		if rollbackErr != nil || !applied {
			return nil, siwcRefreshError("OPENAI_SIWC_REFRESH_PERSIST_PENDING", "SIWC refresh intent rollback is not confirmed")
		}
		return nil, err
	}
	token, refreshErr := client.RefreshSIWCToken(ctx, current.GetCredential("refresh_token"), proxyURL, current.GetCredential("client_id"))
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if refreshErr != nil {
		var notSent *sharedopenai.SIWCRequestNotSentError
		if errors.As(refreshErr, &notSent) {
			applied, restored, rollbackErr := s.rollbackSIWCRefreshIntent(finishCtx, current.ID, op, fingerprint, writer)
			if restored != nil {
				*account = *domain.SnapshotOAuthRefreshAccount(restored)
			}
			if rollbackErr != nil || !applied {
				return nil, siwcRefreshError("OPENAI_SIWC_REFRESH_PERSIST_PENDING", "SIWC refresh intent rollback is not confirmed")
			}
			return nil, refreshErr
		}
		status, code := gatewayprotocol.OpenAIRefreshRejection(refreshErr)
		// 代理限流或故障可能附带过时错误码，不能据此认定授权永久失效。
		if status >= 400 && status < 500 && !gatewayprotocol.IsOpenAIRefreshTemporary(refreshErr) && siwcTerminalRefreshCode(code) {
			journal.State, journal.ErrorCode = "terminal", code
			terminal, persistErr := s.writeSIWCRefreshJournal(finishCtx, current.ID, journal, writer)
			if persistErr != nil {
				return nil, persistErr
			}
			*account = *domain.SnapshotOAuthRefreshAccount(terminal)
			return nil, siwcPendingRefreshError(journal)
		}
		// A 429/503/timeout is not evidence that the rotating RT was unused.
		return nil, siwcPendingRefreshError(journal)
	}
	receipt := siwcRefreshReceipt{AccountID: current.ID, OperationID: op, Fingerprint: fingerprint, ReceivedAt: time.Now().UTC(), Token: token}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return nil, siwcPendingRefreshError(journal)
	}
	journal.Receipt, err = s.siwcSecrets.Encrypt(string(raw))
	if err != nil {
		return nil, siwcPendingRefreshError(journal)
	}
	journal.State = "receipt"
	current, err = s.writeSIWCRefreshJournal(finishCtx, current.ID, journal, writer)
	if err != nil {
		return nil, err
	}
	*account = *domain.SnapshotOAuthRefreshAccount(current)
	return s.recoverSIWCRefresh(finishCtx, account, current, journal, writer)
}

func (s *OpenAIOAuthService) rollbackSIWCRefreshIntent(ctx context.Context, accountID int64, operationID, fingerprint string, writer ports.OpenAIOAuthRefreshSuccessRepository) (bool, *domain.Account, error) {
	for attempt := 0; attempt < 3; attempt++ {
		current, err := s.siwcAccounts.GetByID(ctx, accountID)
		if err != nil || current == nil {
			return false, nil, err
		}
		journal, err := readSIWCRefreshJournal(current)
		if err != nil {
			return false, nil, err
		}
		if journal == nil || journal.OperationID != operationID || journal.Fingerprint != fingerprint || journal.State != "intent" || journal.Receipt != "" {
			return false, current, nil
		}
		next := maputil.ShallowCopyMap(current.Credentials)
		delete(next, siwcRefreshJournalKey)
		applied, err := writer.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, accountID, current.Credentials, current.ProxyID, next)
		if err != nil {
			return false, nil, err
		}
		if applied {
			current.Credentials = next
			return true, current, nil
		}
	}
	return false, nil, siwcRefreshError("OPENAI_SIWC_REFRESH_PERSIST_PENDING", "SIWC refresh intent rollback is not confirmed")
}

func (s *OpenAIOAuthService) writeSIWCRefreshJournal(ctx context.Context, accountID int64, journal *siwcRefreshJournal, writer ports.OpenAIOAuthRefreshSuccessRepository) (*domain.Account, error) {
	for attempt := 0; attempt < 3; attempt++ {
		current, err := s.siwcAccounts.GetByID(ctx, accountID)
		if err != nil || current == nil {
			break
		}
		owner, err := readSIWCRefreshJournal(current)
		if err != nil || owner == nil || owner.OperationID != journal.OperationID || siwcGrantFingerprint(current) != journal.Fingerprint {
			break
		}
		next := maputil.ShallowCopyMap(current.Credentials)
		next[siwcRefreshJournalKey] = *journal
		applied, err := writer.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, accountID, current.Credentials, current.ProxyID, next)
		if err != nil {
			break
		}
		if applied {
			current.Credentials = next
			return current, nil
		}
	}
	return nil, siwcRefreshError("OPENAI_SIWC_REFRESH_PERSIST_PENDING", "SIWC rotation receipt persistence is not confirmed")
}

func (s *OpenAIOAuthService) recoverSIWCRefresh(ctx context.Context, target, current *domain.Account, journal *siwcRefreshJournal, writer ports.OpenAIOAuthRefreshSuccessRepository) (*domain.OpenAITokenInfo, error) {
	raw, err := s.siwcSecrets.Decrypt(journal.Receipt)
	if err != nil {
		return nil, siwcRefreshError("OPENAI_SIWC_RECEIPT_INVALID", "SIWC rotation receipt could not be read")
	}
	var receipt siwcRefreshReceipt
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.AccountID != current.ID || receipt.OperationID != journal.OperationID || receipt.Fingerprint != siwcGrantFingerprint(current) || receipt.Token == nil {
		return nil, siwcRefreshError("OPENAI_SIWC_RECEIPT_INVALID", "SIWC rotation receipt binding does not match")
	}
	if receipt.ReceivedAt.IsZero() || receipt.ReceivedAt.After(time.Now().UTC()) {
		return nil, siwcRefreshError("OPENAI_SIWC_RECEIPT_INVALID", "SIWC rotation receipt time is invalid")
	}
	info, err := s.validateSIWCRefreshResponse(ctx, current, receipt.Token, receipt.ReceivedAt)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 3; attempt++ {
		owner, readErr := readSIWCRefreshJournal(current)
		if readErr != nil || owner == nil || owner.OperationID != journal.OperationID || siwcGrantFingerprint(current) != journal.Fingerprint {
			break
		}
		next := maputil.ShallowCopyMap(current.Credentials)
		for key, value := range s.BuildAccountCredentials(info) {
			next[key] = value
		}
		delete(next, siwcRefreshJournalKey)
		if info.EarliestRefreshAt == "" {
			delete(next, "earliest_refresh_at")
		}
		version := time.Now().UnixMilli()
		if previous := current.GetCredentialAsInt64("_token_version"); version <= previous {
			version = previous + 1
		}
		next["_token_version"], next["_siwc_refresh_revision"] = version, journal.OperationID
		applied, saveErr := writer.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, current.ID, current.Credentials, current.ProxyID, next)
		if saveErr != nil {
			break
		}
		latest, readErr := s.siwcAccounts.GetByID(ctx, current.ID)
		if readErr != nil || latest == nil {
			break
		}
		if applied {
			expected := domain.SnapshotOAuthRefreshAccount(current)
			expected.Credentials = next
			if latest.GetCredential("_siwc_refresh_revision") != journal.OperationID ||
				siwcGrantFingerprint(latest) != siwcGrantFingerprint(expected) ||
				latest.GetCredential("siwc_host_id") != expected.GetCredential("siwc_host_id") {
				return nil, siwcRefreshError("OPENAI_SIWC_ACCOUNT_CHANGED", "SIWC grant was replaced after refresh publication")
			}
			info.SIWCDurableAccount = latest
			*target = *domain.SnapshotOAuthRefreshAccount(latest)
			if s.siwcTokenCache != nil {
				_ = s.siwcTokenCache.DeleteAccessToken(ctx, domain.OpenAITokenCacheKey(latest))
			}
			return info, nil
		}
		current = latest
	}
	return nil, siwcRefreshError("OPENAI_SIWC_REFRESH_PERSIST_PENDING", "SIWC credential publication could not be confirmed")
}

func readSIWCRefreshJournal(account *domain.Account) (*siwcRefreshJournal, error) {
	value, exists := account.Credentials[siwcRefreshJournalKey]
	if !exists {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	var journal siwcRefreshJournal
	if err != nil || json.Unmarshal(raw, &journal) != nil || journal.OperationID == "" || journal.Fingerprint == "" {
		return nil, siwcRefreshError("OPENAI_SIWC_RECEIPT_INVALID", "SIWC refresh journal is invalid")
	}
	return &journal, nil
}

func siwcGrantFingerprint(account *domain.Account) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{account.GetCredential("client_id"), account.GetCredential("refresh_token"), account.GetCredential("siwc_subject")}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func siwcTerminalRefreshCode(code string) bool {
	switch code {
	case "invalid_grant", "invalid_refresh_token", "refresh_token_reused", "refresh_token_invalidated", "refresh_token_expired", "token_expired", "token_revoked", "token_invalidated", "invalid_client", "unauthorized_client", "invalid_scope", "access_denied", "insufficient_quota", "usage_limit_reached", "deactivated_workspace", "account_deactivated", "account_disabled", "organization_deactivated":
		return true
	}
	return false
}

func siwcPendingRefreshError(journal *siwcRefreshJournal) error {
	if journal.State == "terminal" {
		switch journal.ErrorCode {
		case "invalid_client", "unauthorized_client", "invalid_scope":
			return siwcRefreshError("OPENAI_SIWC_CLIENT_CONFIGURATION_REQUIRED", "SIWC client registration requires configuration review")
		case "access_denied", "insufficient_quota", "usage_limit_reached", "deactivated_workspace", "account_deactivated", "account_disabled", "organization_deactivated":
			return infraerrors.New(http.StatusForbidden, "OPENAI_SIWC_PERMISSION_REQUIRED", "SIWC account requires permission or eligibility review before continuing")
		}
		return infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_REAUTH_REQUIRED", "SIWC refresh grant is no longer valid: "+journal.ErrorCode).
			WithMetadata(map[string]string{"upstream_error_code": journal.ErrorCode})
	}
	return siwcRefreshError("OPENAI_SIWC_REFRESH_OUTCOME_UNKNOWN", "SIWC refresh was sent; outcome is unknown and the previous refresh token will not be replayed")
}

func siwcRefreshError(reason, message string) error {
	return infraerrors.New(http.StatusServiceUnavailable, reason, message)
}
