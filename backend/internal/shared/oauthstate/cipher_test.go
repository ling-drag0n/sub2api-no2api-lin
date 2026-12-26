package oauthstate

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type fixtureStateCipher struct{ cipher.AEAD }

func (f fixtureStateCipher) Encrypt(plain string) (string, error) {
	nonce := make([]byte, f.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(f.Seal(nonce, nonce, []byte(plain), nil)), nil
}
func (f fixtureStateCipher) Decrypt(value string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) < f.NonceSize() {
		return "", fmt.Errorf("invalid ciphertext")
	}
	plain, err := f.Open(nil, raw[:f.NonceSize()], raw[f.NonceSize():], nil)
	return string(plain), err
}

func TestEncryptedStateRejectsPlaintextAndCrossSessionCopies(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	block, err := aes.NewCipher(make([]byte, 32))
	require.NoError(t, err)
	gcm, err := cipher.NewGCM(block)
	require.NoError(t, err)
	first := New[testState](client, "sealed:oauth:", 30*time.Minute, stateExpiry)
	second := New[testState](client, "sealed:oauth:", 30*time.Minute, stateExpiry)
	first.SetPayloadCipher(fixtureStateCipher{gcm})
	second.SetPayloadCipher(fixtureStateCipher{gcm})
	ctx := context.Background()
	require.NoError(t, first.SetContext(ctx, "one", &testState{Value: "private-verifier", CreatedAt: time.Now()}))
	raw, err := client.Get(ctx, "sealed:oauth:one").Result()
	require.NoError(t, err)
	require.NotContains(t, raw, "private-verifier")
	require.NoError(t, client.Set(ctx, "sealed:oauth:copied", raw, time.Minute).Err())
	_, _, err = second.TakeContext(ctx, "copied")
	require.Error(t, err)
	require.False(t, client.Exists(ctx, "sealed:oauth:copied").Val() > 0)
	got, ok, err := second.TakeContext(ctx, "one")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "private-verifier", got.Value)
	require.NoError(t, client.Set(ctx, "sealed:oauth:plain", `{"value":"injected"}`, time.Minute).Err())
	_, _, err = second.TakeContext(ctx, "plain")
	require.Error(t, err)
}
