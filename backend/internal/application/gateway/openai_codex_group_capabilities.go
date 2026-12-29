package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/modelcatalog"
	"github.com/tidwall/gjson"
)

// 只读本地可调度账号。清单先按账号投影别名，最后再判断客户端的 ETag。
func (s *OpenAIGatewayService) ProjectCodexGroupManifest(ctx context.Context, manifest *CodexModelsManifest, group *domain.Group, selected *domain.Account, etag string) (*CodexModelsManifest, error) {
	if manifest == nil || group == nil || group.Platform != domain.PlatformOpenAI || s.accountRepo == nil || manifest.NotModified {
		return codexModelsManifestForClient(manifest, etag), nil
	}
	accounts, err := s.accountRepo.ListSchedulableByGroupID(ctx, group.ID)
	if err != nil {
		// 账号清单已经可用，分组能力查询失败时仍沿用它，后续照常过滤模型。
		slog.WarnContext(ctx, "openai.codex_group_capabilities_unavailable", "group_id", group.ID, "error", err)
		return codexModelsManifestForClient(manifest, etag), nil
	}
	if len(accounts) < 2 {
		return codexModelsManifestForClient(manifest, etag), nil
	}
	env, entries, err := codexMappingCatalogEntries(manifest.Body)
	if err != nil {
		return nil, err
	}
	fallbacks := make(codexCapabilityFallbacks)
	changed := false
	for i, raw := range entries {
		var entry modelcatalog.Descriptor
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		id := gjson.GetBytes(raw, "slug").Str
		if !modelcatalog.ValidID(id) {
			continue
		}
		if projected := fallbacks.project(entry, id, accounts, group, selected); projected != nil {
			normalizeCodexReasoningLevels(projected)
			entries[i], err = json.Marshal(projected)
			if err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if !changed {
		return codexModelsManifestForClient(manifest, etag), nil
	}
	env["models"], err = json.Marshal(entries)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	return catalogForClient(body, etag), nil
}

type codexCapabilities struct {
	levels            []string
	disabled          bool
	window, maxWindow int64
}

func codexDeclaredCapabilities(d modelcatalog.Descriptor) codexCapabilities {
	levels, declared := modelcatalog.ReasoningLevels(d)
	caps := codexCapabilities{levels: levels, disabled: declared && levels == nil}
	caps.window = gjson.ParseBytes(d["context_window"]).Int()
	caps.maxWindow = gjson.ParseBytes(d["max_context_window"]).Int()
	if caps.maxWindow == 0 {
		caps.maxWindow = caps.window
	} else if caps.window == 0 {
		caps.window = caps.maxWindow
	}
	return caps
}

// 仅在当前清单内缓存内置能力。公开名相同的账号可能映射到不同目标。
type codexCapabilityFallbacks map[string]codexCapabilities

func (fallbacks codexCapabilityFallbacks) resolve(d modelcatalog.Descriptor, target string) codexCapabilities {
	caps := codexDeclaredCapabilities(d)
	if caps.window > 0 && (caps.disabled || caps.levels != nil) {
		return caps
	}
	fallback, cached := fallbacks[target]
	if !cached {
		fallback = codexDeclaredCapabilities(CodexKnownModelFallback(target))
		fallbacks[target] = fallback
	}
	if caps.levels == nil && !caps.disabled {
		caps.levels, caps.disabled = fallback.levels, fallback.disabled
	}
	if caps.window == 0 {
		caps.window, caps.maxWindow = fallback.window, fallback.maxWindow
	}
	return caps
}

func (fallbacks codexCapabilityFallbacks) project(entry modelcatalog.Descriptor, id string, accounts []domain.Account, group *domain.Group, selected *domain.Account) modelcatalog.Descriptor {
	var routed []int64
	if group != nil {
		routed = group.GetRoutingAccountIDs(id)
	}
	var common codexCapabilities
	count, knownReasoning, windows := 0, 0, 0
	for i := range accounts {
		account := &accounts[i]
		if !account.IsOpenAI() || (len(routed) > 0 && !slices.Contains(routed, account.ID)) || !account.IsModelSupported(id) {
			continue
		}
		target := domain.ResolveOpenAIAccountUpstreamModelForRequest(account, id, false)
		var metadata modelcatalog.Descriptor
		if selected != nil && selected.ID == account.ID {
			metadata = entry
			if entry["supported_reasoning_levels"] == nil && entry["supports_reasoning"] == nil {
				metadata = modelcatalog.Fill(entry, accountModelMetadata(account, target))
			}
		} else {
			metadata = accountModelMetadata(account, target)
		}
		caps := fallbacks.resolve(metadata, target)
		if count == 0 {
			common.levels, common.disabled = slices.Clone(caps.levels), caps.disabled
		} else {
			common.levels = slices.DeleteFunc(common.levels, func(level string) bool { return !slices.Contains(caps.levels, level) })
			common.disabled = common.disabled && caps.disabled
		}
		count++
		if caps.levels != nil || caps.disabled {
			knownReasoning++
		}
		if caps.window > 0 {
			if windows == 0 {
				common.window, common.maxWindow = caps.window, caps.maxWindow
			} else {
				common.window = min(common.window, caps.window)
				common.maxWindow = min(common.maxWindow, caps.maxWindow)
			}
			windows++
		}
	}
	if count == 0 || (count == 1 && selected != nil && len(routed) == 0) {
		return nil
	}
	before := codexDeclaredCapabilities(entry)
	out := maps.Clone(entry)
	projectCodexReasoning(out, before.levels, common.levels, common.disabled, knownReasoning == count)
	// 保留来源清单的输入模态，避免单个纯文本账号影响整个分组。
	if windows > 0 && (windows == count || before.window > 0) {
		if before.window > 0 {
			common.window = min(common.window, before.window)
			common.maxWindow = min(common.maxWindow, before.maxWindow)
		}
		out["context_window"], _ = json.Marshal(min(common.window, common.maxWindow))
		if entry["max_context_window"] != nil {
			out["max_context_window"], _ = json.Marshal(common.maxWindow)
		}
	}
	if maps.EqualFunc(entry, out, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
		return nil
	}
	return out
}

func projectCodexReasoning(out modelcatalog.Descriptor, original, common []string, allDisabled, allKnown bool) {
	if len(common) == 0 {
		if !allKnown {
			return
		}
		delete(out, "supported_reasoning_levels")
		delete(out, "default_reasoning_level")
		delete(out, "supports_reasoning")
		if allDisabled {
			out["supports_reasoning"] = json.RawMessage("false")
		}
		return
	}
	// 保留已发布档位的顺序、描述和扩展字段。路由目标不同才补充新的档位。
	defaultLevel := strings.ToLower(strings.TrimSpace(gjson.ParseBytes(out["default_reasoning_level"]).Str))
	if len(original) == len(common) && !slices.ContainsFunc(original, func(v string) bool { return !slices.Contains(common, v) }) && (defaultLevel == "" || slices.Contains(common, defaultLevel)) {
		return
	}
	var values []json.RawMessage
	_ = json.Unmarshal(out["supported_reasoning_levels"], &values)
	kept := make([]json.RawMessage, 0, len(common))
	for _, level := range common {
		if i := slices.Index(original, level); i >= 0 {
			kept = append(kept, values[i])
		} else {
			raw, _ := json.Marshal(level)
			kept = append(kept, raw)
		}
	}
	out["supported_reasoning_levels"], _ = json.Marshal(kept)
	if !slices.Contains(common, defaultLevel) {
		out["default_reasoning_level"], _ = json.Marshal(common[0])
	}
	if string(out["supports_reasoning"]) == "false" {
		delete(out, "supports_reasoning")
	}
}
