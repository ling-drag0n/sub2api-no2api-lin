// Package oauthstate provides short-lived OAuth flow state storage.
package oauthstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const defaultOperationTimeout = 2 * time.Second

type localEntry struct {
	payload   []byte
	expiresAt time.Time
}

// PayloadCipher is installed at trusted bootstrap, never selected by callbacks.
type PayloadCipher interface {
	Encrypt(string) (string, error)
	Decrypt(string) (string, error)
}

// Store keeps OAuth state in Redis when a client is configured and otherwise
// falls back to an in-process map for single-instance and unit-test use.
type Store[T any] struct {
	redisClient *redis.Client
	keyPrefix   string
	ttl         time.Duration
	expiresAt   func(*T) time.Time

	mu       sync.RWMutex
	local    map[string]localEntry
	stopCh   chan struct{}
	stopOnce sync.Once
	cipher   PayloadCipher
}

// SetPayloadCipher must be called before serving requests. Encrypted stores
// reject plaintext entries, so stale or injected unsealed transactions fail closed.
func (s *Store[T]) SetPayloadCipher(cipher PayloadCipher) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cipher = cipher
}

func (s *Store[T]) payloadCipher() PayloadCipher {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cipher
}

func (s *Store[T]) decodePayload(sessionID string, payload []byte, value *T) error {
	if cipher := s.payloadCipher(); cipher != nil {
		const prefix = "sealed:v1:"
		if !strings.HasPrefix(string(payload), prefix) {
			return errors.New("unsealed oauth state rejected")
		}
		plain, err := cipher.Decrypt(strings.TrimPrefix(string(payload), prefix))
		if err != nil {
			return errors.New("decrypt oauth state failed")
		}
		var envelope struct {
			Key     string          `json:"key"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal([]byte(plain), &envelope) != nil || envelope.Key != s.keyPrefix+sessionID {
			return errors.New("oauth state encryption binding mismatch")
		}
		payload = envelope.Payload
	}
	return json.Unmarshal(payload, value)
}

// New creates an OAuth state store. keyPrefix must be unique per provider so
// structurally similar session payloads cannot be read by the wrong flow.
func New[T any](redisClient *redis.Client, keyPrefix string, ttl time.Duration, expiresAt func(*T) time.Time) *Store[T] {
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	store := &Store[T]{
		redisClient: redisClient,
		keyPrefix:   keyPrefix,
		ttl:         ttl,
		expiresAt:   expiresAt,
		stopCh:      make(chan struct{}),
	}
	if redisClient == nil {
		store.local = make(map[string]localEntry)
		go store.cleanupLocal()
	}
	return store
}

// Set stores a value using a bounded background context. Callers that need to
// surface Redis errors should use SetContext.
func (s *Store[T]) Set(sessionID string, value *T) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultOperationTimeout)
	defer cancel()
	_ = s.SetContext(ctx, sessionID, value)
}

func (s *Store[T]) SetContext(ctx context.Context, sessionID string, value *T) error {
	if s == nil || value == nil {
		return errors.New("oauth state value is nil")
	}
	if sessionID == "" {
		return errors.New("oauth state session id is empty")
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal oauth state: %w", err)
	}
	if cipher := s.payloadCipher(); cipher != nil {
		envelope, err := json.Marshal(struct {
			Key     string          `json:"key"`
			Payload json.RawMessage `json:"payload"`
		}{s.keyPrefix + sessionID, payload})
		if err != nil {
			return errors.New("encode oauth state failed")
		}
		sealed, err := cipher.Encrypt(string(envelope))
		if err != nil {
			return errors.New("encrypt oauth state failed")
		}
		payload = []byte("sealed:v1:" + sealed)
	}
	expiresAt := time.Now().Add(s.ttl)
	if s.expiresAt != nil {
		expiresAt = s.expiresAt(value)
	}
	remaining := time.Until(expiresAt)
	if remaining <= 0 {
		_ = s.DeleteContext(ctx, sessionID)
		return nil
	}

	if s.redisClient != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		if err := s.redisClient.Set(ctx, s.keyPrefix+sessionID, payload, remaining).Err(); err != nil {
			return fmt.Errorf("store oauth state in redis: %w", err)
		}
		return nil
	}

	s.mu.Lock()
	s.local[sessionID] = localEntry{payload: payload, expiresAt: expiresAt}
	s.mu.Unlock()
	return nil
}

// Get retrieves a value using a bounded background context. Callers that need
// to distinguish a Redis failure from a cache miss should use GetContext.
func (s *Store[T]) Get(sessionID string) (*T, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultOperationTimeout)
	defer cancel()
	value, ok, _ := s.GetContext(ctx, sessionID)
	return value, ok
}

func (s *Store[T]) GetContext(ctx context.Context, sessionID string) (*T, bool, error) {
	if s == nil || sessionID == "" {
		return nil, false, nil
	}
	var payload []byte
	if s.redisClient != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		value, err := s.redisClient.Get(ctx, s.keyPrefix+sessionID).Bytes()
		if errors.Is(err, redis.Nil) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("load oauth state from redis: %w", err)
		}
		payload = value
	} else {
		s.mu.RLock()
		entry, ok := s.local[sessionID]
		s.mu.RUnlock()
		if !ok {
			return nil, false, nil
		}
		if !time.Now().Before(entry.expiresAt) {
			_ = s.DeleteContext(ctx, sessionID)
			return nil, false, nil
		}
		payload = entry.payload
	}

	var value T
	if err := s.decodePayload(sessionID, payload, &value); err != nil {
		return nil, false, fmt.Errorf("unmarshal oauth state: %w", err)
	}
	if s.expiresAt != nil && !time.Now().Before(s.expiresAt(&value)) {
		_ = s.DeleteContext(ctx, sessionID)
		return nil, false, nil
	}
	return &value, true, nil
}

// TakeContext atomically retrieves and consumes a value. A successful call or
// a malformed payload both consume the session, so a callback cannot be
// replayed after the first exchange attempt.
func (s *Store[T]) TakeContext(ctx context.Context, sessionID string) (*T, bool, error) {
	if s == nil || sessionID == "" {
		return nil, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	var payload []byte
	if s.redisClient != nil {
		value, err := s.redisClient.GetDel(ctx, s.keyPrefix+sessionID).Bytes()
		if errors.Is(err, redis.Nil) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("take oauth state from redis: %w", err)
		}
		payload = value
	} else {
		// Keep lookup, deletion and the store-level expiry check in one critical
		// section so concurrent callback handlers have exactly one winner.
		s.mu.Lock()
		entry, ok := s.local[sessionID]
		if !ok {
			s.mu.Unlock()
			return nil, false, nil
		}
		delete(s.local, sessionID)
		if !time.Now().Before(entry.expiresAt) {
			s.mu.Unlock()
			return nil, false, nil
		}
		payload = entry.payload
		s.mu.Unlock()
	}

	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	var value T
	if err := s.decodePayload(sessionID, payload, &value); err != nil {
		return nil, false, fmt.Errorf("unmarshal oauth state: %w", err)
	}
	if s.expiresAt != nil && !time.Now().Before(s.expiresAt(&value)) {
		return nil, false, nil
	}
	return &value, true, nil
}

func (s *Store[T]) Delete(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultOperationTimeout)
	defer cancel()
	_ = s.DeleteContext(ctx, sessionID)
}

func (s *Store[T]) DeleteContext(ctx context.Context, sessionID string) error {
	if s == nil || sessionID == "" {
		return nil
	}
	if s.redisClient != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		if err := s.redisClient.Del(ctx, s.keyPrefix+sessionID).Err(); err != nil {
			return fmt.Errorf("delete oauth state from redis: %w", err)
		}
		return nil
	}
	s.mu.Lock()
	delete(s.local, sessionID)
	s.mu.Unlock()
	return nil
}

func (s *Store[T]) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopCh) })
}

// Done is closed after Stop and is primarily useful for lifecycle checks.
func (s *Store[T]) Done() <-chan struct{} {
	if s == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return s.stopCh
}

func (s *Store[T]) cleanupLocal() {
	interval := s.ttl / 2
	if interval <= 0 || interval > 5*time.Minute {
		interval = 5 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case now := <-ticker.C:
			s.mu.Lock()
			for id, entry := range s.local {
				if !now.Before(entry.expiresAt) {
					delete(s.local, id)
				}
			}
			s.mu.Unlock()
		}
	}
}
