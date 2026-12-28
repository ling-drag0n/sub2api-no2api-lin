package authguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/google/uuid"
)

type Service struct {
	store      Store
	authorizer Authorizer
	accounts   Accounts
	secrets    ports.SecretEncryptor
	siwcOwner  SIWCSessionOwner
	stableKey  bool
	mu         sync.Mutex
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	running    chan struct{}
}

func NewService(store Store, authorizer Authorizer, accounts Accounts, secrets ports.SecretEncryptor, stableKey bool) *Service {
	return &Service{store: store, authorizer: authorizer, accounts: accounts, secrets: secrets, stableKey: stableKey, running: make(chan struct{}, 5)}
}

func (s *Service) currentSIWCSessionOwner() SIWCSessionOwner {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.siwcOwner
}

// SetSIWCSessionOwner installs the no2api-owned SIWC transaction boundary.
// It is optional for legacy Codex-only deployments.
func (s *Service) SetSIWCSessionOwner(owner SIWCSessionOwner) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.siwcOwner = owner
	s.mu.Unlock()
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	cfg, err := s.store.LoadSettings(ctx)
	return s.publicSettings(cfg), err
}

func (s *Service) publicSettings(cfg StoredSettings) Settings {
	result := cfg.Settings
	result.HasKey = cfg.KeyCiphertext != ""
	result.EncryptionReady = s.stableKey && s.secrets != nil
	return result
}

func (s *Service) SaveSettings(ctx context.Context, input UpdateSettings) (Settings, error) {
	if input.Version < 1 {
		return Settings{}, ErrConflict
	}
	current, err := s.store.LoadSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	if current.Version != input.Version {
		return Settings{}, ErrConflict
	}
	if input.IntervalMinutes < 1 || input.IntervalMinutes > 1440 ||
		input.Concurrency < 1 || input.Concurrency > 5 || input.MaxAttempts < 1 || input.MaxAttempts > 5 {
		return Settings{}, fmt.Errorf("invalid_settings")
	}
	next := StoredSettings{Settings: input.Settings, KeyCiphertext: current.KeyCiphertext, TrustVersion: current.TrustVersion}
	next.Version = current.Version + 1
	next.HasKey, next.EncryptionReady = false, false
	if next.EndpointURL != "" {
		next.EndpointURL, err = NormalizeEndpointURL(next.EndpointURL, next.AllowPrivate)
		if err != nil {
			return Settings{}, err
		}
	}
	key := strings.TrimSpace(input.Key)
	if len(key) > 4096 || strings.ContainsAny(key, "\x00\r\n") {
		return Settings{}, fmt.Errorf("invalid_service_key")
	}
	if input.ClearKey {
		next.KeyCiphertext = ""
	} else if key != "" {
		if !s.stableKey || s.secrets == nil {
			return Settings{}, fmt.Errorf("encryption_unavailable")
		}
		next.KeyCiphertext, err = s.seal("service-key", key)
		if err != nil {
			return Settings{}, err
		}
	} else if current.KeyCiphertext != "" && next.EndpointURL != current.EndpointURL {
		// An existing credential must not silently move to a different trust
		// target just because an administrator edited the address.
		return Settings{}, fmt.Errorf("service_key_required")
	}
	if next.Enabled && (next.EndpointURL == "" || next.KeyCiphertext == "" || !s.stableKey) {
		return Settings{}, fmt.Errorf("service_not_ready")
	}
	if next.EndpointURL != current.EndpointURL ||
		next.AllowPrivate != current.AllowPrivate || next.KeyCiphertext != current.KeyCiphertext || next.Enabled != current.Enabled {
		next.TrustVersion++
	}
	result, err := s.store.SaveSettings(ctx, current.Version, next)
	return s.publicSettings(result), err
}

func (s *Service) connection(ctx context.Context) (StoredSettings, string, error) {
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return cfg, "", err
	}
	if !cfg.Enabled {
		return cfg, "", ErrDisabled
	}
	if !s.stableKey || s.secrets == nil {
		return cfg, "", fmt.Errorf("encryption_unavailable")
	}
	if cfg.EndpointURL == "" || cfg.KeyCiphertext == "" {
		return cfg, "", fmt.Errorf("service_not_ready")
	}
	var key string
	if err := s.open("service-key", cfg.KeyCiphertext, &key); err != nil {
		return cfg, "", err
	}
	return cfg, key, nil
}

func (s *Service) Import(ctx context.Context, actorID int64, input ImportRequest) ([]ImportResult, error) {
	if _, err := uuid.Parse(input.ClientRequestID); err != nil || len(input.Entries) == 0 || len(input.Entries) > 100 {
		return nil, fmt.Errorf("invalid_import")
	}
	// oauth_profile selects a protocol, so reject an unknown value before any
	// registration is created. Empty values retain the legacy Codex default.
	for _, entry := range input.Entries {
		if _, err := NormalizeOAuthProfile(entry.OAuthProfile); err != nil {
			return nil, fmt.Errorf("invalid_oauth_profile")
		}
	}
	if err := s.accounts.AuthorizeActor(ctx, actorID); err != nil {
		return nil, err
	}
	cfg, _, err := s.connection(ctx)
	if err != nil {
		return nil, err
	}
	if err := ValidateDraft(input.Options); err != nil {
		return nil, err
	}
	if err := s.accounts.ValidateDraft(ctx, actorID, input.Options); err != nil {
		return nil, err
	}
	results := make([]ImportResult, 0, len(input.Entries))
	for index, entry := range input.Entries {
		result := ImportResult{Index: index}
		reg, job, err := s.importOne(ctx, actorID, cfg, input, index, entry)
		if err != nil {
			result.Reason = importReason(err)
		} else {
			result.Registration, result.Job = &reg, &job
		}
		results = append(results, result)
	}
	return results, nil
}

func (s *Service) importOne(ctx context.Context, actorID int64, cfg StoredSettings, batch ImportRequest, index int, input ImportEntry) (Registration, Job, error) {
	login, err := NormalizeLogin(input.Login)
	if err != nil {
		return Registration{}, Job{}, err
	}
	profile, err := NormalizeOAuthProfile(login.OAuthProfile)
	if err != nil {
		return Registration{}, Job{}, err
	}
	login.OAuthProfile = profile
	draft := batch.Options
	draft.Name = strings.TrimSpace(input.Name)
	if draft.Name == "" {
		draft.Name = strings.TrimSpace(batch.Options.Name)
	}
	if draft.Name == "" {
		draft.Name = login.Email + "-OpenAI OAuth"
	}
	if err := ValidateDraft(draft); err != nil {
		return Registration{}, Job{}, err
	}
	reg := Registration{
		ID: uuid.NewString(), AccountID: input.AccountID, ClientAccountID: input.AccountID, Email: login.Email, Name: draft.Name,
		Enabled: true, AutoRecover: true, Revision: 1, CreatorID: actorID,
		ClientItemID: fmt.Sprintf("%s:%d", batch.ClientRequestID, index), Draft: draft,
		ExpectedWorkspaceID: login.ExpectedWorkspaceID,
	}
	var expected *domain.Account
	if input.AccountID != nil {
		expected, err = s.accounts.Get(ctx, *input.AccountID)
		if err != nil || !SupportedAccount(expected) {
			return Registration{}, Job{}, fmt.Errorf("unsupported_account")
		}
		profile, err = ResolveOAuthProfile(login, expected)
		if err != nil {
			return Registration{}, Job{}, fmt.Errorf("profile_mismatch")
		}
		login.OAuthProfile = profile
		workspace := expected.GetCredential("chatgpt_account_id")
		if login.ExpectedWorkspaceID != "" && workspace != "" && workspace != login.ExpectedWorkspaceID {
			return Registration{}, Job{}, fmt.Errorf("workspace_mismatch")
		}
		if reg.ExpectedWorkspaceID == "" {
			reg.ExpectedWorkspaceID = workspace
			login.ExpectedWorkspaceID = workspace
		}
		reg.Name = expected.Name
	}
	reg.LoginCiphertext, err = s.seal("login:"+reg.ID, login)
	if err != nil {
		return Registration{}, Job{}, err
	}
	job, err := s.newJob(reg, cfg, "import", "import", expected)
	if err != nil {
		return Registration{}, Job{}, err
	}
	saved, savedJob, err := s.store.CreateRegistration(ctx, reg, job)
	if err != nil {
		return Registration{}, Job{}, err
	}
	// A duplicate HTTP submission reuses the old encrypted intent. Never silently
	// accept a reused idempotency key with different login data or options.
	if saved.ID != reg.ID {
		var prior Login
		if err := s.open("login:"+saved.ID, saved.LoginCiphertext, &prior); err != nil {
			return Registration{}, Job{}, err
		}
		if prior != login || !reflect.DeepEqual(saved.Draft, draft) || !equalID(saved.ClientAccountID, input.AccountID) {
			return Registration{}, Job{}, ErrConflict
		}
	}
	return saved, savedJob, nil
}

func (s *Service) List(ctx context.Context, filter ListFilter) (RegistrationPage, error) {
	accountIDs, err := normalizeAccountIDs(filter.AccountIDs)
	if err != nil {
		return RegistrationPage{}, err
	}
	filter.AccountIDs = accountIDs
	if filter.Page < 1 {
		filter.Page = 1
	}
	if filter.PageSize < 1 || filter.PageSize > 100 {
		filter.PageSize = 20
	}
	filter.Search = strings.TrimSpace(filter.Search)
	if len(filter.Search) > 100 {
		return RegistrationPage{}, fmt.Errorf("invalid_search")
	}
	switch filter.Recovery {
	case "", "on", "off", "disabled":
	default:
		return RegistrationPage{}, fmt.Errorf("invalid_recovery")
	}
	switch filter.Binding {
	case "", "bound", "unbound":
	default:
		return RegistrationPage{}, fmt.Errorf("invalid_binding")
	}
	switch filter.JobStatus {
	case "", "queued", "running", "retry_wait", "action_required", "cancelled", "superseded", "succeeded", "none":
	default:
		return RegistrationPage{}, fmt.Errorf("invalid_job_status")
	}
	if len(filter.AccountIDs) > 0 {
		filter.Page = 1
		filter.PageSize = 100
	}
	return s.store.ListRegistrations(ctx, filter)
}

func normalizeAccountIDs(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	unique := make([]int64, 0, len(ids))
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, fmt.Errorf("invalid_account_ids")
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
		if len(unique) > 100 {
			return nil, fmt.Errorf("invalid_account_ids")
		}
	}
	return unique, nil
}

func (s *Service) UpdateRegistration(ctx context.Context, id string, input RegistrationUpdate) (Registration, error) {
	reg, err := s.store.GetRegistration(ctx, id)
	if err != nil {
		return Registration{}, err
	}
	if input.Revision != reg.Revision {
		return Registration{}, ErrConflict
	}
	if input.Enabled != nil {
		reg.Enabled = *input.Enabled
	}
	if input.AutoRecover != nil {
		reg.AutoRecover = *input.AutoRecover
	}
	if input.Password != nil || input.TOTPSecret != nil || input.InboxURL != nil {
		var login Login
		if err := s.open("login:"+reg.ID, reg.LoginCiphertext, &login); err != nil {
			return Registration{}, err
		}
		if input.Password != nil {
			login.Password = *input.Password
		}
		if input.TOTPSecret != nil {
			login.TOTPSecret = *input.TOTPSecret
		}
		if input.InboxURL != nil {
			login.InboxURL = *input.InboxURL
		}
		login, err = NormalizeLogin(login)
		if err != nil {
			return Registration{}, err
		}
		reg.LoginCiphertext, err = s.seal("login:"+reg.ID, login)
		if err != nil {
			return Registration{}, err
		}
	}
	reg.Revision++
	return s.store.UpdateRegistration(ctx, reg, input.Revision)
}

func (s *Service) Retry(ctx context.Context, id string) (Job, error) {
	reg, err := s.store.GetRegistration(ctx, id)
	if err != nil {
		return Job{}, err
	}
	if !reg.Enabled {
		return Job{}, ErrDisabled
	}
	if err := s.accounts.AuthorizeActor(ctx, reg.CreatorID); err != nil {
		return Job{}, err
	}
	cfg, _, err := s.connection(ctx)
	if err != nil {
		return Job{}, err
	}
	var account *domain.Account
	if reg.AccountID != nil {
		account, err = s.accounts.Get(ctx, *reg.AccountID)
		if err != nil || !SupportedAccount(account) {
			return Job{}, fmt.Errorf("unsupported_account")
		}
	}
	job, err := s.newJob(reg, cfg, "manual", "manual", account)
	if err != nil {
		return Job{}, err
	}
	return s.store.Queue(ctx, job)
}

func (s *Service) Cancel(ctx context.Context, id string) (Job, error) {
	// 先持久撤销写回资格。运行中的请求由持有租约的 worker 中断，
	// 已返回的验证挑战则复用外部已有的 cancel 动作。
	job, err := s.store.Cancel(ctx, id)
	if err != nil || job.ChallengeCiphertext == "" {
		return job, err
	}
	return s.cancelChallenge(ctx, job)
}

func (s *Service) Job(ctx context.Context, id string) (Job, error) { return s.store.GetJob(ctx, id) }

func (s *Service) newJob(reg Registration, cfg StoredSettings, kind, trigger string, account *domain.Account) (Job, error) {
	now := time.Now().UTC()
	job := Job{
		ID: uuid.NewString(), RegistrationID: reg.ID, AccountID: reg.AccountID, Kind: kind, Trigger: trigger,
		Status: "queued", Stage: "authorize", ConfigVersion: cfg.TrustVersion, SecretVersion: reg.Revision,
		Attempt: 1, NextRunAt: now, Deadline: now.Add(20 * time.Minute), CreatedAt: now, UpdatedAt: now,
	}
	if account != nil {
		var err error
		job.BaselineCiphertext, err = s.seal("baseline:"+job.ID, account)
		if err != nil {
			return Job{}, err
		}
	}
	return job, nil
}

func (s *Service) seal(purpose string, value any) (string, error) {
	if !s.stableKey || s.secrets == nil {
		return "", fmt.Errorf("encryption_unavailable")
	}
	envelope := struct {
		Purpose string `json:"purpose"`
		Value   any    `json:"value"`
	}{purpose, value}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return "", fmt.Errorf("encryption_unavailable")
	}
	ciphertext, err := s.secrets.Encrypt(string(raw))
	if err != nil {
		return "", fmt.Errorf("encryption_unavailable")
	}
	return ciphertext, nil
}

func (s *Service) open(purpose, ciphertext string, value any) error {
	if !s.stableKey || s.secrets == nil {
		return fmt.Errorf("encryption_unavailable")
	}
	raw, err := s.secrets.Decrypt(ciphertext)
	if err != nil {
		return fmt.Errorf("encryption_unavailable")
	}
	var envelope struct {
		Purpose string          `json:"purpose"`
		Value   json.RawMessage `json:"value"`
	}
	if json.Unmarshal([]byte(raw), &envelope) != nil || envelope.Purpose != purpose ||
		json.Unmarshal(envelope.Value, value) != nil {
		return fmt.Errorf("encryption_unavailable")
	}
	return nil
}

func equalID(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func importReason(err error) string {
	if errors.Is(err, ErrConflict) {
		return "conflict"
	}
	switch err.Error() {
	case "invalid_email", "invalid_password", "invalid_totp_secret", "invalid_inbox_url", "invalid_auth_mode", "invalid_workspace",
		"invalid_account_options", "invalid_account_groups", "account_expired", "workspace_mismatch", "unsupported_account", "profile_mismatch":
		return err.Error()
	default:
		return "storage_unavailable"
	}
}
