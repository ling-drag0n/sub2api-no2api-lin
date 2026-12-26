package domain

import (
	"maps"
	"strings"
)

const OpenAIAuthModeSIWC = "siwc"

func (a *Account) IsOpenAISIWC() bool {
	return a != nil && a.IsOpenAIOAuth() && strings.EqualFold(strings.TrimSpace(a.GetCredential("auth_mode")), OpenAIAuthModeSIWC)
}

// MergeSIWCGrantCredentials replaces one complete SIWC grant while retaining
// account configuration. Rotation journals and Codex-only identity metadata
// belong to the previous grant and must not survive reauthorization.
func MergeSIWCGrantCredentials(existing, grant map[string]any) map[string]any {
	credentials := maps.Clone(existing)
	if credentials == nil {
		credentials = make(map[string]any)
	}
	for key := range credentials {
		lower := strings.ToLower(strings.TrimSpace(key))
		if strings.HasPrefix(lower, "chatgpt_") || strings.HasPrefix(lower, "_siwc_refresh") {
			delete(credentials, key)
			continue
		}
		switch lower {
		case "earliest_refresh_at", "siwc_registration_id", "organization_id", "plan_type", "subscription_expires_at",
			"workspace", "workspace_id", "account_id", "user_id", "poid":
			delete(credentials, key)
		}
	}
	for _, key := range []string{
		"access_token", "refresh_token", "id_token", "client_id", "expires_at", "email",
		"auth_mode", "scope", "device_id", "siwc_host_id", "earliest_refresh_at", "siwc_subject", "siwc_registration_id",
	} {
		if value, ok := grant[key]; ok {
			if key == "earliest_refresh_at" {
				if text, ok := value.(string); !ok || strings.TrimSpace(text) == "" {
					continue
				}
			}
			credentials[key] = value
		}
	}
	credentials["token_type"] = "Bearer"
	return credentials
}

// MergeSIWCOrdinaryEditCredentials preserves the grant-owned fields from the
// row currently locked by the repository. A stale settings form cannot roll
// back a rotating refresh or a newer reauthorization.
func MergeSIWCOrdinaryEditCredentials(current, incoming map[string]any) map[string]any {
	credentials := maps.Clone(incoming)
	if credentials == nil {
		credentials = make(map[string]any)
	}
	for _, key := range []string{
		"access_token", "refresh_token", "id_token", "client_id", "email", "auth_mode", "scope",
		"token_type", "expires_at", "device_id", "siwc_subject", "siwc_host_id",
		"siwc_registration_id", "earliest_refresh_at", "_siwc_refresh", "_siwc_refresh_revision",
		"_token_version",
	} {
		if value, ok := current[key]; ok {
			credentials[key] = value
		} else {
			delete(credentials, key)
		}
	}
	return credentials
}
