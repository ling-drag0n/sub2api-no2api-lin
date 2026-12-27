package gateway

import (
	"net/http"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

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

func TestClassifySIWCRejectionDoesNotInferFromFreeText(t *testing.T) {
	require.Nil(t, classifySIWCRejection(
		siwcRejectionTestAccount(),
		http.StatusBadRequest,
		[]byte(`{"error":{"code":"invalid_request_error","message":"subscription_sharing_unsupported_capability"}}`),
	))
}

func TestInferSIWCCapabilityEvidenceRejectsContradictoryMarkers(t *testing.T) {
	require.Zero(t, inferSIWCCapabilityEvidence([]byte(`{
		"error": {"param": "tools", "message": "input_image is unsupported"}
	}`)))
	require.Equal(t, SIWCCapabilityHostedTools, inferSIWCCapabilityEvidence([]byte(`{
		"error": {"param": "tools", "message": "unsupported tool"}
	}`)))
}
