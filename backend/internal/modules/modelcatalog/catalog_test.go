package modelcatalog

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

func TestProviderDescriptorsPreserveExplicitFields(t *testing.T) {
	for _, body := range []string{
		`{"data":[{"id":"model","context_window":777777,"max_output_tokens":32768,"supports_reasoning":false,"input_modalities":[],"supported_reasoning_levels":[]}]}`,
		`{"models":[{"name":"models/model","inputTokenLimit":777777,"outputTokenLimit":32768,"supportsReasoning":false,"inputModalities":[],"supportedReasoningLevels":[]}]}`,
		`{"models":{"model":{"maxTokens":777777,"maxOutputTokens":32768,"supportsThinking":false,"inputModalities":[],"supportedReasoningLevels":[]}}}`,
	} {
		metadata, err := Parse([]byte(body), []string{"model"})
		require.NoError(t, err)
		require.JSONEq(t, `777777`, string(metadata["model"]["context_window"]))
		require.JSONEq(t, `32768`, string(metadata["model"]["max_output_tokens"]))
		require.Equal(t, "false", string(metadata["model"]["supports_reasoning"]))
		require.Equal(t, "[]", string(metadata["model"]["input_modalities"]))
	}
}
func TestCatalogBoundsAndUnknownVersion(t *testing.T) {
	for _, body := range []string{`{"data":[{"id":"model"},{"id":"model","context_window":1}]}`, `{"data":[null]}`, `{"models":{"model":null}}`} {
		_, err := Parse([]byte(body), []string{"model"})
		require.Error(t, err)
	}
	_, err := Parse([]byte(strings.Repeat("x", MaxBodyBytes+1)), nil)
	require.Error(t, err)
	c := &Catalog{Models: []string{"bad id"}}
	_, err = c.Snapshot("fixture", time.Now())
	require.Error(t, err)
	require.Nil(t, ReadSnapshot(map[string]any{ExtraKey: map[string]any{"version": 99, "models": map[string]any{"x": map[string]any{"context_window": 123}}}}))
}
func TestSnapshotRemovesMissingModelsAndDoesNotMutateInput(t *testing.T) {
	d := Descriptor{"context_window": json.RawMessage(`123`), "token": json.RawMessage(`"do-not-store"`)}
	c := &Catalog{Models: []string{"x"}, Metadata: map[string]Descriptor{"x": d, "removed": d}}
	s, err := c.Snapshot("fixture", time.Now())
	require.NoError(t, err)
	require.NotContains(t, s.Models, "removed")
	require.NotContains(t, s.Models["x"], "token")
	require.Contains(t, d, "token")
	merged := Fill(Descriptor{"supports_reasoning": json.RawMessage(`false`)}, KnownFallback("gpt-6.1-sol"))
	require.NotContains(t, merged, "supported_reasoning_levels")
}

func TestRecommendedMappingsRecognizeNonstandardSeedreamNames(t *testing.T) {
	recommended := RecommendedMappings([]string{
		"破甲图片-Seedream-5.0-pro",
		"破甲图片-Seedream-5.0-pro2k",
		"seedream5",
	})
	require.Equal(t, map[string]string{
		"Seedream-5.0-pro":  "破甲图片-Seedream-5.0-pro",
		"Seedream-5.0-pro2": "破甲图片-Seedream-5.0-pro2k",
	}, recommended)
}

func TestRecommendedMappingsKeepVariantsAndOmitAmbiguity(t *testing.T) {
	ids := []string{"a-seedance-2.5-720p", "b-seedance-2.5-720p", "a-seedance-2.5-fast-4k", "gpt-image-2.6-flare", "vendor-gpt-image-2.6-flare", "vendor-gpt-image-2.6-sunburst"}
	mappings := RecommendedMappings(ids)
	require.NotContains(t, mappings, "seedance-2.5-720p")
	require.NotContains(t, mappings, "gpt-image-2.6-flare")
	require.Equal(t, "a-seedance-2.5-fast-4k", mappings["seedance-2.5-fast-4k"])
	require.Equal(t, "vendor-gpt-image-2.6-sunburst", mappings["gpt-image-2.6-sunburst"])
}

func TestEndpointModalitiesAndMediaIDValidation(t *testing.T) {
	d := Normalize(Descriptor{"supported_endpoint_types": json.RawMessage(`["image-generation","openai","openai-video"]`)}, "opaque")
	modes, present := OutputModalities(d)
	require.True(t, present)
	require.Equal(t, []string{"image", "video"}, modes)
	d["output_modalities"] = json.RawMessage(`["text"]`)
	modes, _ = OutputModalities(Normalize(d, "opaque"))
	require.Equal(t, []string{"text"}, modes)
	require.False(t, ValidID("wan 3.0"))
	require.True(t, ValidMediaID("wan 3.0"))
	for _, id := range []string{" model", "model ", "bad\nmodel", "model*"} {
		require.False(t, ValidMediaID(id))
	}
}

func TestSnapshotModelOnlyReadsSelectedID(t *testing.T) {
	snapshot := &Snapshot{Version: Version, Models: map[string]Descriptor{
		"future": {"supported_reasoning_levels": json.RawMessage(`["low","high"]`)},
	}}
	extra := map[string]any{ExtraKey: snapshot}
	want := Normalize(snapshot.Models["future"], "future")
	require.Equal(t, want, SnapshotModel(extra, "future"))
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	var stored map[string]any
	require.NoError(t, json.Unmarshal(raw, &stored))
	extra[ExtraKey] = stored
	// 邻近条目不可编码时也不应影响当前模型。
	storedModels, ok := stored["models"].(map[string]any)
	require.True(t, ok)
	storedModels["other"] = make(chan int)
	require.Equal(t, want, SnapshotModel(extra, "future"))
	require.Nil(t, SnapshotModel(extra, "unknown"))
	stored["version"] = Version + 1
	require.Nil(t, SnapshotModel(extra, "future"))
}

func TestSnapshotModelUsesMultimodalIDValidation(t *testing.T) {
	catalog := &Catalog{Models: []string{"wan 3.0"}}
	snapshot, err := catalog.Snapshot("multimodal", time.Now())
	require.NoError(t, err)
	extra := map[string]any{ExtraKey: snapshot}
	require.Nil(t, LookupModel(snapshot.Models, "wan 3.0"))
	require.NotNil(t, SnapshotModel(extra, "wan 3.0"))
	extra[ExtraKey] = *snapshot
	require.NotNil(t, SnapshotModel(extra, "wan 3.0"))

	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	var stored map[string]any
	require.NoError(t, json.Unmarshal(raw, &stored))
	extra[ExtraKey] = stored
	require.NotNil(t, SnapshotModel(extra, "wan 3.0"))

	ordinary, err := (&Catalog{Models: []string{"wan 3.0"}}).Snapshot("fixture", time.Now())
	require.Error(t, err)
	require.Nil(t, ordinary)
}

func TestReasoningLevelsPreserveExplicitCapability(t *testing.T) {
	for _, tc := range []struct {
		name       string
		descriptor Descriptor
		want       []string
		declared   bool
	}{
		{"none and low", Descriptor{
			"supported_reasoning_levels": json.RawMessage(`["none","low","high"]`),
		}, []string{"none", "low", "high"}, true},
		{"object levels", Descriptor{
			"supported_reasoning_levels": json.RawMessage(`[{"effort":"low","description":"fast"},{"effort":"medium"}]`),
		}, []string{"low", "medium"}, true},
		{"reasoning disabled", Descriptor{
			"supports_reasoning": json.RawMessage(`false`),
		}, nil, true},
		{"explicit empty", Descriptor{
			"supported_reasoning_levels": json.RawMessage(`[]`),
		}, []string{}, true},
		{"missing", Descriptor{}, nil, false},
		{"malformed", Descriptor{
			"supported_reasoning_levels": json.RawMessage(`[{"description":"missing effort"}]`),
		}, nil, false},
		{"blank level", Descriptor{
			"supported_reasoning_levels": json.RawMessage(`[" "]`),
		}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, declared := ReasoningLevels(tc.descriptor)
			require.Equal(t, tc.declared, declared)
			require.Equal(t, tc.want, got)
		})
	}
}
