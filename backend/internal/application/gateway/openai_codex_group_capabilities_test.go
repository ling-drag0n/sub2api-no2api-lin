package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/modelcatalog"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func codexGroupAccount(id int64, target string, metadata map[string]any) domain.Account {
	return domain.Account{
		ID: id, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
		Credentials: map[string]any{"model_mapping": map[string]any{"public": target}},
		Extra:       map[string]any{"use_responses_api": true, "model_metadata_overrides": map[string]any{target: metadata}},
	}
}

func TestProjectCodexGroupManifestUsesReasoningIntersectionBeforeETag(t *testing.T) {
	accounts := []domain.Account{
		codexGroupAccount(1, "vendor-a", map[string]any{"supported_reasoning_levels": []string{"low", "high"}, "input_modalities": []string{"text", "image"}, "context_window": 64000}),
		codexGroupAccount(2, "vendor-b", map[string]any{"supported_reasoning_levels": []string{"medium", "high"},
			"input_modalities": []string{"text"}, "context_window": 32000}),
	}
	service := newCodexFallbackTestService(accounts)
	group := &domain.Group{ID: 9, Platform: domain.PlatformOpenAI}
	const body = `{"version":3,"models":[{"slug":"public","input_modalities":["text","image"],"context_window":64000,"max_context_window":128000,"supported_reasoning_levels":["low",{"effort":"high","description":"deep","extra":5}],"default_reasoning_level":"low"}]}`
	manifest := &CodexModelsManifest{Body: []byte(body), ETag: `"upstream"`}

	projected, err := service.ProjectCodexGroupManifest(t.Context(), manifest, group, &accounts[0], manifest.ETag)
	require.NoError(t, err)
	require.False(t, projected.NotModified)
	entry := gjson.GetBytes(projected.Body, "models.0")
	require.JSONEq(t, `[{"effort":"high","description":"deep","extra":5}]`, entry.Get("supported_reasoning_levels").Raw)
	require.Equal(t, "high", entry.Get("default_reasoning_level").Str)
	require.JSONEq(t, `["text","image"]`, entry.Get("input_modalities").Raw)
	require.EqualValues(t, 32000, entry.Get("context_window").Int())
	require.EqualValues(t, 32000, entry.Get("max_context_window").Int())
	require.EqualValues(t, 3, gjson.GetBytes(projected.Body, "version").Int())
	require.NotEqual(t, manifest.ETag, projected.ETag)
	cached, err := service.ProjectCodexGroupManifest(t.Context(), manifest, group, &accounts[0], projected.ETag)
	require.NoError(t, err)
	require.True(t, cached.NotModified)
	require.Empty(t, cached.Body)
	require.Equal(t, body, string(manifest.Body))
	require.Equal(t, `"upstream"`, manifest.ETag)

	// 只有一个候选或其他账号不支持公开名时，保留缓存原文。
	accounts[1].Credentials = map[string]any{"model_mapping": map[string]any{"other": "vendor-b"}}
	for _, list := range [][]domain.Account{accounts[:1], accounts} {
		unchanged, err := newCodexFallbackTestService(list).ProjectCodexGroupManifest(t.Context(), manifest, group, &accounts[0], "")
		require.NoError(t, err)
		require.Same(t, manifest, unchanged)
	}
}

type unavailableCodexGroupRepo struct{ codexFallbackAccountRepo }

func (unavailableCodexGroupRepo) ListSchedulableByGroupID(context.Context, int64) ([]domain.Account, error) {
	return nil, errors.New("group lookup failed")
}

func TestProjectCodexGroupManifestPreservesAccountCatalog(t *testing.T) {
	accounts := []domain.Account{codexGroupAccount(1, "a", nil), codexGroupAccount(2, "b", nil)}
	group := &domain.Group{ID: 9, Platform: domain.PlatformOpenAI}
	manifest := &CodexModelsManifest{
		Body: []byte(`{"models":[{"slug":"public","supported_reasoning_levels":["low","high"],"default_reasoning_level":"high"}]}`),
		ETag: `"original"`,
	}
	service := newCodexFallbackTestService(accounts)
	for _, scenario := range []string{"unknown peer", "lookup failed"} {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "lookup failed" {
				service.accountRepo = unavailableCodexGroupRepo{}
			}
			got, err := service.ProjectCodexGroupManifest(t.Context(), manifest, group, &accounts[0], "")
			require.NoError(t, err)
			require.Same(t, manifest, got)
			cached, err := service.ProjectCodexGroupManifest(t.Context(), manifest, group, &accounts[0], manifest.ETag)
			require.NoError(t, err)
			require.True(t, cached.NotModified)
			require.Empty(t, cached.Body)
		})
	}
}

func TestCodexGroupNarrowsWindowWithoutRewritingInputModalities(t *testing.T) {
	accounts := []domain.Account{
		codexGroupAccount(1, "a", map[string]any{"input_modalities": []string{"text"}, "context_window": 32000}),
		codexGroupAccount(2, "b", nil),
	}
	fallbacks := make(codexCapabilityFallbacks)
	require.Nil(t, fallbacks.project(modelcatalog.Descriptor{}, "public", accounts, nil, nil))
	entry := modelcatalog.Descriptor{
		"input_modalities": json.RawMessage(`["text","image"]`),
		"context_window":   json.RawMessage("64000"),
	}
	narrowed := fallbacks.project(entry, "public", accounts, nil, nil)
	require.JSONEq(t, `["text","image"]`, string(narrowed["input_modalities"]))
	require.Equal(t, "32000", string(narrowed["context_window"]))

	accounts[1] = codexGroupAccount(2, "b", map[string]any{"input_modalities": []string{"text", "image"}})
	require.Nil(t, fallbacks.project(modelcatalog.Descriptor{}, "public", accounts, nil, nil))
	entry["input_modalities"] = json.RawMessage(`["text"]`)
	require.JSONEq(t, `["text"]`, string(fallbacks.project(entry, "public", accounts, nil, nil)["input_modalities"]))
}

func TestIntersectCodexReasoning(t *testing.T) {
	low := map[string]any{"supported_reasoning_levels": []string{"low"}}
	high := map[string]any{"supported_reasoning_levels": []string{"high"}}
	disabled := map[string]any{"supports_reasoning": false}
	empty := map[string]any{"supported_reasoning_levels": []string{}}
	for _, tc := range []struct {
		name     string
		a, b     map[string]any
		disabled bool
	}{
		{"no intersection", low, high, false},
		{"partial disable", low, disabled, false},
		{"explicit empty", empty, empty, false},
		{"all disabled", disabled, disabled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := modelcatalog.Descriptor{
				"supports_reasoning":         json.RawMessage("true"),
				"supported_reasoning_levels": json.RawMessage(`["low","high"]`),
				"default_reasoning_level":    json.RawMessage(`"high"`),
			}
			accounts := []domain.Account{codexGroupAccount(1, "a", tc.a), codexGroupAccount(2, "b", tc.b)}
			got := make(codexCapabilityFallbacks).project(entry, "public", accounts, nil, nil)
			require.NotNil(t, got)
			require.NotContains(t, got, "supported_reasoning_levels")
			require.NotContains(t, got, "default_reasoning_level")
			if tc.disabled {
				require.Equal(t, "false", string(got["supports_reasoning"]))
			} else {
				require.NotContains(t, got, "supports_reasoning")
			}
		})
	}
}

func TestCodexGroupFallbackUsesRoutingAndPassthroughTarget(t *testing.T) {
	a := codexGroupAccount(1, "vendor-a", map[string]any{"supported_reasoning_levels": []string{"low", "high"}})
	b := codexGroupAccount(2, "ignored", map[string]any{"supported_reasoning_levels": []string{"low"}})
	b.Extra["openai_passthrough"] = true
	overrides, ok := b.Extra["model_metadata_overrides"].(map[string]any)
	require.True(t, ok)
	overrides["public"] = map[string]any{"supported_reasoning_levels": []string{"high", "medium"}}
	group := &domain.Group{ModelRouting: map[string][]int64{"public": {1}}}
	for _, routed := range []bool{false, true} {
		group.ModelRoutingEnabled = routed
		body, err := buildLocalCodexModelsManifestBody([]string{"public"}, []domain.Account{a, b}, group)
		require.NoError(t, err)
		levels := gjson.GetBytes(body, "models.0.supported_reasoning_levels.#.effort")
		if routed {
			require.JSONEq(t, `["low","high"]`, levels.Raw)
		} else {
			require.JSONEq(t, `["high"]`, levels.Raw)
		}
	}
}
