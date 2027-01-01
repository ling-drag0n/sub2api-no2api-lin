package gateway

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

const (
	openAIOAuthCodexZstdLevel                     = 3
	openAIOAuthCodexZstdMaxConcurrency            = 4
	openAIOAuthCodexMinBodySize                   = 2 << 10
	openAIOAuthCodexMaxBodySize                   = 32 << 20
	openAIOAuthCodexCompressionCooldown           = 10 * time.Minute
	openAIOAuthCodexCompressionCooldownMaxEntries = 256
	// CodexRequestCompressionExtraKey is an account-level override used by the
	// virtual Codex client plan. Missing values retain the historical enabled
	// default for OAuth accounts; explicit false is useful when matching a
	// release/profile that does not negotiate request compression.
	CodexRequestCompressionExtraKey = "codex_request_compression_enabled"
)

var openAIOAuthCodexBodyEncoder struct {
	sync.Once
	encoder *zstd.Encoder
	err     error
}

// codexCompressionCooldowns keeps per-service origin/path cooldowns after an
// explicit zstd rejection. The bounded map avoids retaining arbitrary relay
// origins indefinitely while the mutex makes concurrent requests safe.
type codexCompressionCooldowns struct {
	mu      sync.Mutex
	entries map[string]time.Time
}

func (s *OpenAIGatewayService) newOpenAIHTTPUpstreamRequest(
	ctx context.Context,
	c *gin.Context,
	method string,
	targetURL string,
	account *domain.Account,
	body []byte,
) (*http.Request, error) {
	if account.IsOpenAISIWC() {
		var err error
		compact := strings.HasSuffix(targetURL, "/compact")
		body, err = normalizeOpenAISIWCBody(body, compact, false, account)
		if err != nil {
			return nil, err
		}
		if !compact && c != nil && c.Request != nil && !isOpenAIResponsesLiteHeader(c.GetHeader(gatewayprotocol.ResponsesLiteHeader)) && !activeHTTPToolTurn(c).Restored() {
			body = reduceSIWCHistoryForRequest(c, body)
		}
	} else {
		var err error
		body, err = normalizeCodexPromptCache(body, account, targetURL)
		if err != nil {
			return nil, err
		}
	}
	if err := validateHTTPToolWire(ctx, body, false); err != nil {
		return nil, err
	}
	var err error
	upstreamBody, compressed := body, false
	if !s.codexCompressionCooldowns.active(targetURL) {
		upstreamBody, compressed, err = compressOpenAIOAuthCodexRequestBody(account, body)
	}
	if err != nil {
		return nil, fmt.Errorf("compress OpenAI OAuth request body: %w", err)
	}
	request, err := http.NewRequestWithContext(withCacheBody(ctx, c, body), method, targetURL, bytes.NewReader(upstreamBody))
	if err != nil {
		return nil, err
	}
	if compressed {
		request.Header.Set("Content-Encoding", "zstd")
	}
	request = request.WithContext(withSIWCHTTPMapping(request.Context(), c, account))
	if account.IsOpenAISIWC() {
		transport := "http"
		if strings.HasSuffix(targetURL, "/compact") {
			transport = "compact"
		}
		WithSIWCCapabilityDispatch(c, account, body, transport)
	}
	return request, nil
}

// compressOpenAIOAuthCodexRequestBody encodes requests sent to the official
// ChatGPT Codex backend. API-key requests may target arbitrary compatible
// upstreams, so their wire body must remain unchanged.
func compressOpenAIOAuthCodexRequestBody(account *domain.Account, body []byte) ([]byte, bool, error) {
	if len(body) < openAIOAuthCodexMinBodySize || len(body) > openAIOAuthCodexMaxBodySize || !isCodexRequestCompressionEnabled(account) {
		return body, false, nil
	}

	openAIOAuthCodexBodyEncoder.Do(func() {
		concurrency := min(runtime.GOMAXPROCS(0), openAIOAuthCodexZstdMaxConcurrency)
		openAIOAuthCodexBodyEncoder.encoder, openAIOAuthCodexBodyEncoder.err = zstd.NewWriter(
			nil,
			zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(openAIOAuthCodexZstdLevel)),
			zstd.WithEncoderConcurrency(concurrency),
		)
	})
	if openAIOAuthCodexBodyEncoder.err != nil {
		return nil, false, fmt.Errorf("create shared zstd encoder: %w", openAIOAuthCodexBodyEncoder.err)
	}

	// EncodeAll is documented as concurrency-safe. Reusing the process-lifetime
	// encoder avoids constructing a GOMAXPROCS-sized pool per request; the cap
	// also bounds retained encoder memory on high-core hosts.
	compressed := openAIOAuthCodexBodyEncoder.encoder.EncodeAll(body, nil)
	if len(compressed) >= len(body) {
		return body, false, nil
	}
	return compressed, true, nil
}

func openAIOAuthCodexCompressionCooldownKey(targetURL string) (string, bool) {
	parsed, err := url.Parse(targetURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", false
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	origin := strings.ToLower(parsed.Scheme + "://" + parsed.Host)
	return origin + " " + path + " zstd", true
}

func (c *codexCompressionCooldowns) active(targetURL string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) == 0 {
		return false
	}
	key, ok := openAIOAuthCodexCompressionCooldownKey(targetURL)
	if !ok {
		return false
	}
	until, found := c.entries[key]
	if found && !time.Now().Before(until) {
		delete(c.entries, key)
		return false
	}
	return found
}

func (c *codexCompressionCooldowns) remember(targetURL string) {
	key, ok := openAIOAuthCodexCompressionCooldownKey(targetURL)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]time.Time)
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= openAIOAuthCodexCompressionCooldownMaxEntries {
		var oldestKey string
		var oldestUntil time.Time
		for k, until := range c.entries {
			if oldestKey == "" || until.Before(oldestUntil) {
				oldestKey, oldestUntil = k, until
			}
		}
		delete(c.entries, oldestKey)
	}
	c.entries[key] = time.Now().Add(openAIOAuthCodexCompressionCooldown)
}

func isCodexRequestCompressionEnabled(account *domain.Account) bool {
	if account == nil || !account.IsOpenAIOAuth() || account.IsOpenAISIWC() {
		return false
	}
	if account.Extra != nil {
		if value, ok := account.Extra[CodexRequestCompressionExtraKey].(bool); ok {
			return value
		}
	}
	return true
}
