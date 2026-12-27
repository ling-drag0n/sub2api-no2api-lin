package gateway

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIWSClientErrorClassificationMatchesHTTP(t *testing.T) {
	for _, payload := range []string{
		`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","message":"invalid image"}}`,
		`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_image_url","message":"bad image URL"}}`,
	} {
		require.True(t, isOpenAIStreamDeterministicClientError([]byte(payload), "invalid image"))
	}
	require.False(t, isOpenAIStreamDeterministicClientError(
		[]byte(`{"type":"error","error":{"type":"server_error","code":"server_error","message":"temporary"}}`),
		"temporary",
	))
}
