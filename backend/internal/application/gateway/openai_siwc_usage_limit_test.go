//go:build unit

package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const sharingLimitEvent = `{"type":"error","error":{"type":"invalid_request_error","code":"subscription_sharing_usage_limit_exceeded","param":null,"message":"Please try again later."}}`

type siwcPauseRepo struct {
	ports.AccountRepository
	paused []int64
}

func (r *siwcPauseRepo) PauseSIWCUsageLimit(ctx context.Context, account *domain.Account) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.paused = append(r.paused, account.ID)
	return nil
}

func TestSIWCSharingLimitClassification(t *testing.T) {
	account := siwcRejectionTestAccount()
	for _, code := range []int{200, 400, 403, 429} {
		rejection := classifySIWCRejection(account, code, []byte(sharingLimitEvent))
		require.NotNil(t, rejection)
		require.False(t, rejection.capabilityMismatch())
		failover := rejection.failoverError()
		require.NotNil(t, failover)
		require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
		require.True(t, failover.ShouldRetryNextAccount())
		require.False(t, failover.RetryableOnSameAccount)
		require.NotEqual(t, domain.GatewayFailureScopeRequest, failover.Scope)
	}
	for _, raw := range []string{
		`{"type":"response.completed","error":{"code":"subscription_sharing_usage_limit_exceeded"}}`,
		`{"status":"completed","error":{"code":"subscription_sharing_usage_limit_exceeded"}}`,
		`{"type":"response.output_text.delta","error":{"code":"subscription_sharing_usage_limit_exceeded"}}`,
		`{"type":"error","error":{"message":"subscription_sharing_usage_limit_exceeded"}}`,
		`{"error":{"code":"usage_limit_reached"}}`,
		`{"error":{"code":"subscription_sharing_usage_limit_exceeded"}`,
	} {
		require.Nil(t, classifySIWCRejection(account, 200, []byte(raw)))
	}
	rootCode := []byte(`{"type":"error","code":"subscription_sharing_usage_limit_exceeded"}`)
	require.True(t, classifySIWCRejection(account, http.StatusOK, rootCode).sharingLimit())
	for _, data := range []string{
		`{"type":"error","code":"subscription_sharing_usage_limit_exceeded","usage":{"total_tokens":20}}`,
		`{"type":"response.failed","response":{"output_text":"answer","error":{"code":"subscription_sharing_usage_limit_exceeded"}}}`,
	} {
		rejection := classifySIWCRejection(account, http.StatusOK, []byte(data))
		require.True(t, rejection.sharingLimit())
		require.Nil(t, rejection.failoverError())
	}
	account.Credentials = nil
	require.Nil(t, classifySIWCRejection(account, 429, []byte(sharingLimitEvent)))
}

func TestSIWCSharingLimitHTTPForwardDoesNotQueryQuotaOrRetrySameAccount(t *testing.T) {
	for _, route := range []string{"responses", "passthrough", "images"} {
		t.Run(route, func(t *testing.T) {
			s, account, upstream := siwcForwardFixture(route == "passthrough")
			repo := &siwcPauseRepo{}
			s.accountRepo = repo
			upstream.Resp = &http.Response{
				StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(sharingLimitEvent)),
			}
			var err error
			if route == "images" {
				body := []byte(`{"model":"gpt-image-2","prompt":"draw"}`)
				c := newOpenAIImagesContext(t, body)
				parsed, parseErr := s.ParseOpenAIImagesRequest(c, body)
				require.NoError(t, parseErr)
				_, err = s.ForwardImages(t.Context(), c, account, body, parsed, "")
			} else {
				c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
				_, err = s.Forward(t.Context(), c, account, []byte(`{"model":"gpt-5.4","input":"hello","stream":true}`))
			}
			var failover *domain.UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
			require.Equal(t, []int64{account.ID}, repo.paused)
			require.Len(t, upstream.Requests, 1)
			require.True(t, s.IsOpenAIAccountRuntimeBlocked(account))
		})
	}
}

func TestSIWCSharingLimitStopsOnlyActiveScheduling(t *testing.T) {
	repo := &siwcPauseRepo{}
	s := &OpenAIGatewayService{accountRepo: repo}
	account := siwcRejectionTestAccount()
	account.ID, account.Schedulable, account.Status = 746, true, domain.StatusActive
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
	raw := []byte(`{"type":"response.failed","response":{"status":"failed","error":{"code":"subscription_sharing_usage_limit_exceeded"}}}`)
	require.NotNil(t, s.observeSIWCRejection(c, account, 200, raw))
	require.Equal(t, []int64{746}, repo.paused)
	account.Schedulable = false
	require.NotNil(t, s.observeSIWCRejection(c, account, 200, raw))
	require.Len(t, repo.paused, 1)
}

func TestSIWCImagesInBandSharingLimit(t *testing.T) {
	for _, mode := range []string{"json", "pseudo", "sse", "partial"} {
		t.Run(mode, func(t *testing.T) {
			s, account, upstream := siwcForwardFixture(false)
			repo := &siwcPauseRepo{}
			s.accountRepo = repo
			body := []byte(`{"model":"gpt-image-2","prompt":"draw","stream":true}`)
			if mode == "json" {
				body = []byte(`{"model":"gpt-image-2","prompt":"draw"}`)
			}
			contentType, data := "application/json", sharingLimitEvent
			if mode == "sse" || mode == "partial" {
				contentType, data = "text/event-stream", "data: "+sharingLimitEvent+"\n\n"
				if mode == "partial" {
					data = "data: " + `{"type":"image_generation.partial_image","b64_json":"aGVsbG8="}` + "\n\n" + data
				}
			}
			upstream.Resp = &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {contentType}},
				Body: io.NopCloser(strings.NewReader(data)),
			}
			c := newOpenAIImagesContext(t, body)
			parsed, err := s.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			_, err = s.ForwardImages(t.Context(), c, account, body, parsed, "")
			require.Error(t, err)
			require.Len(t, upstream.Requests, 1)
			require.Equal(t, []int64{account.ID}, repo.paused)
			var failover *domain.UpstreamFailoverError
			if mode == "partial" {
				require.NotErrorAs(t, err, &failover)
				outcome, ok := ops.GetOpsStreamError(c)
				require.True(t, ok)
				require.Equal(t, http.StatusTooManyRequests, outcome.IntendedStatus)
			} else {
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
				require.False(t, c.Writer.Written())
			}
		})
	}
}

func runSIWCNonStreamingTransport(s *OpenAIGatewayService, c *gin.Context, resp *http.Response, account *domain.Account, transport, body string) (*domain.OpenAIUsage, error) {
	ctx := c.Request.Context()
	var err error
	switch transport {
	case "sse":
		result, err := s.handleStreamingResponse(ctx, resp, c, account, time.Now(), "model", "model")
		if result != nil {
			return result.usage, err
		}
		return nil, err
	case "passthrough":
		result, err := s.handleStreamingResponsePassthrough(ctx, resp, c, account, time.Now(), "model", "model")
		if result != nil {
			return result.usage, err
		}
		return nil, err
	case "chat", "messages":
		var result *domain.OpenAIForwardResult
		if transport == "chat" {
			c.Request.URL.Path = "/v1/chat/completions"
			result, err = s.HandleChatStreamingResponse(resp, c, account, "model", "model", "model", time.Now(), 0)
		} else {
			c.Request.URL.Path = "/v1/messages"
			result, err = s.handleAnthropicStreamingResponse(resp, c, account, "model", "model", "model", time.Now(), 0)
		}
		if result != nil {
			return &result.Usage, err
		}
		return nil, err
	case "buffered":
		result, err := s.handleSSEToJSONWithAccount(resp, c, []byte(body), "model", "model", account, false)
		if result != nil {
			return result.usage, err
		}
		return nil, err
	default:
		panic("unsupported non-streaming transport: " + transport)
	}
}

func TestSIWCSharingLimitTransport(t *testing.T) {
	for _, transport := range []string{"sse", "passthrough", "chat", "messages", "buffered", "ws"} {
		for _, scenario := range []string{"empty", "output", "usage"} {
			t.Run(transport+"/"+scenario, func(t *testing.T) {
				repo := &siwcPauseRepo{}
				s := newNonStreamingFailoverService()
				s.accountRepo = repo
				account := siwcRejectionTestAccount()
				account.ID, account.Schedulable, account.Status = 81, true, domain.StatusActive
				c, rec := newNonStreamingFailoverContext(t)
				c.Set("ops_stream", transport != "buffered")
				ctx := c.Request.Context()
				resp := newNonStreamingSSEResponse()
				frame, prefix := sharingLimitEvent, ""
				if scenario == "output" {
					prefix = "data: " + `{"type":"response.output_text.delta","delta":"visible answer"}` + "\n\n"
				} else if scenario == "usage" {
					frame = `{"type":"response.failed","response":{"id":"resp_test","status":"failed","error":{"code":"subscription_sharing_usage_limit_exceeded"},"usage":{"input_tokens":17,"output_tokens":0}}}`
				}
				body := prefix + "data: " + frame + "\n\n"
				resp.Body = io.NopCloser(strings.NewReader(body))
				var usage *domain.OpenAIUsage
				var err error
				if transport == "ws" {
					usage = &domain.OpenAIUsage{}
					relay := openAIWSResponseRelay{openAIWSForwardAttempt: &openAIWSForwardAttempt{
						service: s, ctx: ctx, c: c, account: account,
					}, usage: usage, imageCounter: gatewayprotocol.NewOpenAIImageOutputCounter(), wroteDownstream: scenario == "output"}
					_, err = relay.acceptEvent([]byte(frame))
				} else {
					usage, err = runSIWCNonStreamingTransport(s, c, resp, account, transport, body)
				}
				require.Error(t, err)
				require.Equal(t, []int64{81}, repo.paused)
				var failover *domain.UpstreamFailoverError
				if scenario == "empty" && transport != "ws" {
					require.ErrorAs(t, err, &failover)
					require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
					require.True(t, failover.ShouldRetryNextAccount())
					require.Empty(t, rec.Body.String())
					_, marked := ops.GetOpsStreamError(c)
					require.False(t, marked)
					return
				}
				require.NotErrorAs(t, err, &failover)
				if scenario == "usage" {
					require.NotNil(t, usage)
					require.EqualValues(t, 17, usage.InputTokens)
				}
				if transport == "ws" {
					var rejection *siwcRejection
					require.ErrorAs(t, err, &rejection)
					require.Equal(t, http.StatusTooManyRequests, rejection.status)
				} else if rec.Code == http.StatusOK {
					mark, ok := ops.GetOpsStreamError(c)
					require.True(t, ok)
					require.Equal(t, http.StatusTooManyRequests, mark.IntendedStatus)
					require.Equal(t, gatewayprotocol.SIWCUsageLimitCode, mark.Code)
					require.True(t, mark.CountTowardsSLA)
				} else {
					require.Equal(t, http.StatusTooManyRequests, rec.Code)
				}
				require.NotContains(t, rec.Body.String(), "Please try again later")
			})
		}
	}
}

func TestSIWCCapabilityRejectionTransportReplayBoundary(t *testing.T) {
	for _, kind := range []string{"native", "multimodal"} {
		for _, transport := range []string{"sse", "passthrough", "chat", "messages", "buffered", "ws"} {
			for _, scenario := range []string{"empty", "output", "usage"} {
				t.Run(kind+"/"+transport+"/"+scenario, func(t *testing.T) {
					repo := &siwcPauseRepo{}
					s := newNonStreamingFailoverService()
					s.accountRepo = repo
					account := siwcRejectionTestAccount()
					account.ID, account.Schedulable, account.Status = 82, true, domain.StatusActive
					c, _ := newNonStreamingFailoverContext(t)
					c.Set("ops_stream", transport != "buffered")
					requestBody := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}]}`)
					WithSIWCCapabilityDispatch(c, account, requestBody, transport)

					frame := `{"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error","code":"subscription_sharing_unsupported_capability","message":"unsupported capability"}}}`
					if kind == "multimodal" {
						frame = `{"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error","code":"image_input_not_supported","message":"image input is not supported"}}}`
					}
					if scenario == "usage" {
						frame = strings.Replace(frame, `}}}`, `},"usage":{"input_tokens":17,"output_tokens":0}}}`, 1)
					}
					prefix := ""
					if scenario == "output" {
						prefix = `data: {"type":"response.output_text.delta","delta":"visible answer"}` + "\n\n"
					}
					body := prefix + "data: " + frame + "\n\n"
					resp := newNonStreamingSSEResponse()
					resp.Body = io.NopCloser(strings.NewReader(body))
					ctx := c.Request.Context()
					var err error
					var usage *domain.OpenAIUsage
					if transport == "ws" {
						usage = &domain.OpenAIUsage{}
						relay := openAIWSResponseRelay{openAIWSForwardAttempt: &openAIWSForwardAttempt{
							service: s, ctx: ctx, c: c, account: account,
						}, usage: usage, imageCounter: gatewayprotocol.NewOpenAIImageOutputCounter()}
						if scenario == "output" {
							_, outputErr := relay.acceptEvent([]byte(`{"type":"response.output_text.delta","delta":"visible answer"}`))
							require.NoError(t, outputErr)
						}
						_, err = relay.acceptEvent([]byte(frame))
					} else {
						usage, err = runSIWCNonStreamingTransport(s, c, resp, account, transport, body)
					}

					require.Error(t, err)
					require.Empty(t, repo.paused, "capability rejection must not pause the account")
					var failover *domain.UpstreamFailoverError
					if scenario == "empty" && transport != "ws" {
						require.ErrorAs(t, err, &failover)
						require.Equal(t, domain.GatewayFailureScopeRequest, failover.Scope)
						require.True(t, failover.ShouldRetryNextAccount())
					} else {
						require.NotErrorAs(t, err, &failover)
					}
					if scenario == "usage" {
						require.NotNil(t, usage)
						require.EqualValues(t, 17, usage.InputTokens)
					}
					if transport == "ws" {
						var rejection *siwcRejection
						require.ErrorAs(t, err, &rejection)
						require.Equal(t, http.StatusBadRequest, rejection.status)
					}
				})
			}
		}
	}
}
