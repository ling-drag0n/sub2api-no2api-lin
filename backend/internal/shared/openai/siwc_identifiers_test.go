package openai

import "testing"

func TestIsSIWCIssuedClientID(t *testing.T) {
	for _, value := range []string{"oaiapp_issued", "client-123", "A"} {
		if !IsSIWCIssuedClientID(value) {
			t.Fatalf("expected issued client id %q to be valid", value)
		}
	}
	for _, value := range []string{"", SIWCDynamicClientID, "client.id", "client id"} {
		if IsSIWCIssuedClientID(value) {
			t.Fatalf("expected issued client id %q to be invalid", value)
		}
	}
}

func TestValidateSIWCHostID(t *testing.T) {
	valid := []string{
		"urn:uuid:550e8400-e29b-41d4-a716-446655440000",
		"urn:ietf:params:oauth:jwk-thumbprint:sha-256:abc_DEF-123",
		"did:key:z6MkwQpYwJ4n3V8x9rT7uS5mN2cL4dF8gH1jK6pQ",
	}
	for _, value := range valid {
		if err := ValidateSIWCHostID(value); err != nil {
			t.Fatalf("expected host id %q to be valid: %v", value, err)
		}
	}
	invalid := []string{
		"urn:uuid:550E8400-e29b-41d4-a716-446655440000",
		"urn:uuid:550e8400-e29b-11d4-a716-446655440000",
		"urn:ietf:params:oauth:jwk-thumbprint:sha 256:abc",
		"did:key:z0OIl",
		"https://example.test/host",
	}
	for _, value := range invalid {
		if err := ValidateSIWCHostID(value); err == nil {
			t.Fatalf("expected host id %q to be invalid", value)
		}
	}
}
