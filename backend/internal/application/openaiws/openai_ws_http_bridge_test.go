package openaiws

import (
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResolveOpenAIWSClientFirstMessageTimeout(t *testing.T) {
	defaultTimeout := time.Duration(config.DefaultOpenAIWSClientFirstMessageTimeoutSeconds) * time.Second
	require.Equal(t, defaultTimeout, ResolveOpenAIWSClientFirstMessageTimeout(nil))

	cfg := &config.Config{}
	require.Equal(t, defaultTimeout, ResolveOpenAIWSClientFirstMessageTimeout(cfg))

	cfg.Gateway.OpenAIWS.ClientFirstMessageTimeoutSeconds = 120
	require.Equal(t, 120*time.Second, ResolveOpenAIWSClientFirstMessageTimeout(cfg))
}

func TestPrepareOpenAIWSHTTPBridgeBodyStripsWSFields(t *testing.T) {
	body, err := PrepareOpenAIWSHTTPBridgeBody([]byte(`{"type":"response.create","generate":true,"model":"gpt-5","stream":false,"previous_response_id":"resp_prev","input":"hi","metadata":{"n":9007199254740993}}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "type").Exists())
	require.False(t, gjson.GetBytes(body, "generate").Exists())
	require.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
	require.Equal(t, "gpt-5", gjson.GetBytes(body, "model").String())
	require.True(t, gjson.GetBytes(body, "stream").Bool())
	require.Equal(t, "hi", gjson.GetBytes(body, "input").String())
	require.Equal(t, "9007199254740993", gjson.GetBytes(body, "metadata.n").Raw)
}

func TestPrepareOpenAIWSHTTPBridgeSessionBodyUsesVerifiedParentOnly(t *testing.T) {
	payload := []byte(`{"type":"response.create","previous_response_id":"resp_client","input":"next"}`)

	first, err := PrepareOpenAIWSHTTPBridgeSessionBody(payload, "resp_verified")
	require.NoError(t, err)
	require.Equal(t, "resp_verified", gjson.GetBytes(first, "previous_response_id").String())

	later, err := PrepareOpenAIWSHTTPBridgeSessionBody(payload, "")
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(later, "previous_response_id").Exists())
}
