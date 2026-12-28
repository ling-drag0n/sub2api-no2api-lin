//go:build unit

package gateway

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIImageInputRejectionStaysOnRequest(t *testing.T) {
	for name, frame := range map[string]string{
		"format":  `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","param":"input","message":"You provided an unsupported image format: 'image/avif'. Please try again with a supported format."}}`,
		"patches": `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","param":"input","message":"The image you provided requires 2000 patches after processing, exceeding the limit of 1536. Please try again with a smaller image."}}`,
	} {
		for _, transport := range []string{"sse", "passthrough", "ws", "json"} {
			t.Run(name+"/"+transport, func(t *testing.T) {
				c, rec := newNonStreamingFailoverContext(t)
				svc, account := newNonStreamingFailoverService(), newNonStreamingFailoverAccount()
				ctx := c.Request.Context()
				var err error
				switch transport {
				case "json":
					_, err = svc.handleSSEToJSONWithAccount(newNonStreamingSSEResponse(), c,
						sseTerminalBody("error", frame), "model", "model", account, false)
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Equal(t, "invalid_value", gjson.Get(rec.Body.String(), "error.code").String())
				case "ws":
					relay := openAIWSResponseRelay{openAIWSForwardAttempt: &openAIWSForwardAttempt{
						service: svc, ctx: ctx, c: c, account: account,
					}}
					err = relay.handleErrorEvent([]byte(frame))
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Equal(t, "input", gjson.Get(rec.Body.String(), "error.param").String())
				default:
					c.Set("ops_stream", true)
					resp := newNonStreamingSSEResponse()
					resp.Body = io.NopCloser(strings.NewReader("data: " + frame + "\n\n"))
					if transport == "sse" {
						_, err = svc.handleStreamingResponse(ctx, resp, c, account, time.Now(), "model", "model")
					} else {
						_, err = svc.handleStreamingResponsePassthrough(ctx, resp, c, account, time.Now(), "model", "model")
					}
					require.Contains(t, rec.Body.String(), "invalid_value")
				}
				require.Error(t, err)
				var failover *domain.UpstreamFailoverError
				require.NotErrorAs(t, err, &failover)
				require.True(t, ops.IsClientRequestError(c))
				if transport != "json" {
					outcome, ok := ops.GetOpsStreamError(c)
					require.True(t, ok)
					require.True(t, outcome.RequestScoped)
					require.Equal(t, http.StatusBadRequest, outcome.IntendedStatus)
				}
			})
		}
	}
}

func TestOpenAIParameterErrorOutranksRetrySuggestion(t *testing.T) {
	for name, frame := range map[string]string{
		"changed_image_message": `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","param":"input[2].content[0].image_url","message":"Resize your attachment and try again."}}`,
		"failed_event":          `{"type":"response.failed","response":{"error":{"type":"invalid_request_error","code":"invalid_parameter","param":"temperature","message":"Please retry with a lower temperature."}}}`,
		"temporary_filename":    `{"type":"error","error":{"code":"invalid_value","type":"invalid_request_error","param":"input","message":"Invalid image 'temporary.avif'. Try again with PNG."}}`,
		"flat_code":             `{"type":"error","code":"invalid_image_format","message":"Please retry with a PNG."}`,
	} {
		t.Run(name, func(t *testing.T) {
			payload := []byte(frame)
			message := extractOpenAISSEErrorMessage(payload)
			require.True(t, isOpenAIStreamDeterministicClientError(payload, message))
			require.False(t, openAIResponseFailureShouldFailover(payload, message))
		})
	}
}

func TestOpenAIImageInputRejectionPreservesUpstreamFailover(t *testing.T) {
	for name, frame := range map[string]string{
		"auth":      `{"type":"error","status":401,"error":{"code":"invalid_value","type":"invalid_request_error","param":"input","message":"Unsupported image format. Please try again."}}`,
		"quota":     `{"type":"error","error":{"code":"usage_limit_reached","type":"invalid_request_error","param":"input","message":"Please try again later."}}`,
		"capacity":  `{"type":"error","error":{"code":"invalid_value","type":"invalid_request_error","param":"input","message":"Selected model is at capacity. Please try again."}}`,
		"overload":  `{"type":"error","error":{"code":"server_is_overloaded","type":"invalid_request_error","param":"input","message":"Please try again."}}`,
		"later":     `{"type":"error","error":{"code":"invalid_value","message":"Please try again later."}}`,
		"retry":     `{"type":"error","error":{"code":"invalid_value","message":"Please retry."}}`,
		"temporary": `{"type":"error","error":{"code":"invalid_value","type":"invalid_request_error","param":"input","message":"Temporary upstream error, please try again."}}`,
		"server":    `{"type":"error","error":{"code":"invalid_value","type":"server_error","message":"Please try again."}}`,
		"outage":    `{"type":"error","error":{"code":"invalid_parameter","type":"service_unavailable_error","message":"Please try again."}}`,
		"generic":   `{"type":"error","error":{"code":"invalid_request_error","message":"Please retry later."}}`,
	} {
		t.Run(name, func(t *testing.T) {
			payload := []byte(frame)
			message := extractOpenAISSEErrorMessage(payload)
			require.False(t, isOpenAIStreamDeterministicClientError(payload, message))
			require.True(t, openAIResponseFailureShouldFailover(payload, message))
		})
	}
}
