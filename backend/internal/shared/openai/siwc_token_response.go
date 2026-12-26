package openai

import "encoding/json"

// ScopePresent distinguishes an omitted scope (retain the existing grant)
// from an explicit empty/null scope. Preserve that distinction in the durable
// refresh receipt so a restart cannot reinterpret a reduced grant.
func (t *TokenResponse) UnmarshalJSON(data []byte) error {
	type response TokenResponse
	var value response
	decoded := struct {
		*response
		EarliestRefreshAt json.RawMessage `json:"earliest_refresh_at"`
	}{response: &value}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if raw := decoded.EarliestRefreshAt; len(raw) != 0 && string(raw) != "null" {
		if json.Unmarshal(raw, &value.EarliestRefreshAt) != nil {
			// The optional schedule has no fixed published encoding. Retain its
			// raw value rather than losing a replacement refresh token on decode.
			value.EarliestRefreshAt = string(raw)
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	_, value.ScopePresent = fields["scope"]
	*t = TokenResponse(value)
	return nil
}

func (t TokenResponse) MarshalJSON() ([]byte, error) {
	type response TokenResponse
	if !t.ScopePresent {
		return json.Marshal(response(t))
	}
	return json.Marshal(struct {
		response
		Scope string `json:"scope"`
	}{response: response(t), Scope: t.Scope})
}
