package openai

import (
	"errors"
	"strings"

	"github.com/google/uuid"
)

const (
	maxSIWCIdentifierLen = 200
	SIWCUUIDHostPrefix   = "urn:uuid:"
	SIWCJWKHostPrefix    = "urn:ietf:params:oauth:jwk-thumbprint:"
	SIWCDIDKeyHostPrefix = "did:key:z"
)

// IsSIWCIssuedClientID validates a client_id returned by the SIWC dynamic
// registration flow. The dynamic bootstrap id itself is never an issued id.
func IsSIWCIssuedClientID(value string) bool {
	if value == "" || len(value) > maxSIWCIdentifierLen || value == SIWCDynamicClientID {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// ValidateSIWCHostID validates the three host identity forms accepted by the
// SIWC protocol: UUID URNs, JWK thumbprint URNs, and did:key identifiers.
func ValidateSIWCHostID(value string) error {
	if value == "" || len(value) > maxSIWCIdentifierLen || value != strings.TrimSpace(value) {
		return errors.New("SIWC host id is empty, too long, or contains surrounding whitespace")
	}
	switch {
	case strings.HasPrefix(value, SIWCUUIDHostPrefix):
		raw := strings.TrimPrefix(value, SIWCUUIDHostPrefix)
		u, err := uuid.Parse(raw)
		if err != nil || raw != strings.ToLower(u.String()) || u.Version() != uuid.Version(4) || u.Variant() != uuid.RFC4122 {
			return errors.New("SIWC host id must contain a canonical lowercase UUIDv4")
		}
		return nil
	case strings.HasPrefix(value, SIWCJWKHostPrefix):
		parts := strings.SplitN(strings.TrimPrefix(value, SIWCJWKHostPrefix), ":", 2)
		if len(parts) != 2 || !validSIWCAlgorithm(parts[0]) || !validSIWCBase64URL(parts[1]) {
			return errors.New("SIWC host id has an invalid JWK thumbprint")
		}
		return nil
	case strings.HasPrefix(value, SIWCDIDKeyHostPrefix):
		if !validSIWCBase58(strings.TrimPrefix(value, SIWCDIDKeyHostPrefix)) {
			return errors.New("SIWC host id has an invalid did:key value")
		}
		return nil
	default:
		return errors.New("SIWC host id uses an unsupported format")
	}
}

func validSIWCAlgorithm(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func validSIWCBase64URL(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func validSIWCBase58(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= '1' && r <= '9' || r >= 'A' && r <= 'H' || r >= 'J' && r <= 'N' || r >= 'P' && r <= 'Z' || r >= 'a' && r <= 'k' || r >= 'm' && r <= 'z') {
			return false
		}
	}
	return true
}
