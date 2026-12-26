package authguard

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

const (
	OAuthProfileCodex = "codex"
	OAuthProfileSIWC  = "siwc"
	SIWCResultMode    = "callback"

	SIWCAuthorizationURL = "https://auth.openai.com/api/accounts/authorize"
	SIWCResource         = "https://api.openai.com/v1"
	SIWCRequiredScope    = "chatgpt.tokens.use.direct"
	SIWCDynamicClientID  = "dynamic_agent_client"
	maxSIWCURLBytes      = 32 * 1024
)

var siwcRequiredScopes = []string{
	"openid", "profile", "email", "offline_access", "resource.invoke", SIWCRequiredScope,
}

var (
	ErrInvalidOAuthProfile = errors.New("invalid oauth profile")
	ErrSIWCSessionRequired = errors.New("siwc oauth session is required")
	ErrInvalidSIWCSession  = errors.New("siwc oauth session is invalid")
	ErrInvalidSIWCCallback = errors.New("siwc oauth callback is invalid")
)

// SIWCSession is the OAuth transaction owned by no2api. The authorization
// service receives this value only after no2api has created and bound it to a
// pending job; it is intentionally not accepted from a decoded Login payload.
type SIWCSession struct {
	SessionID        string `json:"session_id"`
	AuthorizationURL string `json:"authorization_url"`
	RedirectURI      string `json:"redirect_uri"`
}

// SIWCSessionOwner keeps OAuth transaction ownership in no2api. The external
// login worker only receives the bounded authorization URL and returns a
// callback; it never receives a verifier or exchanges tokens.
type SIWCSessionOwner interface {
	StartSIWC(context.Context, *int64, *domain.Account, string) (*SIWCSession, error)
	ExchangeSIWC(context.Context, string, string, *int64) (map[string]any, error)
}

// NormalizeOAuthProfile keeps the legacy empty/codex path compatible while
// making the SIWC branch explicit. Profile names are protocol values, so case
// variants are rejected instead of silently selecting another flow.
func NormalizeOAuthProfile(profile string) (string, error) {
	switch strings.TrimSpace(profile) {
	case "":
		return OAuthProfileCodex, nil
	case OAuthProfileCodex, OAuthProfileSIWC:
		return strings.TrimSpace(profile), nil
	default:
		return "", ErrInvalidOAuthProfile
	}
}

// ResolveOAuthProfile derives an omitted profile from the persisted account.
// Existing SIWC grants must not silently fall back to the Codex path, while a
// new registration without a profile retains the legacy Codex default.
func ResolveOAuthProfile(login Login, account *domain.Account) (string, error) {
	profileText := strings.TrimSpace(login.OAuthProfile)
	if profileText == "" {
		if account != nil && account.IsOpenAISIWC() {
			return OAuthProfileSIWC, nil
		}
		return OAuthProfileCodex, nil
	}
	profile, err := NormalizeOAuthProfile(profileText)
	if err != nil {
		return "", err
	}
	if account != nil && account.IsOpenAISIWC() != (profile == OAuthProfileSIWC) {
		return "", ErrInvalidOAuthProfile
	}
	return profile, nil
}

// ValidateSIWCSession validates the complete authorization URL before it is
// sent to the external login worker. This is the trust boundary: the worker
// may navigate only to the fixed OpenAI authorization route, with the exact
// resource, SIWC scope, PKCE, state, nonce and loopback redirect selected by
// no2api.
func ValidateSIWCSession(session *SIWCSession) error {
	if session == nil {
		return ErrSIWCSessionRequired
	}
	if !validOpaque(session.SessionID, 512) {
		return ErrInvalidSIWCSession
	}
	if len(session.AuthorizationURL) > maxSIWCURLBytes || len(session.RedirectURI) > maxSIWCURLBytes ||
		strings.TrimSpace(session.AuthorizationURL) == "" ||
		strings.TrimSpace(session.RedirectURI) == "" {
		return ErrInvalidSIWCSession
	}

	authorization, err := url.Parse(session.AuthorizationURL)
	if err != nil || authorization == nil || authorization.Scheme != "https" ||
		authorization.Host != "auth.openai.com" || authorization.User != nil ||
		authorization.Path != "/api/accounts/authorize" ||
		authorization.EscapedPath() != "/api/accounts/authorize" || authorization.Fragment != "" {
		return ErrInvalidSIWCSession
	}
	query, err := url.ParseQuery(authorization.RawQuery)
	if err != nil {
		return ErrInvalidSIWCSession
	}
	clientID, ok := singleSIWCQueryValue(query, "client_id")
	if !ok || !validSIWCClientID(clientID) {
		return ErrInvalidSIWCSession
	}
	responseType, ok := singleSIWCQueryValue(query, "response_type")
	if !ok || responseType != "code" {
		return ErrInvalidSIWCSession
	}
	hostID, ok := singleSIWCQueryValue(query, "ext_agent_host_id")
	if !ok || len(hostID) > 200 || !validSIWCHostID(hostID) {
		return ErrInvalidSIWCSession
	}
	for _, name := range []string{
		"client_id", "agent_name_hint", "ext_agent_host_id", "response_type", "redirect_uri", "resource", "scope",
		"state", "nonce", "code_challenge", "code_challenge_method",
		"id_token_hint", "login_hint", "prompt", "force_reconsent",
	} {
		if values, present := query[name]; present && len(values) != 1 {
			return ErrInvalidSIWCSession
		}
	}
	agentHint, hasAgentHint := query["agent_name_hint"]
	if clientID == SIWCDynamicClientID {
		if !hasAgentHint || len(agentHint) != 1 || !validOpaque(agentHint[0], 256) {
			return ErrInvalidSIWCSession
		}
	} else if hasAgentHint {
		return ErrInvalidSIWCSession
	}
	resource, ok := singleSIWCQueryValue(query, "resource")
	if !ok || resource != SIWCResource {
		return ErrInvalidSIWCSession
	}
	scope, ok := singleSIWCQueryValue(query, "scope")
	if !ok || !hasRequiredSIWCScopes(scope) {
		return ErrInvalidSIWCSession
	}
	for _, name := range []string{"state", "nonce", "code_challenge", "code_challenge_method"} {
		value, ok := singleSIWCQueryValue(query, name)
		if !ok || !validOpaque(value, 4096) {
			return ErrInvalidSIWCSession
		}
		if name == "code_challenge_method" && value != "S256" {
			return ErrInvalidSIWCSession
		}
		if name == "state" || name == "nonce" {
			if len(value) < 16 {
				return ErrInvalidSIWCSession
			}
		}
		if name == "code_challenge" && (len(value) != 43 || !validBase64URL(value)) {
			return ErrInvalidSIWCSession
		}
	}
	redirect, ok := singleSIWCQueryValue(query, "redirect_uri")
	if !ok || redirect != session.RedirectURI || !validLoopbackRedirect(redirect) {
		return ErrInvalidSIWCSession
	}
	return nil
}

// ValidateSIWCCallback accepts only a callback for the same loopback route and
// state as the authorization transaction. It never performs an HTTP request;
// token exchange remains the no2api OAuth owner's responsibility.
func ValidateSIWCCallback(session *SIWCSession, callbackURL string) error {
	if ValidateSIWCSession(session) != nil || strings.TrimSpace(callbackURL) == "" {
		return ErrInvalidSIWCCallback
	}
	authorization, _ := url.Parse(session.AuthorizationURL)
	authorizationQuery, _ := url.ParseQuery(authorization.RawQuery)
	expectedState, ok := singleSIWCQueryValue(authorizationQuery, "state")
	if !ok {
		return ErrInvalidSIWCCallback
	}

	callback, err := url.Parse(callbackURL)
	if len(callbackURL) > maxSIWCURLBytes || err != nil || callback == nil || callback.Scheme != "http" ||
		callback.Host != "127.0.0.1:"+redirectPort(session.RedirectURI) ||
		callback.User != nil || callback.Fragment != "" {
		return ErrInvalidSIWCCallback
	}
	if callback.EscapedPath() != mustEscapedPath(session.RedirectURI) {
		return ErrInvalidSIWCCallback
	}
	query, err := url.ParseQuery(callback.RawQuery)
	if err != nil {
		return ErrInvalidSIWCCallback
	}
	for _, name := range []string{
		"code", "state", "error", "error_description", "error_uri", "client_id",
		"redirect_uri", "resource", "scope", "nonce", "code_challenge",
		"code_challenge_method",
	} {
		if values, present := query[name]; present && len(values) != 1 {
			return ErrInvalidSIWCCallback
		}
	}
	code, ok := singleSIWCQueryValue(query, "code")
	if !ok || !validOpaque(code, maxSIWCURLBytes) {
		return ErrInvalidSIWCCallback
	}
	state, ok := singleSIWCQueryValue(query, "state")
	if !ok || state != expectedState {
		return ErrInvalidSIWCCallback
	}
	if _, present := query["error"]; present {
		return ErrInvalidSIWCCallback
	}
	callbackClientIDs := query["client_id"]
	if len(callbackClientIDs) > 1 {
		return ErrInvalidSIWCCallback
	}
	if authorizationClientID, ok := singleSIWCQueryValue(authorizationQuery, "client_id"); ok {
		if authorizationClientID == SIWCDynamicClientID {
			if len(callbackClientIDs) != 1 || !sharedopenai.IsSIWCIssuedClientID(callbackClientIDs[0]) {
				return ErrInvalidSIWCCallback
			}
		} else if len(callbackClientIDs) == 1 && callbackClientIDs[0] != authorizationClientID {
			return ErrInvalidSIWCCallback
		}
	}
	return nil
}

func validSIWCClientID(value string) bool {
	return value == SIWCDynamicClientID || sharedopenai.IsSIWCIssuedClientID(value)
}

func validSIWCHostID(value string) bool {
	return sharedopenai.ValidateSIWCHostID(value) == nil
}

func validBase64URL(value string) bool {
	if value == "" || len(value) > 1024 {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func singleSIWCQueryValue(query url.Values, name string) (string, bool) {
	values, ok := query[name]
	if !ok || len(values) != 1 || strings.TrimSpace(values[0]) == "" {
		return "", false
	}
	return values[0], true
}

func hasRequiredSIWCScopes(scope string) bool {
	seen := make(map[string]struct{}, len(siwcRequiredScopes))
	for _, item := range strings.Fields(scope) {
		if _, ok := seen[item]; ok {
			return false
		}
		seen[item] = struct{}{}
	}
	for _, required := range siwcRequiredScopes {
		if _, ok := seen[required]; !ok {
			return false
		}
	}
	return true
}

func validOpaque(value string, max int) bool {
	return value != "" && len(value) <= max && strings.TrimSpace(value) == value &&
		!strings.ContainsAny(value, "\x00\r\n")
}

func validLoopbackRedirect(raw string) bool {
	return sharedopenai.ValidateSIWCRedirectURI(raw) == nil
}

func redirectPort(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil {
		return ""
	}
	return parsed.Port()
}

func mustEscapedPath(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil {
		return ""
	}
	return parsed.EscapedPath()
}
