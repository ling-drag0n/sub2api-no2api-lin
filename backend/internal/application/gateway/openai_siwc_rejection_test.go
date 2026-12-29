package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestSIWCMediaRejectionScopesCapabilityAndIgnoresInputLimits(t *testing.T) {
	imageRequest := []byte(`{"model":"gpt-5.4","input":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`)
	imageFileRequest := []byte(`{"model":"gpt-5.4","input":[{"type":"input_image","image_url":"data:image/png;base64,AA=="},{"type":"input_file","file_id":"file_1"}]}`)
	fileRequest := []byte(`{"model":"gpt-5.4","input":[{"type":"input_file","file_id":"file_1"}]}`)
	for _, tc := range []struct {
		name, request, response string
		want                    SIWCCapabilityMask
	}{
		{"image size limit", string(imageRequest), `{"error":{"message":"This model does not support images larger than 20 MB."}}`, 0},
		{"image detail limit", string(imageRequest), `{"error":{"message":"This model does not support image input with detail=original."}}`, 0},
		{"limited resolution", string(imageRequest), `{"error":{"message":"This model does not support images above 1024 pixels."}}`, 0},
		{"wrong family in message", string(imageRequest), `{"error":{"message":"File input is not supported."}}`, 0},
		{"wrong family on file", string(fileRequest), `{"error":{"message":"Image input is not supported."}}`, 0},
		{"image among files", string(imageFileRequest), `{"error":{"message":"This model does not support images."}}`, SIWCCapabilityImage},
		{"file among images", string(imageFileRequest), `{"error":{"message":"This model does not support file input."}}`, SIWCCapabilityFile},
		{"text only on image", string(imageRequest), `{"error":{"message":"This model only supports text input."}}`, SIWCCapabilityMultimodal},
		{"image explicit", string(imageRequest), `{"error":{"code":"image_input_not_supported","message":"image input is not supported"}}`, SIWCCapabilityImage},
		{"file code does not poison image", string(imageRequest), `{"error":{"code":"file_input_not_supported","message":"file input is not supported"}}`, 0},
		{"vision code with two families", string(imageFileRequest), `{"error":{"code":"vision_not_supported"}}`, SIWCCapabilityImage},
		{"vision message with two families", string(imageFileRequest), `{"error":{"message":"Vision is not supported."}}`, SIWCCapabilityImage},
		{"vision on file alone", string(fileRequest), `{"error":{"code":"vision_not_supported"}}`, 0},
		{"ambiguous mixed media", string(imageFileRequest), `{"error":{"code":"multimodal_not_supported"}}`, 0},
		{"text only covers both families", string(imageFileRequest), `{"error":{"message":"This model only supports text input."}}`, SIWCCapabilityMultimodal},
		{"file explicit", string(fileRequest), `{"error":{"code":"file_input_not_supported","message":"file input is not supported"}}`, SIWCCapabilityFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetSIWCCapabilityStoreForTest(t)
			svc, account, _ := siwcForwardFixture(false)
			c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
			ctx := WithSIWCCapabilityTransport(WithSIWCCapabilityRequirements(context.Background(), []byte(tc.request)), "http")
			c.Request = c.Request.WithContext(ctx)
			WithSIWCCapabilityDispatch(c, account, []byte(tc.request), "http")
			rejection := svc.observeSIWCRejection(c, account, http.StatusBadRequest, []byte(tc.response))
			if tc.want == 0 {
				require.Nil(t, rejection)
				return
			}
			require.NotNil(t, rejection)
			require.Equal(t, tc.want, rejection.evidence)
			require.True(t, rejection.maySwitch())
			learnSIWCCapabilityEvidence(c, account, rejection.evidence)
			require.True(t, siwcCapabilityVetoed(ctx, account, "gpt-5.4", false))
			if tc.want == SIWCCapabilityImage {
				fileCtx := WithSIWCCapabilityRequirements(context.Background(), fileRequest)
				fileCtx = WithSIWCCapabilityTransport(fileCtx, "http")
				require.False(t, siwcCapabilityVetoed(fileCtx, account, "gpt-5.4", false))
			}
		})
	}
}

func siwcRejectionTestAccount() *domain.Account {
	return &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC},
	}
}

func TestClassifySIWCRejectionFindsKnownCodeAfterGenericEnvelopeCode(t *testing.T) {
	account := siwcRejectionTestAccount()
	rejection := classifySIWCRejection(account, http.StatusBadRequest, []byte(`{
		"error": {
			"code": "invalid_request_error",
			"type": "subscription_sharing_unsupported_capability",
			"param": "tools"
		}
	}`))

	require.NotNil(t, rejection)
	require.Equal(t, openAISIWCCapabilityCode, rejection.code)
	require.Equal(t, SIWCCapabilityHostedTools, rejection.evidence)
}

func TestClassifySIWCRejectionDoesNotReplayAfterUsageOrOutput(t *testing.T) {
	account := siwcRejectionTestAccount()
	for _, body := range []string{
		`{"error":{"code":"subscription_sharing_unsupported_capability"},"usage":{"input_tokens":23}}`,
		`{"type":"response.failed","response":{"error":{"code":"subscription_sharing_unsupported_capability"},"output_text":"partial"}}`,
	} {
		rejection := classifySIWCRejection(account, http.StatusBadRequest, []byte(body))
		require.NotNil(t, rejection)
		require.True(t, rejection.replayUnsafe)
		require.False(t, rejection.maySwitch())
	}
}

func TestClassifySIWCRejectionDoesNotInferFromFreeText(t *testing.T) {
	require.Nil(t, classifySIWCRejection(
		siwcRejectionTestAccount(),
		http.StatusBadRequest,
		[]byte(`{"error":{"code":"invalid_request_error","message":"subscription_sharing_unsupported_capability"}}`),
	))
}

func TestInferSIWCCapabilityEvidenceRejectsContradictoryMarkers(t *testing.T) {
	require.Zero(t, inferSIWCCapabilityEvidence([]byte(`{"error":{"code":"codex_unsupported_capability","param":"input","message":"This model does not support image input with detail=original."}}`)))
	require.Zero(t, inferSIWCCapabilityEvidence([]byte(`{
		"error": {"message": "This model only supports text, image, and file input."}
	}`)))
	require.Zero(t, inferSIWCCapabilityEvidence([]byte(`{
		"error": {"param": "tools", "message": "input_image is unsupported"}
	}`)))
	require.Equal(t, SIWCCapabilityHostedTools, inferSIWCCapabilityEvidence([]byte(`{
		"error": {"param": "tools", "message": "unsupported tool"}
	}`)))
}

func TestSIWCMultimodalRejectionTriggersScopedFailover(t *testing.T) {
	for _, tt := range []struct {
		route    string
		status   int
		response string
	}{
		{"responses", 400, `{"error":{"code":"invalid_request_error","message":"private_value does not support image input"}}`},
		{"passthrough", 422, `{"error":{"code":"vision_not_supported","message":"private_value"}}`},
		{"chat", 400, `{"error":{"message":"This model does not support image_url"}}`},
	} {
		t.Run(tt.route, func(t *testing.T) {
			resetSIWCCapabilityStoreForTest(t)
			svc, account, upstream := siwcForwardFixture(tt.route == "passthrough")
			upstream.Resp.StatusCode = tt.status
			upstream.Resp.Header.Set("Content-Type", "application/json")
			upstream.Resp.Body = io.NopCloser(strings.NewReader(tt.response))
			c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
			body := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}],"tools":[{"type":"web_search"}]}`)
			var err error
			if tt.route == "chat" {
				c.Request.URL.Path = "/v1/chat/completions"
				body = []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}]}`)
				_, err = svc.ForwardAsChatCompletions(t.Context(), c, account, body, "", "")
			} else {
				_, err = svc.Forward(t.Context(), c, account, body)
			}
			var failure *domain.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, tt.status, failure.StatusCode)
			require.Equal(t, domain.GatewayFailureScopeRequest, failure.Scope)
			require.Equal(t, domain.NextAccountRetry, failure.NextAccountAction)
			require.False(t, failure.ShouldReportAccountScheduleFailure())
			require.False(t, svc.IsOpenAIAccountRuntimeBlocked(account))
			require.NotContains(t, string(failure.ResponseBody)+failure.ClientMessage, "private_value")
			require.Empty(t, recorder.Body.String())
			require.Len(t, upstream.Requests, 1)
			ctx := WithSIWCCapabilityRequirements(t.Context(), body)
			require.True(t, siwcCapabilityVetoed(ctx, account, "gpt-5.4", false))
			text := WithSIWCCapabilityRequirements(t.Context(), []byte(`{"input":"hi","tools":[{"type":"web_search"}]}`))
			require.False(t, siwcCapabilityVetoed(text, account, "gpt-5.4", false))
		})
	}
}

func TestSIWCEventRejectionClassifiesGenericMultimodalFailure(t *testing.T) {
	svc, account, _ := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	body := []byte(`{"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_request_error","message":"This model does not support image input"}}}`)
	WithSIWCCapabilityDispatch(c, account, []byte(`{"input":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`), "http_sse")
	rejection := svc.siwcEventRejection(c, account, "response.failed", body)
	require.NotNil(t, rejection)
	require.Equal(t, SIWCCapabilityImage, rejection.evidence)
	require.True(t, rejection.maySwitch())
}

func TestSIWCMultimodalRejectionRequiresExplicitInputFailure(t *testing.T) {
	svc, account, _ := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	image := []byte(`{"model":"gpt-5.4","input":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`)
	rejected := []byte(`{"error":{"message":"This model does not support image input"}}`)
	require.Nil(t, svc.observeSIWCRejection(c, account, 400, rejected))
	WithSIWCCapabilityDispatch(c, account, []byte(`{"input":"hi"}`), "http")
	require.Nil(t, svc.observeSIWCRejection(c, account, 400, rejected))
	WithSIWCCapabilityDispatch(c, account, image, "http")
	other := *account
	other.ID++
	require.Nil(t, svc.observeSIWCRejection(c, &other, 400, rejected))
	for _, status := range []int{200, 401, 403, 429, 500, 502} {
		require.Nil(t, svc.observeSIWCRejection(c, account, status, rejected))
	}
	for _, body := range []string{
		`{"error":{"code":"vision_not_supported"},"usage":{"input_tokens":22}}`,
		`{"error":{"message":"Image input is not supported"},"response":{"output_text":"partial"}}`,
	} {
		rejection := svc.observeSIWCRejection(c, account, 400, []byte(body))
		require.NotNil(t, rejection)
		require.False(t, rejection.maySwitch())
		require.Zero(t, rejection.evidence)
	}
	for _, body := range []string{
		`{"error":{"message":"This model only supports text, image, and file input."}}`,
		`{"error":{"message":"This model does not support image generation"}}`,
		`{"error":{"message":"This model does not support image input in this format"}}`,
		`{"error":{"message":"Image input is not supported: failed to download image"}}`,
		`{"error":{"message":"Image input is not supported: image too large"}}`,
		`{"error":{"code":"invalid_image_url","message":"image input is not supported"}}`,
		`{"error":{"code":"content_policy_violation","message":"image input is not supported"}}`,
		`{"error":{"code":"context_length_exceeded","message":"image input is not supported"}}`,
		`{"error":{"code":"vision_not_supported"}`,
	} {
		require.Nil(t, svc.observeSIWCRejection(c, account, 400, []byte(body)), body)
	}
	require.True(t, svc.observeSIWCRejection(c, account, 200, []byte(`{"type":"error","status":400,"error":{"code":"vision_not_supported"}}`)).maySwitch())
	require.Nil(t, svc.observeSIWCRejection(c, account, 200, []byte(`{"type":"error","status":429,"error":{"code":"vision_not_supported"}}`)))
	require.Nil(t, svc.observeSIWCRejection(c, account, 200, []byte(`{"type":"response.output_text.delta","error":{"code":"vision_not_supported"}}`)))
	WithSIWCCapabilityDispatch(c, account, []byte(`{"input":[{"type":"input_file","file_id":"file-1"}]}`), "http")
	require.NotNil(t, svc.observeSIWCRejection(c, account, 422, []byte(`{"error":{"code":"file_input_not_supported"}}`)))
	account.Credentials["auth_mode"] = "oauth"
	require.Nil(t, svc.observeSIWCRejection(c, account, 422, rejected))
}
