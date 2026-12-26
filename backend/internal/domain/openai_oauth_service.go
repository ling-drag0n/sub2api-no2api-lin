package domain

// OpenAITokenInfo represents the token information for OpenAI
type OpenAITokenInfo struct {
	// SIWCDurableAccount is internal: rotating grants have already been CAS-persisted.
	SIWCDurableAccount    *Account `json:"-"`
	AccessToken           string   `json:"access_token"`
	RefreshToken          string   `json:"refresh_token"`
	IDToken               string   `json:"id_token,omitempty"`
	ExpiresIn             int64    `json:"expires_in"`
	ExpiresAt             int64    `json:"expires_at"`
	ClientID              string   `json:"client_id,omitempty"`
	AuthMode              string   `json:"auth_mode,omitempty"`
	Scope                 string   `json:"scope,omitempty"`
	DeviceID              string   `json:"device_id,omitempty"`
	HostID                string   `json:"host_id,omitempty"`
	EarliestRefreshAt     string   `json:"earliest_refresh_at,omitempty"`
	SIWCSubject           string   `json:"siwc_subject,omitempty"`
	SIWCRegistrationID    string   `json:"siwc_registration_id,omitempty"`
	ExpectedTokenVersion  *int64   `json:"expected_token_version,omitempty"`
	Email                 string   `json:"email,omitempty"`
	ChatGPTAccountID      string   `json:"chatgpt_account_id,omitempty"`
	ChatGPTUserID         string   `json:"chatgpt_user_id,omitempty"`
	ChatGPTAccountFedRAMP bool     `json:"chatgpt_account_is_fedramp,omitempty"`
	OrganizationID        string   `json:"organization_id,omitempty"`
	PlanType              string   `json:"plan_type,omitempty"`
	SubscriptionExpiresAt string   `json:"subscription_expires_at,omitempty"`
	PrivacyMode           string   `json:"privacy_mode,omitempty"`
}
