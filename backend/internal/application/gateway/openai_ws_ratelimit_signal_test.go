package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	appbilling "github.com/DR-lin-eng/sub2api-no2api/internal/application/billing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"

	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/nilcontract"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type openAIWSRateLimitSignalRepo struct {
	stubOpenAIAccountRepo
	rateLimitCalls      []time.Time
	modelRateLimitCalls []string
	modelResetAt        time.Time
	updateExtra         []map[string]any
}

type openAICodexSnapshotAsyncRepo struct {
	stubOpenAIAccountRepo
	updateExtraCh chan map[string]any
	rateLimitCh   chan time.Time
}

func (r *openAIWSRateLimitSignalRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	r.rateLimitCalls = append(r.rateLimitCalls, resetAt)
	return nil
}

func (r *openAIWSRateLimitSignalRepo) SetModelRateLimit(_ context.Context, _ int64, scope string, until time.Time, _ ...string) error {
	r.modelRateLimitCalls = append(r.modelRateLimitCalls, scope)
	r.modelResetAt = until
	return nil
}

func (r *openAIWSRateLimitSignalRepo) SaveOpenAIUsageSnapshot(ctx context.Context, target gatewayprotocol.OpenAIUsageSnapshotTarget, updates map[string]any) (bool, error) {
	return true, r.UpdateExtra(ctx, target.AccountID, updates)
}

func (r *openAIWSRateLimitSignalRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	copied := make(map[string]any, len(updates))
	for k, v := range updates {
		copied[k] = v
	}
	r.updateExtra = append(r.updateExtra, copied)
	return nil
}

func (r *openAICodexSnapshotAsyncRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	if r.rateLimitCh != nil {
		r.rateLimitCh <- resetAt
	}
	return nil
}

func (r *openAICodexSnapshotAsyncRepo) SaveOpenAIUsageSnapshot(ctx context.Context, target gatewayprotocol.OpenAIUsageSnapshotTarget, updates map[string]any) (bool, error) {
	return true, r.UpdateExtra(ctx, target.AccountID, updates)
}

func (r *openAICodexSnapshotAsyncRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	if r.updateExtraCh != nil {
		copied := make(map[string]any, len(updates))
		for k, v := range updates {
			copied[k] = v
		}
		r.updateExtraCh <- copied
	}
	return nil
}

func TestOpenAIGatewayService_Forward_WSv2ErrorEventUsageLimitPersistsRateLimit(t *testing.T) {

	resetAt := time.Now().Add(2 * time.Hour).Unix()
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade websocket failed: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()

		var req map[string]any
		if err := conn.ReadJSON(&req); err != nil {
			t.Errorf("read ws request failed: %v", err)
			return
		}
		_ = conn.WriteJSON(map[string]any{
			"type": "error",
			"error": map[string]any{
				"code":      "rate_limit_exceeded",
				"type":      "usage_limit_reached",
				"message":   "The usage limit has been reached",
				"resets_at": resetAt,
			},
		})
	}))
	defer wsServer.Close()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "unit-test-agent/1.0")

	upstream := &testutil.HttpUpstreamRecorder{
		Resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"resp_http_should_not_run"}`)),
		},
	}

	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true

	account := domain.Account{
		ID:          501,
		Name:        "openai-ws-rate-limit-event",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": wsServer.URL,
		},
		Extra: map[string]any{
			"responses_websockets_v2_enabled": true,
		},
	}
	repo := &openAIWSRateLimitSignalRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []domain.Account{account}}}
	rateSvc := appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	svc := &OpenAIGatewayService{
		accountRepo:      repo,
		rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](rateSvc),
		httpUpstream:     upstream,
		cache:            &stubGatewayCache{},
		cfg:              cfg,
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
	}

	body := []byte(`{"model":"gpt-5.1","stream":false,"input":[{"type":"input_text","text":"hello"}]}`)
	result, err := svc.Forward(context.Background(), c, &account, body)
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Nil(t, upstream.LastReq, "WS 限流 error event 不应回退到同账号 HTTP")
	require.Len(t, repo.rateLimitCalls, 1)
	require.WithinDuration(t, time.Unix(resetAt, 0), repo.rateLimitCalls[0], 2*time.Second)
}

func TestOpenAIGatewayService_Forward_WSv2Handshake429PersistsRateLimit(t *testing.T) {

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-codex-primary-used-percent", "100")
		w.Header().Set("x-codex-primary-reset-after-seconds", "7200")
		w.Header().Set("x-codex-primary-window-minutes", "10080")
		w.Header().Set("x-codex-secondary-used-percent", "3")
		w.Header().Set("x-codex-secondary-reset-after-seconds", "1800")
		w.Header().Set("x-codex-secondary-window-minutes", "300")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_exceeded","message":"rate limited"}}`))
	}))
	defer server.Close()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "unit-test-agent/1.0")

	upstream := &testutil.HttpUpstreamRecorder{
		Resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"resp_http_should_not_run"}`)),
		},
	}

	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true

	account := domain.Account{
		ID:          502,
		Name:        "openai-ws-rate-limit-handshake",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": server.URL,
		},
		Extra: map[string]any{
			"responses_websockets_v2_enabled": true,
		},
	}
	repo := &openAIWSRateLimitSignalRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []domain.Account{account}}}
	rateSvc := appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	svc := &OpenAIGatewayService{
		accountRepo:      repo,
		rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](rateSvc),
		httpUpstream:     upstream,
		cache:            &stubGatewayCache{},
		cfg:              cfg,
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
	}

	body := []byte(`{"model":"gpt-5.1","stream":false,"input":[{"type":"input_text","text":"hello"}]}`)
	result, err := svc.Forward(context.Background(), c, &account, body)
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Nil(t, upstream.LastReq, "WS 握手 429 不应回退到同账号 HTTP")
	require.Len(t, repo.rateLimitCalls, 1)
	require.Empty(t, repo.updateExtra, "API Key 不继承中转上游的 Codex 用量快照")
	require.WithinDuration(t, time.Now().Add(appscheduler.DefaultRateLimit429CooldownSeconds*time.Second), repo.rateLimitCalls[0], 2*time.Second)
}

func TestOpenAIGatewayService_Forward_WSv2Handshake502RecordsModelTransient(t *testing.T) {

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-request-id", "req-ws-502")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"type":"server_error","message":"bad gateway"}}`))
	}))
	defer server.Close()

	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	account := domain.Account{
		ID:          504,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": server.URL},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}
	svc := &OpenAIGatewayService{
		cfg:              cfg,
		rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](appscheduler.NewRateLimitService(transientCooldownAccountRepo{}, nil, cfg, nil, nil)),
		httpUpstream:     &testutil.HttpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
	}
	body := []byte(`{"model":"gpt-5.5","stream":false,"input":"hello"}`)

	for range 2 {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
		c.Request.Header.Set("User-Agent", "unit-test-agent/1.0")
		result, err := svc.Forward(context.Background(), c, &account, body)
		require.Error(t, err)
		require.Nil(t, result)
	}

	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(&account, "gpt-5.5"))
}

func TestOpenAIGatewayService_Forward_CodexPrewarmRateLimits429ReturnsFailoverWithLocalBlock(t *testing.T) {

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	cfg := newOpenAIWSV2TestConfig()
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	oversizedPreamble := []byte(`{"type":"rate_limits","padding":"` +
		strings.Repeat("x", appbilling.OpenAIStreamPreOutputBufferLimit) + `"}`)
	captureConn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.completed","response":{"id":"resp_prewarm_429","model":"gpt-5.5","usage":{"input_tokens":0,"output_tokens":0}}}`),
		[]byte(`{"type":"rate_limits","rate_limits":[{"name":"codex","remaining":0}]}`),
		oversizedPreamble,
		[]byte(`{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"rate limit exceeded"}}`),
	}}
	pool := openaiws.NewOpenAIWSConnPool(cfg)
	pool.SetClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn})

	account := domain.Account{
		ID:          505,
		Name:        "codex-prewarm-rate-limit",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token"},
		Extra:       map[string]any{domain.CodexPrewarmContinuationExtraKey: true},
	}
	repo := &openAIWSRateLimitSignalRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []domain.Account{account}}}
	svc := &OpenAIGatewayService{
		accountRepo:      repo,
		rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)),
		httpUpstream:     &testutil.HttpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		cfg:              cfg,
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}

	result, err := svc.Forward(
		context.Background(),
		c,
		&account,
		[]byte(`{"model":"gpt-5.5","stream":true,"input":[{"type":"message","role":"user","content":"hello"}]}`),
	)

	require.Nil(t, result)
	var failoverErr *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	require.Empty(t, rec.Body.Bytes(), "rate_limits preamble and account 429 must not reach the client before failover")
	require.Len(t, captureConn.writes, 2, "empty prewarm and business request must both be sent")
	require.Len(t, repo.rateLimitCalls, 1)
	require.Empty(t, repo.modelRateLimitCalls)
	require.True(t, svc.IsOpenAIAccountRuntimeBlocked(&account))
}

func TestOpenAIGatewayService_CodexPrewarmTerminalFailureFailsOverBeforeBusinessWrite(t *testing.T) {
	for _, tc := range []struct {
		name       string
		statusCode int
		event      string
	}{
		{
			name:       "rate limited",
			statusCode: http.StatusTooManyRequests,
			event:      `{"type":"response.failed","response":{"id":"resp_prewarm_failed","error":{"status_code":429,"code":"rate_limit_exceeded","message":"limited"}}}`,
		},
		{
			name:       "numeric error",
			statusCode: http.StatusTooManyRequests,
			event:      `{"type":"error","error":{"status_code":429,"message":"limited"}}`,
		},
		{
			name:       "numeric envelope",
			statusCode: http.StatusTooManyRequests,
			event:      `{"type":"error","status":429,"error":{"message":"limited"}}`,
		},
		{
			name:       "bad gateway",
			statusCode: http.StatusBadGateway,
			event:      `{"type":"response.failed","response":{"id":"resp_prewarm_failed","error":{"status_code":502,"code":"server_error","message":"bad gateway"}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newOpenAIWSV2TestConfig()
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			captureConn := &openAIWSCaptureConn{events: [][]byte{[]byte(tc.event)}}
			pool := openaiws.NewOpenAIWSConnPool(cfg)
			pool.SetClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn})
			account := domain.Account{
				ID:          507,
				Platform:    domain.PlatformOpenAI,
				Type:        domain.AccountTypeOAuth,
				Status:      domain.StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{"access_token": "oauth-token"},
				Extra:       map[string]any{domain.CodexPrewarmContinuationExtraKey: true},
			}
			repo := &openAIWSRateLimitSignalRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []domain.Account{account}}}
			svc := &OpenAIGatewayService{
				accountRepo:      repo,
				rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)),
				httpUpstream:     &testutil.HttpUpstreamRecorder{},
				cache:            &stubGatewayCache{},
				cfg:              cfg,
				openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
				toolCorrector:    NewCodexToolCorrector(),
				openaiWSPool:     pool,
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")

			result, err := svc.Forward(context.Background(), c, &account, []byte(`{"model":"gpt-5.5","stream":false,"input":"hello"}`))
			require.Error(t, err)
			require.Nil(t, result)
			var failoverErr *domain.UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, tc.statusCode, failoverErr.StatusCode)
			require.Len(t, captureConn.writes, 1, "failed prewarm must not send the business request on the same account")
			if tc.statusCode == http.StatusTooManyRequests {
				require.Len(t, repo.rateLimitCalls, 1)
				require.True(t, svc.IsOpenAIAccountRuntimeBlocked(&account))
			}
			require.Empty(t, rec.Body.Bytes())
		})
	}
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_ErrorEventUsageLimitPersistsRateLimit(t *testing.T) {

	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	resetAt := time.Now().Add(90 * time.Minute).Unix()
	captureConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"error","error":{"code":"rate_limit_exceeded","type":"usage_limit_reached","message":"The usage limit has been reached","resets_at":PLACEHOLDER}}`),
		},
	}
	captureConn.events[0] = []byte(strings.ReplaceAll(string(captureConn.events[0]), "PLACEHOLDER", strconv.FormatInt(resetAt, 10)))
	captureDialer := &openAIWSCaptureDialer{conn: captureConn}
	pool := openaiws.NewOpenAIWSConnPool(cfg)
	pool.SetClientDialerForTest(captureDialer)

	account := domain.Account{
		ID:          503,
		Name:        "openai-ingress-rate-limit",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key": "sk-test",
		},
		Extra: map[string]any{
			"responses_websockets_v2_enabled": true,
		},
	}
	repo := &openAIWSRateLimitSignalRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []domain.Account{account}}}
	rateSvc := appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	svc := &OpenAIGatewayService{
		accountRepo:      repo,
		rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](rateSvc),
		httpUpstream:     &testutil.HttpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		cfg:              cfg,
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}

	serverErrCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "unit-test-agent/1.0")
		ginCtx.Request = req

		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		msgType, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
			serverErrCh <- io.ErrUnexpectedEOF
			return
		}

		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, &account, "sk-test", firstMessage, nil)
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	err = clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","stream":false}`))
	cancelWrite()
	require.NoError(t, err)

	select {
	case serverErr := <-serverErrCh:
		require.Error(t, serverErr)
		var failoverErr *domain.UpstreamFailoverError
		require.ErrorAs(t, serverErr, &failoverErr)
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
		require.Len(t, repo.rateLimitCalls, 1)
		require.WithinDuration(t, time.Unix(resetAt, 0), repo.rateLimitCalls[0], 2*time.Second)
	case <-time.After(5 * time.Second):
		t.Fatal("等待 ingress websocket 结束超时")
	}
}

type codex429IngressHarness struct {
	service   *OpenAIGatewayService
	client    *coderws.Conn
	serverErr <-chan error
	repo      *openAIWSRateLimitSignalRepo
	account   *domain.Account
}

func startCodex429IngressHarness(t *testing.T, prewarm bool, events ...[]byte) *codex429IngressHarness {
	t.Helper()

	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	captureConn := &openAIWSCaptureConn{events: events}
	pool := openaiws.NewOpenAIWSConnPool(cfg)
	pool.SetClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn})
	account := &domain.Account{
		ID:          506,
		Name:        "codex-ingress-rate-limit",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token"},
		Extra: map[string]any{
			domain.CodexPrewarmContinuationExtraKey:        prewarm,
			"openai_oauth_responses_websockets_v2_enabled": true,
		},
	}
	repo := &openAIWSRateLimitSignalRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []domain.Account{*account}}}
	svc := &OpenAIGatewayService{
		accountRepo:      repo,
		rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)),
		httpUpstream:     &testutil.HttpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		cfg:              cfg,
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}

	serverErrCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		recorder := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(recorder)
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
		ginCtx.Request = req

		readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
		msgType, firstMessage, readErr := conn.Read(readCtx)
		cancelRead()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
			serverErrCh <- io.ErrUnexpectedEOF
			return
		}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "oauth-token", firstMessage, nil)
	}))
	t.Cleanup(wsServer.Close)

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientConn.CloseNow() })

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	err = clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.5","stream":true}`))
	cancelWrite()
	require.NoError(t, err)

	return &codex429IngressHarness{service: svc, client: clientConn, serverErr: serverErrCh, repo: repo, account: account}
}

type wsFailurePolicyRecorder struct {
	GatewayRateLimitPolicy
	statuses []int
}

func (p *wsFailurePolicyRecorder) HandleUpstreamError(_ context.Context, _ *domain.Account, status int, _ http.Header, _ []byte, _ ...string) bool {
	p.statuses = append(p.statuses, status)
	return false
}

func TestWSQuotaCanFailoverOnlyBeforeExecution(t *testing.T) {
	require.True(t, openAIWSQuotaCanFailover([]byte(`{"type":"error","status_code":429}`)))
	require.False(t, openAIWSQuotaCanFailover([]byte(`{"type":"error","status_code":429,"usage":{"input_tokens":1}}`)))
	require.False(t, openAIWSQuotaCanFailover([]byte(`{"type":"error","status_code":429,"output":[{"type":"function_call","name":"f"}]}`)))
}

func TestWSTerminalAccountSignals(t *testing.T) {
	for _, tc := range []struct {
		event string
		want  []int
	}{
		{`{"type":"response.failed","response":{"error":{"status_code":529}}}`, []int{529}},
		{`{"type":"response.failed","response":{"error":{"status":401,"code":"invalid_api_key"}}}`, []int{401}},
		{`{"type":"response.failed","response":{"error":{"status":403,"code":"workspace_disabled"}}}`, []int{403}},
		{`{"type":"response.failed","response":{"error":{"status":403,"code":"permission_denied"}}}`, nil},
		{`{"type":"response.failed","response":{"error":{"message":"invalid_api_key"}}}`, nil},
		{`{"type":"error","status":401,"error":{"code":"invalid_api_key"}}`, nil},
	} {
		svc, account, _, _ := newHTTPWSSessionFlowFixture(t)
		spy := &wsFailurePolicyRecorder{GatewayRateLimitPolicy: appscheduler.NewRateLimitService(&openAIWSRateLimitSignalRepo{}, nil, nil, nil, nil)}
		svc.rateLimitService = spy
		svc.handleOpenAIWSFailure(t.Context(), account, "gpt-5", nil, []byte(tc.event))
		require.Equal(t, tc.want, spy.statuses, tc.event)
	}
}

func TestWSQuotaEventDoesNotReuseHandshakeWindow(t *testing.T) {
	headers := make(http.Header)
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "21600")
	headers.Set("x-codex-primary-window-minutes", "300")
	account := &domain.Account{ID: 501, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
	for _, tc := range []struct {
		model string
		want  time.Duration
	}{
		{"gpt-5.5", 2 * time.Hour},
		{"gpt-5.3-codex-spark", 6 * time.Hour},
	} {
		repo := &openAIWSRateLimitSignalRepo{}
		svc := &OpenAIGatewayService{rateLimitService: appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)}
		svc.handleOpenAIWSFailure(t.Context(), account, tc.model, headers,
			[]byte(`{"type":"response.failed","response":{"error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}}`))
		require.Empty(t, repo.rateLimitCalls)
		require.Equal(t, []string{tc.model}, repo.modelRateLimitCalls)
		require.WithinDuration(t, time.Now().Add(tc.want), repo.modelResetAt, 2*time.Second)
	}
}

func TestWSIngress429RecordsOnceWithoutChangingDelivery(t *testing.T) {
	delta := []byte(`{"type":"response.output_text.delta","response_id":"resp_limit","delta":"hello"}`)
	bare := []byte(`{"type":"error","error":{"code":"rate_limit_exceeded"}}`)
	failed := []byte(`{"type":"response.failed","response":{"id":"resp_limit","error":{"status_code":429,"code":"rate_limit_exceeded"}}}`)
	codeOnly := []byte(`{"type":"response.failed","response":{"id":"resp_limit","error":{"code":"rate_limit_exceeded"}}}`)
	withReset := []byte(`{"type":"response.failed","response":{"id":"resp_limit","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}}`)
	bareWithReset := []byte(`{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}`)
	retryOnly := []byte(`{"type":"response.failed","response":{"id":"resp_limit","error":{"code":"rate_limit_exceeded","headers":{"retry-after":"10"}}}}`)
	bare60 := []byte(`{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":60}}`)
	reset60 := []byte(`{"type":"response.failed","response":{"id":"resp_limit","error":{"code":"rate_limit_exceeded","resets_in_seconds":60}}}`)
	retry7200 := []byte(`{"type":"response.failed","response":{"id":"resp_limit","error":{"code":"rate_limit_exceeded","headers":{"retry-after":"7200"}}}}`)
	for _, tc := range []struct {
		name         string
		prewarm      bool
		events       [][]byte
		modelLimited bool
		clearPending bool
	}{
		{"no prewarm", false, [][]byte{failed}, false, false},
		{"semantic code", true, [][]byte{codeOnly}, false, false},
		{"after output", true, [][]byte{delta, failed}, false, false},
		{"paired errors", false, [][]byte{delta, bare, failed}, false, false},
		{"reset in terminal only", false, [][]byte{delta, bare, withReset}, true, false},
		{"retry hint does not replace reset", false, [][]byte{delta, bareWithReset, retryOnly}, true, false},
		{"reset60 then retry7200", false, [][]byte{delta, bare60, retry7200}, true, false},
		{"reset7200 then reset60", false, [][]byte{delta, bareWithReset, reset60}, true, false},
		{"completed clears bare error", false, [][]byte{delta, bareWithReset, []byte(`{"type":"response.completed","response":{"id":"resp_limit","status":"completed"}}`)}, false, true},
		{"done clears bare error", false, [][]byte{delta, bareWithReset, []byte(`{"type":"response.done","response":{"id":"resp_limit","status":"completed"}}`)}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startCodex429IngressHarness(t, tc.prewarm, tc.events...)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			for _, event := range tc.events {
				_, frame, err := h.client.Read(ctx)
				require.NoError(t, err)
				require.JSONEq(t, string(event), string(frame))
			}
			require.NoError(t, h.client.Close(coderws.StatusNormalClosure, "done"))
			select {
			case err := <-h.serverErr:
				require.NoError(t, err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.modelLimited {
				require.Empty(t, h.repo.rateLimitCalls)
				require.Equal(t, []string{"gpt-5.5"}, h.repo.modelRateLimitCalls)
				require.WithinDuration(t, time.Now().Add(2*time.Hour), h.repo.modelResetAt, 2*time.Second)
				return
			}
			if tc.clearPending {
				require.Empty(t, h.repo.rateLimitCalls)
				require.Empty(t, h.repo.modelRateLimitCalls)
				return
			}
			require.Len(t, h.repo.rateLimitCalls, 1)
			require.Empty(t, h.repo.modelRateLimitCalls)
			require.True(t, h.service.IsOpenAIAccountRuntimeBlocked(h.account))
		})
	}
}

func TestWSIngress429KeepsModelResetBeforeFailover(t *testing.T) {
	h := startCodex429IngressHarness(t, true, []byte(`{"type":"response.failed","response":{"id":"resp_limit","error":{"status_code":429,"type":"usage_limit_reached","resets_in_seconds":7200}}}`))
	select {
	case err := <-h.serverErr:
		var failure *domain.UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, http.StatusTooManyRequests, failure.StatusCode)
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for ingress 429 failover timed out")
	}
	require.Empty(t, h.repo.rateLimitCalls)
	require.Equal(t, []string{"gpt-5.5"}, h.repo.modelRateLimitCalls)
	require.WithinDuration(t, time.Now().Add(2*time.Hour), h.repo.modelResetAt, 2*time.Second)
	require.False(t, h.service.IsOpenAIAccountRuntimeBlocked(h.account))
}

func TestWSIngressBareStatus429BeforeOutputFailsOverOnce(t *testing.T) {
	h := startCodex429IngressHarness(t, true, []byte(`{"type":"error","error":{"status_code":429}}`))
	select {
	case err := <-h.serverErr:
		var failure *domain.UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, http.StatusTooManyRequests, failure.StatusCode)
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for bare 429 failover timed out")
	}
	require.Len(t, h.repo.rateLimitCalls, 1)
	require.Empty(t, h.repo.modelRateLimitCalls)
}

func TestHTTPWSFailed429NoReplay(t *testing.T) {
	const failed = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}}`
	for _, stream := range []string{"true", "false"} {
		t.Run("stream="+stream, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(failed)
			svc, account, _, upstream := newHTTPWSSessionFlowFixture(t, conn)
			repo := &openAIWSRateLimitSignalRepo{}
			svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
			c, rec := newHTTPWSSessionFlowContext()
			result, err := svc.Forward(t.Context(), c, account, []byte(`{"model":"gpt-5.6","stream":`+stream+`,"store":false,"input":"hello"}`))
			require.NoError(t, err)
			require.Len(t, conn.writes, 1)
			require.Empty(t, upstream.Requests)
			require.NotNil(t, result)
			require.Equal(t, "response.failed", result.UpstreamTerminalEvent)
			require.Contains(t, rec.Body.String(), "rate_limit_exceeded")
			require.Empty(t, repo.rateLimitCalls)
			require.Equal(t, []string{gjson.GetBytes(conn.writes[0], "model").Str}, repo.modelRateLimitCalls)
			require.WithinDuration(t, time.Now().Add(2*time.Hour), repo.modelResetAt, 2*time.Second)
		})
	}
}

func runWSHTTPBridge429Case(t *testing.T, turn int, stream string, writeErr func([]byte) error) (*openAIWSRateLimitSignalRepo, [][]byte, error) {
	t.Helper()
	const request = `{"type":"response.create","model":"gpt-5","input":"hi"}`
	svc, account, _, upstream := newHTTPWSSessionFlowFixture(t)
	c, _ := newHTTPWSSessionFlowContext()
	upstream.Resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}
	repo := &openAIWSRateLimitSignalRepo{}
	svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	writes := make([][]byte, 0, 3)
	_, err := svc.proxyOpenAIWSHTTPBridgeTurn(t.Context(), c, account, "fixture", []byte(request), len(request),
		"gpt-5", "", "", "", "", turn, func(frame []byte) error {
			writes = append(writes, append([]byte(nil), frame...))
			if writeErr != nil {
				return writeErr(frame)
			}
			return nil
		})
	return repo, writes, err
}

func TestWSHTTPBridge429RecordedBeforeAndAfterOutput(t *testing.T) {
	const delta = `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
	const bare = `data: {"type":"error","error":{"code":"rate_limit_exceeded"}}` + "\n\n"
	const failed = `data: {"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}}` + "\n\n"
	const bareWithReset = `data: {"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}` + "\n\n"
	const failedWithoutReset = `data: {"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded"}}}` + "\n\n"
	for _, tc := range []struct {
		name       string
		stream     string
		wantFail   bool
		wantReset  bool
		wantWrites int
	}{
		{"before_output", failed, true, true, 0},
		{"after_output", delta + bare + failed, false, true, 2},
		{"bare_reset_then_terminal", delta + bareWithReset + failedWithoutReset, false, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, writes, err := runWSHTTPBridge429Case(t, 1, tc.stream, nil)
			var failure *domain.UpstreamFailoverError
			if tc.wantFail {
				require.ErrorAs(t, err, &failure)
			} else {
				require.NotErrorAs(t, err, &failure)
			}
			require.Len(t, writes, tc.wantWrites)
			if tc.wantWrites > 0 {
				require.Equal(t, "response.output_text.delta", gjson.GetBytes(writes[0], "type").String())
				require.Equal(t, "response.failed", gjson.GetBytes(writes[1], "type").String())
				require.Equal(t, "resp_limit", gjson.GetBytes(writes[1], "response.id").String())
				require.Equal(t, tc.wantReset, gjson.GetBytes(writes[1], "response.error.resets_in_seconds").Exists())
			}
			require.Empty(t, repo.rateLimitCalls)
			require.Equal(t, []string{"gpt-5"}, repo.modelRateLimitCalls)
			require.WithinDuration(t, time.Now().Add(2*time.Hour), repo.modelResetAt, 2*time.Second)
		})
	}
}

func TestWSHTTPBridge429NoMessageOnlyReplay(t *testing.T) {
	const message = `{"type":"error","error":{"message":"rate_limit"}}`
	repo, writes, err := runWSHTTPBridge429Case(t, 2, "data: "+message+"\n\n", nil)
	var failure *domain.UpstreamFailoverError
	require.NotErrorAs(t, err, &failure)
	require.NotEmpty(t, writes)
	require.Empty(t, repo.rateLimitCalls)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestWSPassthrough429PairedErrorsOncePerTurn(t *testing.T) {
	upstream := newStagedPassthroughConn()
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
	repo := &openAIWSRateLimitSignalRepo{}
	svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server, done := startPassthroughLifecycleServer(t, ctx, svc, passthroughLifecycleAccount())
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	for i, id := range []string{"resp_first", "resp_second"} {
		if i > 0 {
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"again"}`)))
		}
		requirePassthroughUpstreamWrite(t, upstream, time.Second)
		for _, frame := range []string{
			`{"type":"response.output_text.delta","response_id":"` + id + `","delta":"partial"}`,
			`{"type":"error","error":{"code":"rate_limit_exceeded"}}`,
			`{"type":"response.failed","response":{"id":"` + id + `","error":{"code":"rate_limit_exceeded"}}}`,
		} {
			upstream.Send(frame)
			_, _, err := client.Read(ctx)
			require.NoError(t, err)
		}
	}
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.Len(t, repo.rateLimitCalls, 2)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestWSPassthroughBareStatus429BeforeOutputFailsOverOnce(t *testing.T) {
	upstream := newStagedPassthroughConn()
	repo := &openAIWSRateLimitSignalRepo{}
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
	svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server, done := startPassthroughLifecycleServer(t, ctx, svc, passthroughLifecycleAccount())
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	requirePassthroughUpstreamWrite(t, upstream, time.Second)

	upstream.Send(`{"type":"error","error":{"status_code":429}}`)
	select {
	case err := <-done:
		var failure *domain.UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, http.StatusTooManyRequests, failure.StatusCode)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.Len(t, repo.rateLimitCalls, 1)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestWSHTTPBridge429KeepsLongestModelResetAcrossOutput(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","response_id":"resp_limit","delta":"partial"}`
	const bare60 = `{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":60}}`
	const bare7200 = `{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}`
	const failedRetry60 = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded","headers":{"retry-after":"60"}}}}`
	const failedRetry7200 = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded","headers":{"retry-after":"7200"}}}}`
	for _, tc := range []struct {
		name   string
		stream string
	}{
		{"reset60_then_retry7200", "data: " + delta + "\n\ndata: " + bare60 + "\n\ndata: " + failedRetry7200 + "\n\n"},
		{"reset7200_then_retry60", "data: " + delta + "\n\ndata: " + bare7200 + "\n\ndata: " + failedRetry60 + "\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, writes, err := runWSHTTPBridge429Case(t, 1, tc.stream, nil)
			require.NoError(t, err)
			require.Len(t, writes, 2)
			require.Equal(t, "response.output_text.delta", gjson.GetBytes(writes[0], "type").String())
			require.Equal(t, "partial", gjson.GetBytes(writes[0], "delta").String())
			require.Equal(t, "response.failed", gjson.GetBytes(writes[1], "type").String())
			require.Equal(t, "resp_limit", gjson.GetBytes(writes[1], "response.id").String())
			require.Empty(t, repo.rateLimitCalls)
			require.Equal(t, []string{"gpt-5"}, repo.modelRateLimitCalls)
			require.WithinDuration(t, time.Now().Add(2*time.Hour), repo.modelResetAt, 2*time.Second)
		})
	}
}

func TestWSPassthrough429ClearsPendingLimitOnSuccessTerminal(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","response_id":"resp_limit","delta":"partial"}`
	const bare = `{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}`
	for _, tc := range []struct {
		name     string
		terminal string
	}{
		{"completed", "response.completed"},
		{"done", "response.done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := newStagedPassthroughConn()
			repo := &openAIWSRateLimitSignalRepo{}
			svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
			svc.rateLimitService = appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			server, done := startPassthroughLifecycleServer(t, ctx, svc, passthroughLifecycleAccount())
			defer server.Close()
			client := dialPassthroughLifecycleClient(t, server)
			defer func() { _ = client.CloseNow() }()
			requirePassthroughUpstreamWrite(t, upstream, time.Second)

			terminal := `{"type":"` + tc.terminal + `","response":{"id":"resp_limit","status":"completed"}}`
			for _, want := range []string{delta, bare, terminal} {
				upstream.Send(want)
				_, got, err := client.Read(ctx)
				require.NoError(t, err)
				require.JSONEq(t, want, string(got))
			}
			require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.Empty(t, repo.rateLimitCalls)
			require.Empty(t, repo.modelRateLimitCalls)
		})
	}
}

func TestWSHTTPBridge429RetainsPendingModelResetOnTerminalEdgeCases(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","response_id":"resp_limit","delta":"partial"}`
	const bare7200 = `{"type":"error","error":{"code":"rate_limit_exceeded","resets_in_seconds":7200}}`
	const bareNoReset = `{"type":"error","error":{"code":"rate_limit_exceeded"}}`
	const failedNoReset = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed","error":{"code":"rate_limit_exceeded"}}}`
	const failedEmpty = `{"type":"response.failed","response":{"id":"resp_limit","status":"failed"}}`
	for _, tc := range []struct {
		name       string
		streamTail string
		writeError bool
	}{
		{"continuous_bare_then_failed", bare7200 + "\n\ndata: " + bareNoReset + "\n\ndata: " + failedNoReset + "\n\n", false},
		{"empty_failed_terminal", bare7200 + "\n\ndata: " + failedEmpty + "\n\n", false},
		{"client_write_timeout", bare7200 + "\n\ndata: " + failedNoReset + "\n\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := "data: " + delta + "\n\ndata: " + tc.streamTail
			repo, writes, err := runWSHTTPBridge429Case(t, 1, stream, func(frame []byte) error {
				if tc.writeError && gjson.GetBytes(frame, "type").String() == "response.failed" {
					return context.DeadlineExceeded
				}
				return nil
			})
			if tc.writeError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.NotEmpty(t, writes)
			require.Equal(t, "response.output_text.delta", gjson.GetBytes(writes[0], "type").String())
			require.Equal(t, "partial", gjson.GetBytes(writes[0], "delta").String())
			require.Len(t, repo.modelRateLimitCalls, 1)
			require.Equal(t, "gpt-5", repo.modelRateLimitCalls[0])
			require.Empty(t, repo.rateLimitCalls)
			require.WithinDuration(t, time.Now().Add(2*time.Hour), repo.modelResetAt, 2*time.Second)
		})
	}
}

func TestWSHTTPBridgeSecondTurnNumeric429FailoverOnly(t *testing.T) {
	const event = `{"type":"error","status":429,"error":{"message":"limited"}}`
	const requestTurn = 2
	repo, writes, err := runWSHTTPBridge429Case(t, requestTurn, "data: "+event+"\n\n", nil)
	var failoverErr *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	require.Empty(t, writes)
	require.Len(t, repo.rateLimitCalls, 1)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestOpenAIGatewayService_IngressCodexRateLimitsPreamble429IsHiddenForFailover(t *testing.T) {
	harness := startCodex429IngressHarness(t, true,
		[]byte(`{"type":"rate_limits","rate_limits":[{"name":"codex","remaining":0}]}`),
		[]byte(`{"type":"response.failed","response":{"id":"resp_ingress_429","error":{"status_code":429,"code":"rate_limit_exceeded","message":"limited"}}}`),
	)

	select {
	case serverErr := <-harness.serverErr:
		var failoverErr *domain.UpstreamFailoverError
		require.ErrorAs(t, serverErr, &failoverErr)
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for ingress 429 failover timed out")
	}

	readCtx, cancelRead := context.WithTimeout(context.Background(), time.Second)
	_, payload, readErr := harness.client.Read(readCtx)
	cancelRead()
	require.Error(t, readErr)
	require.Empty(t, payload, "buffered rate_limits and response.failed 429 must not reach the client")
	require.Len(t, harness.repo.rateLimitCalls, 1)
	require.Empty(t, harness.repo.modelRateLimitCalls)
	require.True(t, harness.service.IsOpenAIAccountRuntimeBlocked(harness.account))
}

func TestOpenAIGatewayService_IngressOversizedRateLimitsPreamble429IsHiddenForFailover(t *testing.T) {
	oversizedPreamble := []byte(`{"type":"rate_limits","padding":"` +
		strings.Repeat("x", appbilling.OpenAIStreamPreOutputBufferLimit) + `"}`)
	harness := startCodex429IngressHarness(t, true,
		oversizedPreamble,
		[]byte(`{"type":"response.failed","response":{"id":"resp_ingress_oversized_429","error":{"status_code":429,"code":"rate_limit_exceeded","message":"limited"}}}`),
	)

	select {
	case serverErr := <-harness.serverErr:
		var failoverErr *domain.UpstreamFailoverError
		require.ErrorAs(t, serverErr, &failoverErr)
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for oversized ingress 429 failover timed out")
	}

	readCtx, cancelRead := context.WithTimeout(context.Background(), time.Second)
	_, payload, readErr := harness.client.Read(readCtx)
	cancelRead()
	require.Error(t, readErr)
	require.Empty(t, payload, "oversized rate_limits preamble and 429 must not reach the client")
	require.Len(t, harness.repo.rateLimitCalls, 1)
	require.Empty(t, harness.repo.modelRateLimitCalls)
	require.True(t, harness.service.IsOpenAIAccountRuntimeBlocked(harness.account))
}

func TestOpenAIGatewayService_IngressCodexRateLimitsPreambleFlushesBeforeBusinessFrames(t *testing.T) {
	harness := startCodex429IngressHarness(t, true,
		[]byte(`{"type":"rate_limits","rate_limits":[{"name":"codex","remaining":9}]}`),
		[]byte(`{"type":"response.created","response":{"id":"resp_ingress_ok","model":"gpt-5.5"}}`),
		[]byte(`{"type":"response.completed","response":{"id":"resp_ingress_ok","model":"gpt-5.5","usage":{"input_tokens":1,"output_tokens":1}}}`),
	)

	for _, wantType := range []string{"rate_limits", "response.created", "response.completed"} {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
		_, payload, err := harness.client.Read(readCtx)
		cancelRead()
		require.NoError(t, err)
		require.Equal(t, wantType, strings.TrimSpace(gjson.GetBytes(payload, "type").String()))
	}
	require.NoError(t, harness.client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case serverErr := <-harness.serverErr:
		require.NoError(t, serverErr)
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for ingress success shutdown timed out")
	}
}

func TestOpenAIGatewayService_UpdateCodexUsageSnapshot_ExhaustedSnapshotDoesNotSetRateLimit(t *testing.T) {
	repo := &openAICodexSnapshotAsyncRepo{
		updateExtraCh: make(chan map[string]any, 1),
		rateLimitCh:   make(chan time.Time, 1),
	}
	svc := &OpenAIGatewayService{accountRepo: repo, codexSnapshotThrottle: NewAccountWriteThrottle(time.Minute)}
	snapshot := &gatewayprotocol.OpenAICodexUsageSnapshot{
		PrimaryUsedPercent:         ptrFloat64WS(100),
		PrimaryResetAfterSeconds:   ptrIntWS(3600),
		PrimaryWindowMinutes:       ptrIntWS(10080),
		SecondaryUsedPercent:       ptrFloat64WS(12),
		SecondaryResetAfterSeconds: ptrIntWS(1200),
		SecondaryWindowMinutes:     ptrIntWS(300),
	}
	svc.updateCodexUsageSnapshot(t.Context(), &domain.Account{ID: 601, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}, snapshot)

	select {
	case updates := <-repo.updateExtraCh:
		require.Equal(t, 100.0, updates["codex_7d_used_percent"])
	case <-time.After(2 * time.Second):
		t.Fatal("等待 codex 快照落库超时")
	}

	select {
	case resetAt := <-repo.rateLimitCh:
		t.Fatalf("不应因仅写入快照而生成运行时限流时间: %v", resetAt)
	case <-time.After(2 * time.Second):
	}
}

func TestOpenAIGatewayService_UpdateCodexUsageSnapshot_NonExhaustedSnapshotDoesNotSetRateLimit(t *testing.T) {
	repo := &openAICodexSnapshotAsyncRepo{
		updateExtraCh: make(chan map[string]any, 1),
		rateLimitCh:   make(chan time.Time, 1),
	}
	svc := &OpenAIGatewayService{accountRepo: repo, codexSnapshotThrottle: NewAccountWriteThrottle(time.Minute)}
	snapshot := &gatewayprotocol.OpenAICodexUsageSnapshot{
		PrimaryUsedPercent:         ptrFloat64WS(94),
		PrimaryResetAfterSeconds:   ptrIntWS(3600),
		PrimaryWindowMinutes:       ptrIntWS(10080),
		SecondaryUsedPercent:       ptrFloat64WS(22),
		SecondaryResetAfterSeconds: ptrIntWS(1200),
		SecondaryWindowMinutes:     ptrIntWS(300),
	}
	svc.updateCodexUsageSnapshot(t.Context(), &domain.Account{ID: 602, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}, snapshot)

	select {
	case <-repo.updateExtraCh:
	case <-time.After(2 * time.Second):
		t.Fatal("等待 codex 快照落库超时")
	}

	select {
	case resetAt := <-repo.rateLimitCh:
		t.Fatalf("不应写入运行时限流时间: %v", resetAt)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestOpenAIGatewayService_UpdateCodexUsageSnapshot_ThrottlesExtraWrites(t *testing.T) {
	repo := &openAICodexSnapshotAsyncRepo{
		updateExtraCh: make(chan map[string]any, 2),
	}
	svc := &OpenAIGatewayService{
		accountRepo:           repo,
		codexSnapshotThrottle: NewAccountWriteThrottle(time.Hour),
	}
	snapshot := &gatewayprotocol.OpenAICodexUsageSnapshot{
		PrimaryUsedPercent:         ptrFloat64WS(94),
		PrimaryResetAfterSeconds:   ptrIntWS(3600),
		PrimaryWindowMinutes:       ptrIntWS(10080),
		SecondaryUsedPercent:       ptrFloat64WS(22),
		SecondaryResetAfterSeconds: ptrIntWS(1200),
		SecondaryWindowMinutes:     ptrIntWS(300),
	}

	svc.updateCodexUsageSnapshot(context.Background(), &domain.Account{ID: 777, Platform: domain.PlatformOpenAI}, snapshot)
	svc.updateCodexUsageSnapshot(context.Background(), &domain.Account{ID: 777, Platform: domain.PlatformOpenAI}, snapshot)

	select {
	case <-repo.updateExtraCh:
	case <-time.After(2 * time.Second):
		t.Fatal("等待第一次 codex 快照落库超时")
	}

	select {
	case updates := <-repo.updateExtraCh:
		t.Fatalf("unexpected second codex snapshot write: %v", updates)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestOpenAIGatewayService_UpdateCodexUsageSnapshot_PersistsQuotaBoundaryTransitions(t *testing.T) {
	repo := &openAICodexSnapshotAsyncRepo{
		updateExtraCh: make(chan map[string]any, 8),
	}
	svc := &OpenAIGatewayService{
		accountRepo:           repo,
		codexSnapshotThrottle: NewAccountWriteThrottle(time.Hour),
	}

	snapshot := func(primary, secondary float64) *gatewayprotocol.OpenAICodexUsageSnapshot {
		return &gatewayprotocol.OpenAICodexUsageSnapshot{
			PrimaryUsedPercent:         ptrFloat64WS(primary),
			PrimaryResetAfterSeconds:   ptrIntWS(3600),
			PrimaryWindowMinutes:       ptrIntWS(300),
			SecondaryUsedPercent:       ptrFloat64WS(secondary),
			SecondaryResetAfterSeconds: ptrIntWS(86400),
			SecondaryWindowMinutes:     ptrIntWS(10080),
		}
	}
	snapshot5h := func(used float64) *gatewayprotocol.OpenAICodexUsageSnapshot {
		return &gatewayprotocol.OpenAICodexUsageSnapshot{
			PrimaryUsedPercent:       ptrFloat64WS(used),
			PrimaryResetAfterSeconds: ptrIntWS(3600),
			PrimaryWindowMinutes:     ptrIntWS(300),
		}
	}
	snapshot7d := func(used float64) *gatewayprotocol.OpenAICodexUsageSnapshot {
		return &gatewayprotocol.OpenAICodexUsageSnapshot{
			SecondaryUsedPercent:       ptrFloat64WS(used),
			SecondaryResetAfterSeconds: ptrIntWS(86400),
			SecondaryWindowMinutes:     ptrIntWS(10080),
		}
	}
	receive := func() map[string]any {
		t.Helper()
		select {
		case updates := <-repo.updateExtraCh:
			return updates
		case <-time.After(2 * time.Second):
			t.Fatal("等待 codex 快照落库超时")
			return nil
		}
	}
	assertNoWrite := func() {
		t.Helper()
		select {
		case updates := <-repo.updateExtraCh:
			t.Fatalf("节流窗口内不应重复写入 codex 快照: %v", updates)
		case <-time.After(100 * time.Millisecond):
		}
	}

	// 初始样本建立两个窗口的非满额状态。
	svc.updateCodexUsageSnapshot(context.Background(), &domain.Account{ID: 778, Platform: domain.PlatformOpenAI}, snapshot(90, 90))
	receive()

	// 任一窗口首次跨过 100% 都必须绕过普通写节流。
	svc.updateCodexUsageSnapshot(context.Background(), &domain.Account{ID: 778, Platform: domain.PlatformOpenAI}, snapshot(100, 100))
	require.Equal(t, 100.0, receive()["codex_5h_used_percent"])

	// 相同状态仍保留普通节流和并发去重。
	svc.updateCodexUsageSnapshot(context.Background(), &domain.Account{ID: 778, Platform: domain.PlatformOpenAI}, snapshot(100, 100))
	assertNoWrite()

	// 单窗输入只更新 5h；7d 的满额状态不能被清成未知/未满额。
	svc.updateCodexUsageSnapshot(context.Background(), &domain.Account{ID: 778, Platform: domain.PlatformOpenAI}, snapshot5h(99))
	require.Equal(t, 99.0, receive()["codex_5h_used_percent"])
	svc.updateCodexUsageSnapshot(context.Background(), &domain.Account{ID: 778, Platform: domain.PlatformOpenAI}, snapshot7d(99))
	require.Equal(t, 99.0, receive()["codex_7d_used_percent"])

	// 7d 恢复后再次跨过 100% 也必须绕过普通写节流。
	svc.updateCodexUsageSnapshot(context.Background(), &domain.Account{ID: 778, Platform: domain.PlatformOpenAI}, snapshot7d(100))
	require.Equal(t, 100.0, receive()["codex_7d_used_percent"])
}

func TestOpenAIGatewayService_UpdateCodexUsageSnapshot_CustomThreshold(t *testing.T) {
	repo := &openAICodexSnapshotAsyncRepo{updateExtraCh: make(chan map[string]any, 8)}
	svc := &OpenAIGatewayService{accountRepo: repo, codexSnapshotThrottle: NewAccountWriteThrottle(time.Hour)}
	account := &domain.Account{ID: 900, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Extra: map[string]any{"auto_pause_5h_threshold": 0.9, "auto_pause_7d_threshold": 0.8}}
	send := func(minutes int, used float64, write bool) {
		t.Helper()
		svc.updateCodexUsageSnapshot(t.Context(), account, &gatewayprotocol.OpenAICodexUsageSnapshot{
			PrimaryWindowMinutes: &minutes, PrimaryUsedPercent: &used,
		})
		select {
		case <-repo.updateExtraCh:
			require.True(t, write, "重复观测应被节流")
		case <-time.After(150 * time.Millisecond):
			require.False(t, write, "阈值变化应立即写入")
		}
	}
	send(300, 89, true)
	send(300, 90, true)
	send(300, 90, false)
	send(10080, 80, true)
	send(300, 89, true)
	send(10080, 79, true)
	send(300, 88, false)
}

func ptrFloat64WS(v float64) *float64 { return &v }

func ptrIntWS(v int) *int { return &v }

func TestOpenAIGatewayService_GetSchedulableAccount_ExhaustedCodexExtraDoesNotSetRateLimit(t *testing.T) {
	resetAt := time.Now().Add(6 * 24 * time.Hour)
	account := domain.Account{
		ID:          701,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Extra: map[string]any{
			"codex_7d_used_percent": 100.0,
			"codex_7d_reset_at":     resetAt.UTC().Format(time.RFC3339),
		},
	}
	repo := &openAICodexExtraListRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []domain.Account{account}}, rateLimitCh: make(chan time.Time, 1)}
	svc := &OpenAIGatewayService{accountRepo: repo}

	fresh, err := svc.GetSchedulableAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, fresh)
	require.Nil(t, fresh.RateLimitResetAt)
	select {
	case persisted := <-repo.rateLimitCh:
		t.Fatalf("不应将已耗尽的 codex extra 提升为运行时限流状态: %v", persisted)
	case <-time.After(2 * time.Second):
	}
}

type openAICodexExtraListRepo struct {
	stubOpenAIAccountRepo
	rateLimitCh chan time.Time
}

func (r *openAICodexExtraListRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	if r.rateLimitCh != nil {
		r.rateLimitCh <- resetAt
	}
	return nil
}

func (r *openAICodexExtraListRepo) ListWithFilters(_ context.Context, params pagination.PaginationParams, platform, accountType, status, search string, groupID int64, privacyMode string) ([]domain.Account, *pagination.PaginationResult, error) {
	_ = platform
	_ = accountType
	_ = status
	_ = search
	_ = groupID
	_ = privacyMode
	return r.accounts, &pagination.PaginationResult{Total: int64(len(r.accounts)), Page: params.Page, PageSize: params.PageSize}, nil
}
