package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/stretchr/testify/require"
)

type testSIWCRegistrationStore struct {
	mu     sync.Mutex
	values map[string]string
}

func newTestSIWCRegistrationStore() *testSIWCRegistrationStore {
	return &testSIWCRegistrationStore{values: make(map[string]string)}
}

func (s *testSIWCRegistrationStore) Get(ctx context.Context, key string) (*domain.Setting, error) {
	value, err := s.GetValue(ctx, key)
	if err != nil {
		return nil, err
	}
	return &domain.Setting{Key: key, Value: value, UpdatedAt: time.Now().UTC()}, nil
}

func (s *testSIWCRegistrationStore) GetValue(ctx context.Context, key string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	if !ok {
		return "", domain.ErrSettingNotFound
	}
	return value, nil
}

func (s *testSIWCRegistrationStore) Set(context.Context, string, string) error { return nil }
func (s *testSIWCRegistrationStore) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, nil
}
func (s *testSIWCRegistrationStore) SetMultiple(context.Context, map[string]string) error { return nil }
func (s *testSIWCRegistrationStore) GetAll(context.Context) (map[string]string, error) {
	return nil, nil
}
func (s *testSIWCRegistrationStore) Delete(context.Context, string) error { return nil }

func (s *testSIWCRegistrationStore) EnsureSIWCRegistrationValue(ctx context.Context, key, candidate string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if value, ok := s.values[key]; ok {
		return value, nil
	}
	s.values[key] = candidate
	return candidate, nil
}

type testSIWCEncryptor struct {
	decodeErr error
}

type fixedSIWCHostIdentity struct{ id string }

func (f fixedSIWCHostIdentity) HostID(context.Context) (string, error) { return f.id, nil }

func (e testSIWCEncryptor) Encrypt(plaintext string) (string, error) {
	return base64.RawStdEncoding.EncodeToString([]byte(plaintext)), nil
}

func (e testSIWCEncryptor) Decrypt(ciphertext string) (string, error) {
	if e.decodeErr != nil {
		return "", e.decodeErr
	}
	decoded, err := base64.RawStdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

func newTestSIWCRuntime(t *testing.T) (*siwcRegistrationRuntime, *testSIWCRegistrationStore) {
	t.Helper()
	store := newTestSIWCRegistrationStore()
	runtime, err := NewSIWCRegistrationRuntime(store, testSIWCEncryptor{}, fixedSIWCHostIdentity{id: "urn:uuid:123e4567-e89b-42d3-a456-426614174000"})
	require.NoError(t, err)
	return runtime, store
}

func TestSIWCRegistrationSaveLoadAndIdempotency(t *testing.T) {
	runtime, _ := newTestSIWCRuntime(t)
	hostID, err := runtime.HostID(context.Background())
	require.NoError(t, err)
	accountID := int64(42)

	first, err := runtime.SaveIssued(context.Background(), "opaque-registration", hostID, "issued_client_123", &accountID, "subject-1")
	require.NoError(t, err)
	second, err := runtime.SaveIssued(context.Background(), "opaque-registration", hostID, "issued_client_123", &accountID, "subject-1")
	require.NoError(t, err)
	require.Equal(t, first.RegistrationID, second.RegistrationID)
	require.Equal(t, first.CreatedAt, second.CreatedAt)

	loaded, err := runtime.Load(context.Background(), "opaque-registration")
	require.NoError(t, err)
	require.Equal(t, first, loaded)
}

func TestSIWCPendingRegistrationExpiresWithoutDeletingBoundRecord(t *testing.T) {
	runtime, store := newTestSIWCRuntime(t)
	hostID, err := runtime.HostID(context.Background())
	require.NoError(t, err)

	pending, err := runtime.SaveIssued(context.Background(), "pending-registration", hostID, "issued_client_123", nil, "subject-1")
	require.NoError(t, err)
	pending.CreatedAt = time.Now().UTC().Add(-siwcPendingRegistrationTTL - time.Minute)
	pendingPlain, err := json.Marshal(pending)
	require.NoError(t, err)
	store.values[siwcRegistrationKey(pending.RegistrationID)], err = runtime.secrets.Encrypt(string(pendingPlain))
	require.NoError(t, err)
	_, err = runtime.Load(context.Background(), pending.RegistrationID)
	require.EqualError(t, err, "SIWC pending registration expired")

	accountID := int64(42)
	bound, err := runtime.SaveIssued(context.Background(), "bound-registration", hostID, "issued_client_123", &accountID, "subject-1")
	require.NoError(t, err)
	bound.CreatedAt = time.Now().UTC().Add(-siwcPendingRegistrationTTL - time.Minute)
	boundPlain, err := json.Marshal(bound)
	require.NoError(t, err)
	store.values[siwcRegistrationKey(bound.RegistrationID)], err = runtime.secrets.Encrypt(string(boundPlain))
	require.NoError(t, err)
	loaded, err := runtime.Load(context.Background(), bound.RegistrationID)
	require.NoError(t, err)
	require.Equal(t, bound.RegistrationID, loaded.RegistrationID)
	require.Equal(t, accountID, *loaded.AccountID)
}

func TestSIWCRegistrationRejectsBindingChangesAndInvalidInputs(t *testing.T) {
	runtime, _ := newTestSIWCRuntime(t)
	hostID, err := runtime.HostID(context.Background())
	require.NoError(t, err)
	accountID := int64(42)
	_, err = runtime.SaveIssued(context.Background(), "opaque-registration", hostID, "issued_client_123", &accountID, "subject-1")
	require.NoError(t, err)

	otherAccount := int64(43)
	cases := []struct {
		name string
		id   string
		host string
		cli  string
		acct *int64
		sub  string
	}{
		{"host", "opaque-registration", mustTestSIWCHostID(t), "issued_client_123", &accountID, "subject-1"},
		{"client", "opaque-registration", hostID, "issued_client_456", &accountID, "subject-1"},
		{"account", "opaque-registration", hostID, "issued_client_123", &otherAccount, "subject-1"},
		{"subject", "opaque-registration", hostID, "issued_client_123", &accountID, "subject-2"},
		{"control id", "bad\nregistration", hostID, "issued_client_123", &accountID, "subject-1"},
		{"dynamic client", "new-registration", hostID, sharedopenai.SIWCDynamicClientID, &accountID, "subject-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runtime.SaveIssued(context.Background(), tc.id, tc.host, tc.cli, tc.acct, tc.sub)
			require.Error(t, err)
		})
	}
	zero := int64(0)
	_, err = runtime.SaveIssued(context.Background(), "new-registration", hostID, "issued_client_123", &zero, "subject-1")
	require.Error(t, err)
}

func TestSIWCRegistrationAcceptsOfficialHostIDForms(t *testing.T) {
	forms := []string{
		"urn:uuid:423e4567-e89b-42d3-a456-426614174000",
		"urn:ietf:params:oauth:jwk-thumbprint:sha-256:abc_DEF-123",
		"did:key:z6MkwQpYwJ4n3V8x9rT7uS5mN2cL4dF8gH1jK6pQ",
	}
	for i, hostID := range forms {
		t.Run(hostID, func(t *testing.T) {
			runtime, _ := newTestSIWCRuntime(t)
			_, err := runtime.SaveIssued(context.Background(), fmt.Sprintf("official-host-%d", i), hostID, "issued_client_123", nil, "subject-1")
			require.NoError(t, err)
		})
	}
}

func mustTestSIWCHostID(t *testing.T) string {
	t.Helper()
	return newSIWCHostID()
}

func TestSIWCRegistrationRejectsCorruptCiphertextAndWrongKey(t *testing.T) {
	runtime, store := newTestSIWCRuntime(t)
	store.values[siwcRegistrationKey("bad-cipher")] = "%%%"
	_, err := runtime.Load(context.Background(), "bad-cipher")
	require.Error(t, err)

	badRuntime, _ := NewSIWCRegistrationRuntime(store, testSIWCEncryptor{decodeErr: fmt.Errorf("wrong key")}, fixedSIWCHostIdentity{id: "urn:uuid:123e4567-e89b-42d3-a456-426614174000"})
	_, err = badRuntime.Load(context.Background(), "bad-cipher")
	require.Error(t, err)
}

func TestSIWCRegistrationRuntimeRequiresAtomicStoreAndDependencies(t *testing.T) {
	_, err := NewSIWCRegistrationRuntime(nil, testSIWCEncryptor{}, fixedSIWCHostIdentity{id: "urn:uuid:123e4567-e89b-42d3-a456-426614174000"})
	require.Error(t, err)
	_, err = NewSIWCRegistrationRuntime(newTestSIWCRegistrationStoreWithoutAtomic(), testSIWCEncryptor{}, fixedSIWCHostIdentity{id: "urn:uuid:123e4567-e89b-42d3-a456-426614174000"})
	require.Error(t, err)
	_, err = NewSIWCRegistrationRuntime(newTestSIWCRegistrationStore(), nil, fixedSIWCHostIdentity{id: "urn:uuid:123e4567-e89b-42d3-a456-426614174000"})
	require.Error(t, err)
}

type testSIWCRegistrationStoreWithoutAtomic struct{ values map[string]string }

func newTestSIWCRegistrationStoreWithoutAtomic() ports.SettingRepository {
	return &testSIWCRegistrationStoreWithoutAtomic{values: make(map[string]string)}
}

func (s *testSIWCRegistrationStoreWithoutAtomic) Get(ctx context.Context, key string) (*domain.Setting, error) {
	value, err := s.GetValue(ctx, key)
	if err != nil {
		return nil, err
	}
	return &domain.Setting{Key: key, Value: value}, nil
}
func (s *testSIWCRegistrationStoreWithoutAtomic) GetValue(context.Context, string) (string, error) {
	return "", errors.New("not implemented")
}
func (s *testSIWCRegistrationStoreWithoutAtomic) Set(context.Context, string, string) error {
	return nil
}
func (s *testSIWCRegistrationStoreWithoutAtomic) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, nil
}
func (s *testSIWCRegistrationStoreWithoutAtomic) SetMultiple(context.Context, map[string]string) error {
	return nil
}
func (s *testSIWCRegistrationStoreWithoutAtomic) GetAll(context.Context) (map[string]string, error) {
	return nil, nil
}
func (s *testSIWCRegistrationStoreWithoutAtomic) Delete(context.Context, string) error { return nil }

func TestSIWCRegistrationKeyIsOpaqueHash(t *testing.T) {
	key := siwcRegistrationKey("registration/with?secrets")
	require.True(t, strings.HasPrefix(key, "siwc.registration."))
	require.Len(t, strings.TrimPrefix(key, "siwc.registration."), 64)
}
