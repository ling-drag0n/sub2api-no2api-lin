package repository

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/golang-jwt/jwt/v5"
)

const defaultSIWCJWKSURL = "https://auth.openai.com/.well-known/jwks.json"

type siwcJWK struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type siwcJWKSet struct {
	Keys []siwcJWK `json:"keys"`
}

type siwcJWTClaims struct {
	jwt.RegisteredClaims
	Nonce           string `json:"nonce"`
	AuthorizedParty string `json:"azp"`
}

// VerifySIWCIDToken validates the token signature and OIDC identity claims.
// It is implemented by the production HTTP OAuth client and called by the
// SIWC application flow after token exchange/rotation.
func (s *openaiOAuthService) VerifySIWCIDToken(ctx context.Context, raw, clientID, proxyURL string) error {
	raw = strings.TrimSpace(raw)
	clientID = strings.TrimSpace(clientID)
	if raw == "" || clientID == "" {
		return fmt.Errorf("SIWC id_token and client_id are required")
	}
	claims := &siwcJWTClaims{}
	parse := func(keys map[string]*rsa.PublicKey) error {
		_, err := jwt.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
			if token.Method.Alg() != jwt.SigningMethodRS256.Alg() {
				return nil, fmt.Errorf("SIWC id_token must use RS256")
			}
			kid, ok := token.Header["kid"].(string)
			if !ok || strings.TrimSpace(kid) == "" || token.Header["crit"] != nil {
				return nil, fmt.Errorf("SIWC id_token kid is missing")
			}
			key := keys[kid]
			if key == nil {
				return nil, fmt.Errorf("SIWC id_token kid is unknown")
			}
			return key, nil
		}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(openai.SIWCIssuer),
			jwt.WithAudience(clientID), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithLeeway(5*time.Second))
		return err
	}

	keys, err := s.siwcJWKS(ctx, proxyURL, false)
	if err != nil {
		return err
	}
	if err = parse(keys); err != nil && strings.Contains(err.Error(), "kid is unknown") {
		keys, refreshErr := s.siwcJWKS(ctx, proxyURL, true)
		if refreshErr != nil {
			return refreshErr
		}
		claims = &siwcJWTClaims{}
		err = parse(keys)
	}
	if err != nil {
		return fmt.Errorf("SIWC id_token identity verification failed: %w", err)
	}
	if strings.TrimSpace(claims.Subject) == "" {
		return fmt.Errorf("SIWC id_token subject is missing")
	}
	if len(claims.Audience) > 1 && strings.TrimSpace(claims.AuthorizedParty) != clientID {
		return fmt.Errorf("SIWC id_token authorized party does not match client_id")
	}
	return nil
}

func (s *openaiOAuthService) siwcJWKS(ctx context.Context, proxyURL string, force bool) (map[string]*rsa.PublicKey, error) {
	s.siwcJWKSCacheMu.Lock()
	defer s.siwcJWKSCacheMu.Unlock()
	if !force && len(s.siwcJWKSCache) > 0 && time.Now().Before(s.siwcJWKSExpiresAt) {
		return cloneSIWCJWKMap(s.siwcJWKSCache), nil
	}
	client, err := createOpenAIReqClientForContext(ctx, proxyURL)
	if err != nil {
		return nil, err
	}
	url := strings.TrimSpace(s.siwcJWKSURL)
	if url == "" {
		url = defaultSIWCJWKSURL
	}
	resp, err := client.R().SetContext(ctx).SetSuccessResult(&siwcJWKSet{}).Get(url)
	if err != nil {
		return nil, fmt.Errorf("fetch SIWC JWKS: %w", err)
	}
	if !resp.IsSuccessState() {
		return nil, fmt.Errorf("fetch SIWC JWKS: HTTP %d", resp.StatusCode)
	}
	var set siwcJWKSet
	if err := json.Unmarshal(resp.Bytes(), &set); err != nil {
		return nil, fmt.Errorf("decode SIWC JWKS: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, jwk := range set.Keys {
		if jwk.Kid == "" || jwk.Kty != "RSA" || (jwk.Alg != "" && jwk.Alg != "RS256") || (jwk.Use != "" && jwk.Use != "sig") {
			continue
		}
		n, nErr := base64.RawURLEncoding.DecodeString(jwk.N)
		e, eErr := base64.RawURLEncoding.DecodeString(jwk.E)
		if nErr != nil || eErr != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 {
			continue
		}
		exponent := int(new(big.Int).SetBytes(e).Int64())
		if exponent < 2 {
			continue
		}
		keys[jwk.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exponent}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("SIWC JWKS contains no usable RSA signing keys")
	}
	s.siwcJWKSCache = make(map[string]*rsa.PublicKey, len(keys))
	for kid, key := range keys {
		s.siwcJWKSCache[kid] = key
	}
	s.siwcJWKSExpiresAt = time.Now().Add(15 * time.Minute)
	return keys, nil
}

func cloneSIWCJWKMap(src map[string]*rsa.PublicKey) map[string]*rsa.PublicKey {
	out := make(map[string]*rsa.PublicKey, len(src))
	for kid, key := range src {
		out[kid] = key
	}
	return out
}
