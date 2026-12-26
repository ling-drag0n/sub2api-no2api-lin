package openai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/google/uuid"
)

const (
	maxSIWCRegistrationIDLen   = 512
	maxSIWCSubjectLen          = 512
	siwcPendingRegistrationTTL = 24 * time.Hour
)

// SIWCRegistrationRecord is the server-owned pending registration binding.
// It is encrypted before being persisted in the settings table.
type SIWCRegistrationRecord struct {
	RegistrationID  string    `json:"registration_id"`
	HostID          string    `json:"host_id"`
	IssuedClientID  string    `json:"issued_client_id"`
	AccountID       *int64    `json:"account_id,omitempty"`
	ExpectedSubject string    `json:"expected_subject,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

type siwcRegistrationRuntime struct {
	settings          ports.SettingRepository
	registrationStore ports.SIWCRegistrationStore
	secrets           ports.SecretEncryptor
	hostIdentity      ports.SIWCHostIdentity
}

// NewSIWCRegistrationRuntime creates the durable SIWC host and registration
// state boundary. The registration store must support atomic create-if-absent.
func NewSIWCRegistrationRuntime(
	settings ports.SettingRepository,
	secrets ports.SecretEncryptor,
	hostIdentity ports.SIWCHostIdentity,
) (*siwcRegistrationRuntime, error) {
	if settings == nil {
		return nil, errors.New("SIWC settings repository is required")
	}
	if secrets == nil {
		return nil, errors.New("SIWC secret encryptor is required")
	}
	if hostIdentity == nil {
		return nil, errors.New("SIWC host identity is required")
	}
	registrationStore, ok := settings.(ports.SIWCRegistrationStore)
	if !ok || registrationStore == nil {
		return nil, errors.New("SIWC settings repository does not support atomic registration storage")
	}

	return &siwcRegistrationRuntime{
		settings:          settings,
		registrationStore: registrationStore,
		secrets:           secrets,
		hostIdentity:      hostIdentity,
	}, nil
}

// HostID returns the stable SIWC host identity for this data directory.
func (r *siwcRegistrationRuntime) HostID(ctx context.Context) (string, error) {
	if r == nil || r.hostIdentity == nil {
		return "", errors.New("SIWC registration runtime is unavailable")
	}
	return r.hostIdentity.HostID(ctx)
}

// newSIWCHostID remains a pure fallback for in-memory OAuth service fixtures.
func newSIWCHostID() string { return "urn:uuid:" + strings.ToLower(uuid.New().String()) }

// Load reads and validates a pending SIWC registration record.
func (r *siwcRegistrationRuntime) Load(ctx context.Context, registrationID string) (*SIWCRegistrationRecord, error) {
	if err := r.validateRuntime(); err != nil {
		return nil, err
	}
	registrationID, err := normalizeSIWCRegistrationID(registrationID)
	if err != nil {
		return nil, err
	}
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	value, err := r.settings.GetValue(ctx, siwcRegistrationKey(registrationID))
	if err != nil {
		return nil, fmt.Errorf("load SIWC registration %q: %w", registrationID, err)
	}
	record, err := r.decodeRecord(value)
	if err != nil {
		return nil, err
	}
	if record.RegistrationID != registrationID {
		return nil, errors.New("SIWC registration id does not match its storage key")
	}
	// Only bootstrap registrations expire. A record bound to an existing
	// account is the durable client/host binding and must remain usable.
	if record.AccountID == nil && time.Now().UTC().After(record.CreatedAt.Add(siwcPendingRegistrationTTL)) {
		return nil, errors.New("SIWC pending registration expired")
	}
	return record, nil
}

// SaveIssued records the issued client binding before the authorization code
// is exchanged. Existing records are immutable and repeated identical calls
// are idempotent.
func (r *siwcRegistrationRuntime) SaveIssued(
	ctx context.Context,
	registrationID string,
	hostID string,
	issuedClientID string,
	accountID *int64,
	expectedSubject string,
) (*SIWCRegistrationRecord, error) {
	if err := r.validateRuntime(); err != nil {
		return nil, err
	}
	registrationID, err := normalizeSIWCRegistrationID(registrationID)
	if err != nil {
		return nil, err
	}
	hostID = strings.TrimSpace(hostID)
	if err := sharedopenai.ValidateSIWCHostID(hostID); err != nil {
		return nil, fmt.Errorf("invalid SIWC host id: %w", err)
	}
	issuedClientID = strings.TrimSpace(issuedClientID)
	if !sharedopenai.IsSIWCIssuedClientID(issuedClientID) {
		return nil, errors.New("invalid SIWC issued client id")
	}
	if accountID != nil && *accountID <= 0 {
		return nil, errors.New("SIWC account id must be positive")
	}
	expectedSubject = strings.TrimSpace(expectedSubject)
	if err := validateSIWCSubject(expectedSubject); err != nil {
		return nil, err
	}
	if err := contextErr(ctx); err != nil {
		return nil, err
	}

	candidateRecord := &SIWCRegistrationRecord{
		RegistrationID:  registrationID,
		HostID:          hostID,
		IssuedClientID:  issuedClientID,
		AccountID:       cloneInt64Pointer(accountID),
		ExpectedSubject: expectedSubject,
		CreatedAt:       time.Now().UTC(),
	}
	plain, err := json.Marshal(candidateRecord)
	if err != nil {
		return nil, fmt.Errorf("marshal SIWC registration: %w", err)
	}
	candidate, err := r.secrets.Encrypt(string(plain))
	if err != nil {
		return nil, fmt.Errorf("encrypt SIWC registration: %w", err)
	}
	stored, err := r.registrationStore.EnsureSIWCRegistrationValue(ctx, siwcRegistrationKey(registrationID), candidate)
	if err != nil {
		return nil, err
	}
	record, err := r.decodeRecord(stored)
	if err != nil {
		return nil, err
	}
	if record.RegistrationID != registrationID {
		return nil, errors.New("SIWC registration id does not match its storage key")
	}
	if !sameSIWCRegistrationBinding(record, candidateRecord) {
		return nil, errors.New("SIWC registration binding mismatch")
	}
	return record, nil
}

func (r *siwcRegistrationRuntime) validateRuntime() error {
	if r == nil || r.settings == nil || r.registrationStore == nil || r.secrets == nil {
		return errors.New("SIWC registration runtime is unavailable")
	}
	return nil
}

func (r *siwcRegistrationRuntime) decodeRecord(ciphertext string) (*SIWCRegistrationRecord, error) {
	plain, err := r.secrets.Decrypt(ciphertext)
	if err != nil {
		return nil, fmt.Errorf("decrypt SIWC registration: %w", err)
	}
	var record SIWCRegistrationRecord
	if err := json.Unmarshal([]byte(plain), &record); err != nil {
		return nil, fmt.Errorf("decode SIWC registration: %w", err)
	}
	normalizedRegistrationID, err := normalizeSIWCRegistrationID(record.RegistrationID)
	if err != nil {
		return nil, fmt.Errorf("invalid SIWC registration record: %w", err)
	}
	if normalizedRegistrationID != record.RegistrationID {
		return nil, errors.New("SIWC registration record id is not canonical")
	}
	if record.HostID != strings.TrimSpace(record.HostID) || record.IssuedClientID != strings.TrimSpace(record.IssuedClientID) || record.ExpectedSubject != strings.TrimSpace(record.ExpectedSubject) {
		return nil, errors.New("SIWC registration record contains non-canonical whitespace")
	}
	if err := sharedopenai.ValidateSIWCHostID(record.HostID); err != nil {
		return nil, fmt.Errorf("invalid SIWC registration host id: %w", err)
	}
	if !sharedopenai.IsSIWCIssuedClientID(record.IssuedClientID) {
		return nil, errors.New("invalid SIWC registration issued client id")
	}
	if record.AccountID != nil && *record.AccountID <= 0 {
		return nil, errors.New("invalid SIWC registration account id")
	}
	if err := validateSIWCSubject(record.ExpectedSubject); err != nil {
		return nil, err
	}
	if record.CreatedAt.IsZero() {
		return nil, errors.New("SIWC registration created_at is missing")
	}
	record.CreatedAt = record.CreatedAt.UTC()
	return &record, nil
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return errors.New("context is nil")
	}
	return ctx.Err()
}

func normalizeSIWCRegistrationID(value string) (string, error) {
	if value == "" || strings.TrimSpace(value) == "" {
		return "", errors.New("SIWC registration id is required")
	}
	if len(value) > maxSIWCRegistrationIDLen {
		return "", errors.New("SIWC registration id is too long")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return "", errors.New("SIWC registration id contains a control character")
		}
	}
	return value, nil
}

func validateSIWCSubject(value string) error {
	if len(value) > maxSIWCSubjectLen {
		return errors.New("SIWC subject is too long")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.New("SIWC subject contains a control character")
		}
	}
	return nil
}

func siwcRegistrationKey(registrationID string) string {
	sum := sha256.Sum256([]byte(registrationID))
	return "siwc.registration." + hex.EncodeToString(sum[:])
}

func cloneInt64Pointer(value *int64) *int64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func sameSIWCRegistrationBinding(a, b *SIWCRegistrationRecord) bool {
	if a == nil || b == nil || a.HostID != b.HostID || a.IssuedClientID != b.IssuedClientID || a.ExpectedSubject != b.ExpectedSubject {
		return false
	}
	if a.AccountID == nil || b.AccountID == nil {
		return a.AccountID == nil && b.AccountID == nil
	}
	return *a.AccountID == *b.AccountID
}
