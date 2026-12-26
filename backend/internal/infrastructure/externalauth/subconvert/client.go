package subconvert

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/google/wire"
)

const (
	maxResponseBytes   = 1 << 20
	maxNDJSONLineBytes = 256 << 10
	requestTimeout     = 20 * time.Minute
	cancelTimeout      = 5 * time.Second
	maxChallengeTTL    = 24 * time.Hour
	maxChallengeIDLen  = 512
	sessionClientID    = "no2api-authguard"
)

var (
	errInvalidEndpoint  = errors.New("external authorization endpoint is invalid")
	errInvalidKey       = errors.New("external authorization service key is invalid")
	errRequestFailed    = errors.New("external authorization service unavailable")
	errResponseInvalid  = errors.New("external authorization response is invalid")
	errResponseTooBig   = errors.New("external authorization response is too large")
	errRedirect         = errors.New("external authorization redirects are not allowed")
	errResultIncomplete = errors.New("external authorization result is incomplete")
	errInvalidChallenge = errors.New("external authorization challenge is invalid")
	errCancelInvalid    = errors.New("external authorization cancellation response is invalid")
)

type ipResolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

type dialContextFunc func(context.Context, string, string) (net.Conn, error)

// Client is the narrow machine-to-machine adapter for the external login
// service. The service performs the browser/OAuth work; this client only sends
// one bounded request and receives the resulting OAuth credentials.
type Client struct {
	resolver  ipResolver
	dial      dialContextFunc
	tlsConfig *tls.Config
}

func NewClient() *Client {
	dialer := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	return &Client{resolver: net.DefaultResolver, dial: dialer.DialContext}
}

var ProviderSet = wire.NewSet(
	NewClient,
	wire.Bind(new(authguard.Authorizer), new(*Client)),
)

func (c *Client) Authorize(
	ctx context.Context,
	cfg authguard.StoredSettings,
	key string,
	login authguard.Login,
) (authguard.ExternalResult, error) {
	base, err := normalizeEndpoint(cfg.EndpointURL, cfg.AllowPrivate)
	if err != nil {
		return authguard.ExternalResult{}, err
	}
	if key == "" || len(key) > 4096 || strings.ContainsAny(key, "\x00\r\n") {
		return authguard.ExternalResult{}, errInvalidKey
	}
	profile, err := authguard.NormalizeOAuthProfile(login.OAuthProfile)
	if err != nil {
		return authguard.ExternalResult{}, errResponseInvalid
	}
	if profile == authguard.OAuthProfileSIWC {
		if err := authguard.ValidateSIWCSession(login.SIWCSession); err != nil {
			return authguard.ExternalResult{}, errResponseInvalid
		}
		request := requestWire{
			Action:            "start",
			Email:             login.Email,
			AuthMode:          "password_2fa",
			Password:          login.Password,
			MFASecret:         login.TOTPSecret,
			AuthorizationMode: "oauth",
			OAuthProfile:      authguard.OAuthProfileSIWC,
			ResultMode:        authguard.SIWCResultMode,
			OAuthSession: &siwcSessionWire{
				SessionID:        login.SIWCSession.SessionID,
				AuthorizationURL: login.SIWCSession.AuthorizationURL,
				RedirectURI:      login.SIWCSession.RedirectURI,
			},
			AccountID: login.ExpectedWorkspaceID,
		}
		raw, err := json.Marshal(request)
		if err != nil || len(raw) > maxResponseBytes {
			return authguard.ExternalResult{}, errResponseInvalid
		}
		return c.doSIWC(ctx, base, key, cfg.AllowPrivate, raw, login.SIWCSession)
	}
	request := requestWire{
		Action:            "start",
		Email:             login.Email,
		AuthMode:          "password_2fa",
		Password:          login.Password,
		MFASecret:         login.TOTPSecret,
		AuthorizationMode: "oauth",
		AccountID:         login.ExpectedWorkspaceID,
	}
	raw, err := json.Marshal(request)
	if err != nil || len(raw) > maxResponseBytes {
		return authguard.ExternalResult{}, errResponseInvalid
	}
	response, err := c.do(ctx, base, key, cfg.AllowPrivate, raw)
	if err != nil {
		return authguard.ExternalResult{}, err
	}
	credentials := normalizeCredentials(response)
	if _, ok := credentials["access_token"]; !ok {
		return authguard.ExternalResult{}, errResultIncomplete
	}
	if _, ok := credentials["refresh_token"]; !ok {
		return authguard.ExternalResult{}, errResultIncomplete
	}
	if _, ok := credentials["id_token"]; !ok {
		return authguard.ExternalResult{}, errResultIncomplete
	}
	return authguard.ExternalResult{Credentials: credentials}, nil
}

type errorWire struct {
	Retryable bool   `json:"retryable"`
	Code      string `json:"code"`
}

type errorEnvelope struct {
	Code  string          `json:"code"`
	Error json.RawMessage `json:"error"`
}

type requestWire struct {
	Action            string           `json:"action"`
	Email             string           `json:"email"`
	AuthMode          string           `json:"auth_mode"`
	Password          string           `json:"password"`
	MFASecret         string           `json:"mfa_secret"`
	AuthorizationMode string           `json:"authorization_mode"`
	OAuthProfile      string           `json:"oauth_profile,omitempty"`
	ResultMode        string           `json:"result_mode,omitempty"`
	OAuthSession      *siwcSessionWire `json:"oauth_session,omitempty"`
	AccountID         string           `json:"account_id,omitempty"`
}

type siwcSessionWire struct {
	SessionID        string `json:"session_id"`
	AuthorizationURL string `json:"authorization_url"`
	RedirectURI      string `json:"redirect_uri"`
}

type cancelRequestWire struct {
	Action      string `json:"action"`
	ChallengeID string `json:"challenge_id"`
}

type cancelResponseWire struct {
	Status string    `json:"status"`
	Code   string    `json:"code"`
	Error  errorWire `json:"error"`
}

type challengeWire struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	ExpiresIn int64  `json:"expires_in"`
}

func normalizeCredentials(input map[string]any) map[string]any {
	result := make(map[string]any, 4)
	for _, key := range []string{
		"access_token", "refresh_token", "id_token", "client_id",
	} {
		if value, ok := input[key].(string); ok && strings.TrimSpace(value) != "" {
			result[key] = strings.TrimSpace(value)
		}
	}
	return result
}

type resultEnvelope struct {
	Status            string         `json:"status"`
	AuthorizationMode string         `json:"authorization_mode"`
	OAuthProfile      string         `json:"oauth_profile"`
	ResultMode        string         `json:"result_mode"`
	SessionID         string         `json:"session_id"`
	CallbackURL       string         `json:"callback_url"`
	Credential        map[string]any `json:"credential"`
	Error             errorWire      `json:"error"`
	Challenge         *challengeWire `json:"challenge"`
}

type ndjsonEvent struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// hasForbiddenSIWCPayloadField rejects token-bearing callback envelopes even
// when a remote worker hides them under credential/data/result nesting. The
// callback-only contract has no token fields; silently discarding one would
// make a misconfigured worker look successful.
func hasForbiddenSIWCPayloadField(raw json.RawMessage) bool {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return true
	}
	var walk func(any) bool
	walk = func(node any) bool {
		switch item := node.(type) {
		case map[string]any:
			for key, nested := range item {
				switch strings.ToLower(strings.TrimSpace(key)) {
				case "access_token", "refresh_token", "id_token", "codex", "web_session":
					return true
				}
				if walk(nested) {
					return true
				}
			}
		case []any:
			for _, nested := range item {
				if walk(nested) {
					return true
				}
			}
		}
		return false
	}
	return walk(value)
}

func (c *Client) do(ctx context.Context, target *url.URL, key string, allowPrivate bool, body []byte) (map[string]any, error) {
	requestContext, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, errInvalidEndpoint
	}
	request.Header.Set("Accept", "application/x-ndjson")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Authorization-Service-Key", key)
	request.Header.Set("X-Session-Studio-Client", sessionClientID)

	client := c.httpClient(target, allowPrivate)
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return nil, errRedirect
		}
		// A lost response is deliberately not retried: the external service may
		// have completed OAuth even though this caller did not receive it.
		return nil, &authguard.ExternalError{Reason: "service_unavailable"}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
		if readErr != nil {
			return nil, &authguard.ExternalError{Reason: "service_unavailable"}
		}
		if len(raw) > maxResponseBytes {
			return nil, errResponseTooBig
		}
		return nil, responseError(response.StatusCode, raw)
	}

	limited := &io.LimitedReader{R: response.Body, N: maxResponseBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), maxNDJSONLineBytes)
	for scanner.Scan() {
		if limited.N <= 0 {
			return nil, errResponseTooBig
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var event ndjsonEvent
		if json.Unmarshal(line, &event) != nil {
			if limited.N <= 0 {
				return nil, errResponseTooBig
			}
			return nil, errResponseInvalid
		}
		if event.Type == "progress" {
			continue
		}
		if event.Type != "result" {
			return nil, errResponseInvalid
		}
		var result resultEnvelope
		if json.Unmarshal(event.Payload, &result) != nil {
			return nil, errResponseInvalid
		}
		switch strings.ToLower(strings.TrimSpace(result.Status)) {
		case "completed":
			if result.AuthorizationMode != "oauth" {
				return nil, errResponseInvalid
			}
			if credentialType, ok := result.Credential["type"].(string); !ok || credentialType != "codex" {
				return nil, errResponseInvalid
			}
			return result.Credential, nil
		case "challenge_required":
			external := &authguard.ExternalError{Reason: challengeReason(result.Challenge)}
			if challenge := normalizeChallenge(result.Challenge); challenge != nil {
				external.Challenge = challenge
			}
			return nil, external
		case "failed", "error":
			return nil, resultError(result.Error)
		default:
			return nil, errResponseInvalid
		}
	}
	if err := scanner.Err(); err != nil {
		if strings.Contains(err.Error(), "token too long") {
			return nil, errResponseTooBig
		}
		return nil, &authguard.ExternalError{Reason: "service_unavailable"}
	}
	if limited.N <= 0 {
		return nil, errResponseTooBig
	}
	return nil, errResponseInvalid
}

// doSIWC consumes the callback-only SIWC result. The callback is deliberately
// returned as an opaque string to the OAuth owner; this adapter never calls it
// and never treats callback fields as access/refresh/id tokens.
func (c *Client) doSIWC(
	ctx context.Context,
	target *url.URL,
	key string,
	allowPrivate bool,
	body []byte,
	session *authguard.SIWCSession,
) (authguard.ExternalResult, error) {
	requestContext, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return authguard.ExternalResult{}, errInvalidEndpoint
	}
	request.Header.Set("Accept", "application/x-ndjson")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Authorization-Service-Key", key)
	request.Header.Set("X-Session-Studio-Client", sessionClientID)

	client := c.httpClient(target, allowPrivate)
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return authguard.ExternalResult{}, errRedirect
		}
		return authguard.ExternalResult{}, &authguard.ExternalError{Reason: "service_unavailable"}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
		if readErr != nil {
			return authguard.ExternalResult{}, &authguard.ExternalError{Reason: "service_unavailable"}
		}
		if len(raw) > maxResponseBytes {
			return authguard.ExternalResult{}, errResponseTooBig
		}
		return authguard.ExternalResult{}, responseError(response.StatusCode, raw)
	}

	limited := &io.LimitedReader{R: response.Body, N: maxResponseBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), maxNDJSONLineBytes)
	for scanner.Scan() {
		if limited.N <= 0 {
			return authguard.ExternalResult{}, errResponseTooBig
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var event ndjsonEvent
		if json.Unmarshal(line, &event) != nil {
			return authguard.ExternalResult{}, errResponseInvalid
		}
		if event.Type == "progress" {
			continue
		}
		if event.Type != "result" {
			return authguard.ExternalResult{}, errResponseInvalid
		}
		var result resultEnvelope
		if json.Unmarshal(event.Payload, &result) != nil {
			return authguard.ExternalResult{}, errResponseInvalid
		}
		switch strings.ToLower(strings.TrimSpace(result.Status)) {
		case "callback_ready":
			if hasForbiddenSIWCPayloadField(event.Payload) {
				return authguard.ExternalResult{}, errResponseInvalid
			}
			if result.AuthorizationMode != "" && result.AuthorizationMode != "oauth" ||
				result.OAuthProfile != authguard.OAuthProfileSIWC ||
				result.ResultMode != authguard.SIWCResultMode ||
				result.SessionID == "" || result.SessionID != session.SessionID ||
				result.CallbackURL == "" || authguard.ValidateSIWCCallback(session, result.CallbackURL) != nil {
				return authguard.ExternalResult{}, errResponseInvalid
			}
			return authguard.ExternalResult{
				OAuthProfile: authguard.OAuthProfileSIWC,
				SessionID:    result.SessionID,
				CallbackURL:  result.CallbackURL,
			}, nil
		case "challenge_required":
			external := &authguard.ExternalError{Reason: challengeReason(result.Challenge)}
			if challenge := normalizeChallenge(result.Challenge); challenge != nil {
				external.Challenge = challenge
			}
			return authguard.ExternalResult{}, external
		case "failed", "error":
			return authguard.ExternalResult{}, resultError(result.Error)
		default:
			// A SIWC worker must not turn a token-shaped completed result into a
			// callback result. Token exchange belongs to no2api.
			return authguard.ExternalResult{}, errResponseInvalid
		}
	}
	if err := scanner.Err(); err != nil {
		if strings.Contains(err.Error(), "token too long") {
			return authguard.ExternalResult{}, errResponseTooBig
		}
		return authguard.ExternalResult{}, &authguard.ExternalError{Reason: "service_unavailable"}
	}
	if limited.N <= 0 {
		return authguard.ExternalResult{}, errResponseTooBig
	}
	return authguard.ExternalResult{}, errResponseInvalid
}

func challengeReason(challenge *challengeWire) string {
	if challenge == nil {
		return "additional_verification"
	}
	switch strings.TrimSpace(challenge.Type) {
	case "email_otp":
		return "email_otp_required"
	case "phone_number":
		return "phone_number_required"
	case "phone_otp":
		return "phone_otp_required"
	case "fresh_code_required":
		return "mfa_otp_required"
	default:
		return "additional_verification"
	}
}

func normalizeChallenge(challenge *challengeWire) *authguard.ExternalChallenge {
	if challenge == nil {
		return nil
	}
	id := strings.TrimSpace(challenge.ID)
	if id == "" || len(id) > maxChallengeIDLen || strings.ContainsAny(id, "\x00\r\n") {
		return nil
	}
	maxSeconds := int64(maxChallengeTTL / time.Second)
	if challenge.ExpiresIn <= 0 || challenge.ExpiresIn > maxSeconds {
		return nil
	}
	return &authguard.ExternalChallenge{
		ID:        id,
		ExpiresAt: time.Now().UTC().Add(time.Duration(challenge.ExpiresIn) * time.Second),
	}
}

func resultError(body errorWire) error {
	code := strings.TrimSpace(body.Code)
	// 原生接口未给 relogin_failed 区分可重试性；明确失败后按本地次数上限重试。
	switch code {
	case "relogin_failed":
		return &authguard.ExternalError{Reason: "authorization_failed", Retryable: true}
	case "task_timeout":
		return &authguard.ExternalError{Reason: "upstream_unavailable", Retryable: true}
	}
	reason := normalizeErrorReason(code)
	if reason == "" {
		reason = "authorization_failed"
	}
	return &authguard.ExternalError{Reason: reason, Retryable: body.Retryable &&
		(code == "external_busy" || code == "upstream_unavailable" || code == "authorization_failed")}
}

func normalizeErrorReason(code string) string {
	switch strings.TrimSpace(code) {
	case "security_challenge_required", "security_verification_incomplete",
		"interaction_required", "SIWC_INTERACTION_REQUIRED":
		return "additional_verification"
	case "fresh_code_required":
		return "mfa_otp_required"
	case "external_busy", "upstream_unavailable", "service_key_invalid",
		"invalid_credentials", "additional_verification", "workspace_mismatch",
		"workspace_selection_required", "account_disabled", "workspace_deactivated",
		"authorization_failed":
		return strings.TrimSpace(code)
	default:
		return ""
	}
}

// Cancel asks the same external session endpoint to terminate a pending
// challenge. Only the opaque challenge ID is sent; login credentials never
// enter this request.
func (c *Client) Cancel(
	ctx context.Context,
	cfg authguard.StoredSettings,
	key string,
	challengeID string,
) error {
	base, err := normalizeEndpoint(cfg.EndpointURL, cfg.AllowPrivate)
	if err != nil {
		return err
	}
	if key == "" || len(key) > 4096 || strings.ContainsAny(key, "\x00\r\n") {
		return errInvalidKey
	}
	id := strings.TrimSpace(challengeID)
	if id == "" || len(id) > maxChallengeIDLen || strings.ContainsAny(id, "\x00\r\n") {
		return errInvalidChallenge
	}
	body, err := json.Marshal(cancelRequestWire{Action: "cancel", ChallengeID: id})
	if err != nil {
		return errCancelInvalid
	}
	requestContext, cancel := context.WithTimeout(ctx, cancelTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, base.String(), bytes.NewReader(body))
	if err != nil {
		return errInvalidEndpoint
	}
	// Cancellation is the same relogin POST contract as authorization; only
	// the action/body differ. Keep the existing NDJSON accept/client headers.
	request.Header.Set("Accept", "application/x-ndjson")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Authorization-Service-Key", key)
	request.Header.Set("X-Session-Studio-Client", sessionClientID)

	client := c.httpClient(base, cfg.AllowPrivate)
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return errRedirect
		}
		return &authguard.ExternalError{Reason: "service_unavailable"}
	}
	defer func() { _ = response.Body.Close() }()
	// Authentication and transport failures are fixed local reasons and do not
	// need the remote body. This also prevents arbitrary response text leaking.
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return &authguard.ExternalError{Reason: "service_key_invalid"}
	}
	if response.StatusCode >= http.StatusInternalServerError {
		return &authguard.ExternalError{Reason: "service_unavailable"}
	}
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if readErr != nil {
		return &authguard.ExternalError{Reason: "service_unavailable"}
	}
	if len(raw) > maxResponseBytes {
		return errResponseTooBig
	}
	var result cancelResponseWire
	if json.Unmarshal(raw, &result) != nil {
		return errCancelInvalid
	}
	// Studio-compatible cancellation errors are nested under error.code;
	// route-level errors may still expose a top-level code.
	code := strings.TrimSpace(result.Error.Code)
	if code == "" {
		code = strings.TrimSpace(result.Code)
	}
	if response.StatusCode == http.StatusOK && result.Status == "cancelled" {
		return nil
	}
	if response.StatusCode == http.StatusGone && code == "challenge_expired" {
		return nil
	}
	if response.StatusCode == http.StatusConflict &&
		(code == "already_completed" || code == "already_terminal") {
		return nil
	}
	return errCancelInvalid
}

func responseError(status int, raw []byte) error {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return &authguard.ExternalError{Reason: "service_key_invalid"}
	}
	var envelope errorEnvelope
	if json.Unmarshal(raw, &envelope) != nil {
		return &authguard.ExternalError{Reason: "service_unavailable"}
	}
	body := errorWire{Code: envelope.Code}
	// Studio 返回结构化 error；路由鉴权错误则是顶层 code + error 文本。
	// 只读代码，不解析或返回文本。
	if len(envelope.Error) > 0 && envelope.Error[0] == '{' {
		if json.Unmarshal(envelope.Error, &body) != nil {
			return errResponseInvalid
		}
	}
	reason := strings.TrimSpace(body.Code)
	switch reason {
	case "external_busy":
		return &authguard.ExternalError{Reason: "external_busy", Retryable: true}
	case "upstream_unavailable":
		return &authguard.ExternalError{Reason: "upstream_unavailable", Retryable: true}
	case "service_key_invalid":
		return &authguard.ExternalError{Reason: reason}
	case "invalid_credentials", "additional_verification", "workspace_mismatch",
		"workspace_selection_required", "account_disabled", "workspace_deactivated":
		return &authguard.ExternalError{Reason: reason}
	case "interaction_required", "SIWC_INTERACTION_REQUIRED":
		return &authguard.ExternalError{Reason: "additional_verification"}
	}
	if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		return &authguard.ExternalError{Reason: "service_unavailable"}
	}
	return &authguard.ExternalError{Reason: "authorization_failed"}
}

func (c *Client) httpClient(base *url.URL, allowPrivate bool) *http.Client {
	resolver := c.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	dial := c.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	transport := &http.Transport{
		Proxy: nil, DisableCompression: true, TLSHandshakeTimeout: 8 * time.Second,
		IdleConnTimeout: 30 * time.Second, MaxIdleConns: 1, MaxIdleConnsPerHost: 1,
		TLSClientConfig: c.clientTLSConfig(base), ForceAttemptHTTP2: true,
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil || host == "" || port == "" {
			return nil, errRequestFailed
		}
		ips, err := resolveAll(ctx, resolver, host)
		if err != nil || len(ips) == 0 {
			return nil, errRequestFailed
		}
		for _, ip := range ips {
			if !allowedEndpointIP(ip, allowPrivate, base.Scheme) {
				return nil, errRequestFailed
			}
		}
		for _, ip := range ips {
			conn, dialErr := dial(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
		}
		return nil, errRequestFailed
	}
	return &http.Client{
		Transport: transport, Timeout: requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}
}

func (c *Client) clientTLSConfig(base *url.URL) *tls.Config {
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: base.Hostname()}
	if c.tlsConfig != nil {
		config = c.tlsConfig.Clone()
		if config.MinVersion == 0 {
			config.MinVersion = tls.VersionTLS12
		}
		if config.ServerName == "" {
			config.ServerName = base.Hostname()
		}
	}
	return config
}

func normalizeEndpoint(raw string, allowPrivate bool) (*url.URL, error) {
	normalized, err := authguard.NormalizeEndpointURL(raw, allowPrivate)
	if err != nil {
		return nil, errInvalidEndpoint
	}
	parsed, err := url.Parse(normalized)
	if err != nil || parsed == nil {
		return nil, errInvalidEndpoint
	}
	host := parsed.Hostname()
	if host == "" || parsed.Port() == "" && strings.Contains(parsed.Host, ":") && net.ParseIP(host) == nil {
		return nil, errInvalidEndpoint
	}
	if ip := net.ParseIP(host); ip != nil && !allowedEndpointIP(ip, allowPrivate, parsed.Scheme) {
		return nil, errInvalidEndpoint
	}
	return parsed, nil
}

func resolveAll(ctx context.Context, resolver ipResolver, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	records, err := resolver.LookupIPAddr(ctx, host)
	if err != nil || len(records) == 0 {
		return nil, errRequestFailed
	}
	ips := make([]net.IP, 0, len(records))
	seen := make(map[string]struct{}, len(records))
	for _, record := range records {
		if record.IP == nil {
			continue
		}
		key := record.IP.String()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		ips = append(ips, record.IP)
	}
	return ips, nil
}

func allowedIP(ip net.IP, allowPrivate bool) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || isMetadataIP(ip) {
		return false
	}
	if !allowPrivate && (ip.IsPrivate() || ip.IsLoopback()) {
		return false
	}
	return true
}

func allowedEndpointIP(ip net.IP, allowPrivate bool, scheme string) bool {
	if !allowedIP(ip, allowPrivate) {
		return false
	}
	if scheme == "http" {
		return ip.IsPrivate() || ip.IsLoopback()
	}
	return true
}

func isMetadataIP(ip net.IP) bool {
	ip = ip.To4()
	return ip != nil &&
		(ip.Equal(net.IPv4(169, 254, 169, 254)) ||
			ip.Equal(net.IPv4(100, 100, 100, 200)))
}
