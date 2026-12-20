package gateway

import (
	"bytes"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const codexCacheTestURL = "https://chatgpt.com/backend-api/codex/responses"

func TestCodexPromptCacheTargetScope(t *testing.T) {
	oauth := newOpenAIOAuthNamespaceTestAccount()
	siwc := newOpenAIOAuthNamespaceTestAccount()
	siwc.Credentials["auth_mode"] = domain.OpenAIAuthModeSIWC
	for _, tc := range []struct {
		name    string
		account *domain.Account
		url     string
		filter  bool
	}{
		{"direct", oauth, codexCacheTestURL, true},
		{"compact", oauth, codexCacheTestURL + "/compact/?id=1", true},
		{"explicit_codex_relay", openAIOAuthCustomRelayAccount(), "wss://relay.example/backend-api/codex/responses", true},
		{"workspace", oauth, "https://workspace.example/backend-api/codex/responses", true},
		{"api_key", newOpenAIRejectedFieldTestAccount(), codexCacheTestURL, false},
		{"public_oauth", siwc, codexCacheTestURL, false},
		{"other_platform", &domain.Account{Platform: domain.PlatformAnthropic, Type: domain.AccountTypeOAuth}, codexCacheTestURL, false},
		{"unknown_relay", oauth, "https://relay.example/v1/responses?next=/backend-api/codex/responses", false},
		{"native_images", oauth, "https://chatgpt.com/backend-api/codex/images/generations", false},
		{"nil", nil, codexCacheTestURL, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := []byte(`{"model":"future-alias","input":[{"prompt_cache_breakpoint":true}],"prompt_cache_options":{"mode":"explicit"}}`)
			got, err := normalizeCodexPromptCache(source, tc.account, tc.url)
			require.NoError(t, err)
			if tc.filter {
				require.JSONEq(t, `{"model":"future-alias","input":[{}]}`, string(got))
			} else {
				require.Same(t, &source[0], &got[0])
				require.True(t, gjson.GetBytes(got, "input.0.prompt_cache_breakpoint").Exists())
			}
		})
	}
}

func TestCodexPromptCacheRawFields(t *testing.T) {
	account := newOpenAIOAuthNamespaceTestAccount()
	for _, tc := range []struct{ name, input, want string }{
		{"only", `{"prompt_cache_breakpoint":null}`, `{}`},
		{"first", `{"prompt_cache_breakpoint":true , "k":1}`, `{ "k":1}`},
		{"last", `{"k":1 , "prompt_cache_breakpoint":false}`, `{"k":1}`},
		{"adjacent", `{"a":1,"prompt_cache_breakpoint":1,"prompt_cache_breakpoint":2,"b":2}`, `{"a":1,"b":2}`},
		{"escaped", `  {"\u0069nput":{"\u0070rompt_cache_breakpoint":{},"content":[{"n":9007199254740993,"prompt_cache_\u0062reakpoint":true}]}} `,
			`  {"\u0069nput":{"content":[{"n":9007199254740993}]}} `},
		{"mixed", `{"input":[null,"x",{"prompt_cache_breakpoint":{},"content":[{},{"prompt_cache_breakpoint":true,"text":"\u4f60"},42],"id":1e+30,"prompt_cache_breakpoint":{}}],"prompt_cache_breakpoint":{}}`,
			`{"input":[null,"x",{"content":[{},{"text":"\u4f60"},42],"id":1e+30}]}`},
		{"tool_output", `{"input":[{"type":"function_call_output","output":[{"type":"input_text","text":"ok","prompt_cache_breakpoint":{}}]},{"type":"custom_tool_call_output","output":[{"prompt_cache_breakpoint":{},"type":"input_image","image_url":"data:test"}]}]}`,
			`{"input":[{"type":"function_call_output","output":[{"type":"input_text","text":"ok"}]},{"type":"custom_tool_call_output","output":[{"type":"input_image","image_url":"data:test"}]}]}`},
		{"file_audio_output", `{"input":[{"type":"function_call_output","output":[{"type":"input_file","file_id":"abc","prompt_cache_breakpoint":{}},{"type":"input_audio","file_id":"def","prompt_cache_breakpoint":{}}]}]}`,
			`{"input":[{"type":"function_call_output","output":[{"type":"input_file","file_id":"abc"},{"type":"input_audio","file_id":"def"}]}]}`},
		{"mixed_tool_data", `{"input":[{"type":"custom_tool_call_output","output":[{"prompt_cache_breakpoint":17},{"type":"business_record","prompt_cache_breakpoint":18},{"type":"input_text","text":"ok","prompt_cache_breakpoint":{}}]}]}`,
			`{"input":[{"type":"custom_tool_call_output","output":[{"prompt_cache_breakpoint":17},{"type":"business_record","prompt_cache_breakpoint":18},{"type":"input_text","text":"ok"}]}]}`},
		{"key_and_ttl", `{"prompt_cache_key":"s","prompt_cache_options":{"ttl":"12h"},"prompt_cache_breakpoint":{}}`,
			`{"prompt_cache_key":"s","prompt_cache_options":{"ttl":"12h"}}`},
		{"explicit_with_ttl", `{"prompt_cache_options":{"mode":"explicit","ttl":"30m"},"prompt_cache_breakpoint":{}}`,
			`{"prompt_cache_options":{"ttl":"30m"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := []byte(tc.input)
			got, err := normalizeCodexPromptCache(source, account, codexCacheTestURL)
			require.NoError(t, err)
			require.Equal(t, tc.input, string(source))
			require.True(t, gjson.ValidBytes(got))
			require.Equal(t, tc.want, string(got))
			again, err := normalizeCodexPromptCache(got, account, codexCacheTestURL)
			require.NoError(t, err)
			require.Same(t, &got[0], &again[0])
		})
	}
}

func TestCodexPromptCacheUnrelatedData(t *testing.T) {
	for _, raw := range []string{
		`{"input":"literal prompt_cache_breakpoint","prompt_cache_key":"keep"}`,
		`{"input":{"0":{"prompt_cache_breakpoint":true}}}`,
		`{"input":[{"content":{"0":{"prompt_cache_breakpoint":true}}}]}`,
		`{"input":[{"type":"function_call","arguments":"{\"prompt_cache_breakpoint\":true}"},{"type":"function_call_output","output":"{\"prompt_cache_breakpoint\":true}"}]}`,
		`{"input":[{"arguments":{"prompt_cache_breakpoint":true},"output":[{"prompt_cache_breakpoint":true}]}],"metadata":{"prompt_cache_breakpoint":true}}`,
		`{"input":[{"type":"function_call_output","output":[{"prompt_cache_breakpoint":"value"},{"type":"opaque_record","prompt_cache_breakpoint":true}]}]}`,
		`{"input":[{"type":"function_call","content":[{"prompt_cache_breakpoint":true}],"arguments":{"prompt_cache_breakpoint":"user-value"}}]}`,
		`{"tools":[{"parameters":{"properties":{"prompt_cache_breakpoint":{"type":"string"}}}}],"prompt_cache_options":{"ttl":"12h"}}`,
	} {
		body := []byte(raw)
		got, err := normalizeCodexPromptCache(body, newOpenAIOAuthNamespaceTestAccount(), codexCacheTestURL)
		require.NoError(t, err)
		require.Same(t, &body[0], &got[0])
		require.Equal(t, raw, string(got))
	}
}

func FuzzCodexPromptCache(f *testing.F) {
	for _, seed := range []string{
		`{"prompt_cache_breakpoint":1,"input":[{"content":[{"prompt_cache_breakpoint":2}]}]}`,
		`{"\u0070rompt_cache_breakpoint":true,"input":{"prompt_cache_breakpoint":{},"role":"user"}}`,
		`{"k":1, "prompt_cache_breakpoint":{}, "prompt_cache_breakpoint":2}`,
		`{"prompt_cache_breakpoint":null,"prompt_cache_options":{"mode":"explicit","ttl":"12h"}}`,
	} {
		f.Add([]byte(seed))
	}
	account := newOpenAIOAuthNamespaceTestAccount()
	f.Fuzz(func(t *testing.T, body []byte) {
		if !gjson.ValidBytes(body) {
			return
		}
		original := bytes.Clone(body)
		got, err := normalizeCodexPromptCache(body, account, codexCacheTestURL)
		require.NoError(t, err)
		require.True(t, gjson.ValidBytes(got))
		require.Equal(t, original, body)
		again, err := normalizeCodexPromptCache(got, account, codexCacheTestURL)
		require.NoError(t, err)
		require.Equal(t, got, again)
	})
}

func BenchmarkCodexPromptCache(b *testing.B) {
	account := newOpenAIOAuthNamespaceTestAccount()
	for _, tc := range []struct{ name, marker string }{
		{"absent", ""}, {"many", `,"prompt_cache_breakpoint":{}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			item := `{"role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("hello", 64) + `"` + tc.marker + `}]}`
			body := []byte(`{"input":[` + strings.Repeat(item+",", 255) + item + `]}`)
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			b.ResetTimer()
			for range b.N {
				got, err := normalizeCodexPromptCache(body, account, codexCacheTestURL)
				if err != nil || len(got) == 0 {
					b.Fatal(err)
				}
			}
		})
	}
}
