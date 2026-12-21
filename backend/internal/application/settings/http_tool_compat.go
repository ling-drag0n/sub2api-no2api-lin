package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/logger"
	"github.com/tidwall/gjson"
)

const (
	HTTPToolCompatOff    = "off"
	HTTPToolCompatShadow = "shadow"
	HTTPToolCompatOn     = "on"

	httpToolCompatSelected      = "selected"
	httpToolCompatAll           = "all"
	httpToolCompatMaxAPIKeyID   = int64(9007199254740991)
	httpToolCompatSyncInterval  = 5 * time.Second
	httpToolCompatReloadTimeout = 3 * time.Second
)

// HTTPToolCompatSettings is the redacted runtime policy for Responses tool
// compatibility. It intentionally contains API-key IDs only, never credentials.
type HTTPToolCompatSettings struct {
	Mode      string  `json:"mode"`
	Scope     string  `json:"scope"`
	APIKeyIDs []int64 `json:"api_key_ids"`
}

type persistedHTTPToolCompatSettings struct {
	HTTPToolCompatSettings
	Revision uint64 `json:"revision"`
}

type httpToolCompatRuntimeSnapshot struct {
	Settings       HTTPToolCompatSettings
	Revision       uint64 // 本进程代次，读取失败而临时关闭时也要推进
	sourceRevision uint64 // 持久版本，用于识别两次轮询间的 on → off → on
}

func defaultHTTPToolCompatSettings() HTTPToolCompatSettings {
	return HTTPToolCompatSettings{
		Mode:      HTTPToolCompatOff,
		Scope:     httpToolCompatSelected,
		APIKeyIDs: []int64{},
	}
}

func normalizeHTTPToolCompatSettings(value HTTPToolCompatSettings) (HTTPToolCompatSettings, error) {
	mode := strings.ToLower(strings.TrimSpace(value.Mode))
	switch mode {
	case HTTPToolCompatOff, HTTPToolCompatShadow, HTTPToolCompatOn:
	default:
		return HTTPToolCompatSettings{}, fmt.Errorf("mode must be one of off|shadow|on")
	}

	scope := strings.ToLower(strings.TrimSpace(value.Scope))
	switch scope {
	case httpToolCompatSelected, httpToolCompatAll:
	default:
		return HTTPToolCompatSettings{}, fmt.Errorf("scope must be one of selected|all")
	}

	ids := append([]int64{}, value.APIKeyIDs...)
	for _, id := range ids {
		if id <= 0 || id > httpToolCompatMaxAPIKeyID {
			return HTTPToolCompatSettings{}, fmt.Errorf("api_key_ids must contain IDs between 1 and %d", httpToolCompatMaxAPIKeyID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 100 {
		return HTTPToolCompatSettings{}, fmt.Errorf("api_key_ids must contain at most 100 IDs")
	}
	if scope == httpToolCompatAll && len(ids) != 0 {
		return HTTPToolCompatSettings{}, fmt.Errorf("api_key_ids must be empty when scope is all")
	}
	if scope == httpToolCompatSelected && mode != HTTPToolCompatOff && len(ids) == 0 {
		return HTTPToolCompatSettings{}, fmt.Errorf("api_key_ids must not be empty for shadow/on selected scope")
	}

	return HTTPToolCompatSettings{Mode: mode, Scope: scope, APIKeyIDs: ids}, nil
}

func equalHTTPToolCompatSettings(a, b HTTPToolCompatSettings) bool {
	return a.Mode == b.Mode && a.Scope == b.Scope && slices.Equal(a.APIKeyIDs, b.APIKeyIDs)
}

func cloneHTTPToolCompatSettings(value HTTPToolCompatSettings) HTTPToolCompatSettings {
	value.APIKeyIDs = slices.Clone(value.APIKeyIDs)
	return value
}

// DecodeHTTPToolCompatSettings 要求整份策略，不允许客户端提交内部版本号。
func DecodeHTTPToolCompatSettings(body []byte) (HTTPToolCompatSettings, bool) {
	value, ok := decodeHTTPToolCompatJSON(body, false)
	return value.HTTPToolCompatSettings, ok
}

func decodeHTTPToolCompatJSON(body []byte, persisted bool) (persistedHTTPToolCompatSettings, bool) {
	var value persistedHTTPToolCompatSettings
	if json.Unmarshal(body, &value) != nil || value.APIKeyIDs == nil {
		return persistedHTTPToolCompatSettings{}, false
	}
	// encoding/json 默认允许大小写别名、重复字段及未知字段，不能让它们扩大灰度范围。
	required := map[string]bool{"mode": true, "scope": true, "api_key_ids": true}
	if persisted {
		required["revision"] = true
	}
	valid := true
	gjson.ParseBytes(body).ForEach(func(k, v gjson.Result) bool {
		valid = required[k.Str] && v.Type != gjson.Null
		delete(required, k.Str)
		return valid
	})
	return value, valid && len(required) == 0
}

func (s *SettingService) readHTTPToolCompatSettings(ctx context.Context) (HTTPToolCompatSettings, uint64, error) {
	fallback := defaultHTTPToolCompatSettings()
	if s == nil || s.settingRepo == nil {
		return fallback, 0, nil
	}
	raw, err := s.settingRepo.GetValue(ctx, domain.SettingKeyHTTPToolCompatSettings)
	if err != nil {
		if errors.Is(err, domain.ErrSettingNotFound) {
			return fallback, 0, nil
		}
		return fallback, 0, fmt.Errorf("get HTTP tool compatibility settings: %w", err)
	}

	persisted, ok := decodeHTTPToolCompatJSON([]byte(raw), true)
	if !ok {
		// Invalid persisted control-plane data fails closed without preventing
		// the administrator from writing a valid replacement.
		return fallback, 0, nil
	}
	normalized, err := normalizeHTTPToolCompatSettings(persisted.HTTPToolCompatSettings)
	if err != nil {
		return fallback, 0, nil
	}
	return normalized, persisted.Revision, nil
}

// LoadHTTPToolCompatSettings refreshes the process-local snapshot. Request
// paths use the atomic snapshot and never query the settings repository.
func (s *SettingService) LoadHTTPToolCompatSettings(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.httpToolCompatSettingsMu.Lock()
	defer s.httpToolCompatSettingsMu.Unlock()

	next, sourceRevision, err := s.readHTTPToolCompatSettings(ctx)
	// 读取失败时回到原行为，不让失联节点一直沿用开启状态。管理员主动取消
	// 读取不属于配置故障，且不应影响其他请求。
	if !errors.Is(err, context.Canceled) {
		s.publishHTTPToolCompatSettings(next, sourceRevision)
	}
	return err
}

// 由配置写入和刷新共用，在 httpToolCompatSettingsMu 下调用。
func (s *SettingService) publishHTTPToolCompatSettings(next HTTPToolCompatSettings, sourceRevision uint64) {
	revision := sourceRevision
	if current := s.httpToolCompatSettings.Load(); current != nil {
		if current.sourceRevision == sourceRevision && equalHTTPToolCompatSettings(current.Settings, next) {
			return
		}
		if revision <= current.Revision {
			revision = current.Revision + 1
		}
	}
	s.httpToolCompatSettings.Store(&httpToolCompatRuntimeSnapshot{
		Settings:       next,
		Revision:       revision,
		sourceRevision: sourceRevision,
	})
}

// GetHTTPToolCompatSettings performs an exact control-plane read for admin
// responses and updates the local snapshot before returning it.
func (s *SettingService) GetHTTPToolCompatSettings(ctx context.Context) (HTTPToolCompatSettings, uint64, error) {
	if s == nil {
		return defaultHTTPToolCompatSettings(), 0, fmt.Errorf("setting service is unavailable")
	}
	if err := s.LoadHTTPToolCompatSettings(ctx); err != nil {
		return defaultHTTPToolCompatSettings(), 0, err
	}
	snapshot := s.httpToolCompatSettings.Load()
	if snapshot == nil {
		return defaultHTTPToolCompatSettings(), 0, nil
	}
	return cloneHTTPToolCompatSettings(snapshot.Settings), snapshot.Revision, nil
}

// SetHTTPToolCompatSettings persists a validated runtime policy and updates the
// local snapshot synchronously. The revision advances only when the policy
// changes, not when a caller refreshes the same value.
func (s *SettingService) SetHTTPToolCompatSettings(ctx context.Context, requested HTTPToolCompatSettings) (HTTPToolCompatSettings, error) {
	if s == nil || s.settingRepo == nil {
		return defaultHTTPToolCompatSettings(), fmt.Errorf("setting service is unavailable")
	}
	normalized, err := normalizeHTTPToolCompatSettings(requested)
	if err != nil {
		return HTTPToolCompatSettings{}, infraerrors.BadRequest("INVALID_HTTP_TOOL_COMPAT_SETTINGS", err.Error())
	}

	s.httpToolCompatSettingsMu.Lock()
	defer s.httpToolCompatSettingsMu.Unlock()

	persisted, persistedRevision, err := s.readHTTPToolCompatSettings(ctx)
	if err != nil {
		return HTTPToolCompatSettings{}, err
	}
	if !equalHTTPToolCompatSettings(persisted, normalized) {
		persistedRevision++
	}

	payload := persistedHTTPToolCompatSettings{
		HTTPToolCompatSettings: normalized,
		Revision:               persistedRevision,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return HTTPToolCompatSettings{}, fmt.Errorf("encode HTTP tool compatibility settings: %w", err)
	}
	if err := s.settingRepo.Set(ctx, domain.SettingKeyHTTPToolCompatSettings, string(raw)); err != nil {
		return HTTPToolCompatSettings{}, fmt.Errorf("set HTTP tool compatibility settings: %w", err)
	}
	s.publishHTTPToolCompatSettings(normalized, persistedRevision)
	return cloneHTTPToolCompatSettings(normalized), nil
}

// HTTPToolCompatForKey returns the current mode for one API key without any
// repository access. A nil service, invalid ID, or non-selected key is off.
func (s *SettingService) HTTPToolCompatForKey(apiKeyID int64) (mode string, revision uint64) {
	if s == nil || apiKeyID <= 0 {
		return HTTPToolCompatOff, 0
	}
	snapshot := s.httpToolCompatSettings.Load()
	if snapshot == nil {
		return HTTPToolCompatOff, 0
	}
	settings := snapshot.Settings
	revision = snapshot.Revision
	if settings.Mode == HTTPToolCompatOff {
		return HTTPToolCompatOff, revision
	}
	if settings.Scope == httpToolCompatAll {
		return settings.Mode, revision
	}
	if _, ok := slices.BinarySearch(settings.APIKeyIDs, apiKeyID); ok {
		return settings.Mode, revision
	}
	return HTTPToolCompatOff, revision
}

// StartHTTPToolCompatSettingsSync keeps non-writer instances current without
// putting database work on the request path.
func (s *SettingService) StartHTTPToolCompatSettingsSync(ctx context.Context) {
	s.startHTTPToolCompatSettingsSync(ctx, httpToolCompatSyncInterval)
}

func (s *SettingService) startHTTPToolCompatSettingsSync(ctx context.Context, interval time.Duration) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if interval <= 0 {
		interval = httpToolCompatSyncInterval
	}
	s.httpToolCompatSettingsSyncOnce.Do(func() {
		go s.runHTTPToolCompatSettingsSync(ctx, interval)
	})
}

func (s *SettingService) runHTTPToolCompatSettingsSync(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reloadCtx, cancel := context.WithTimeout(ctx, httpToolCompatReloadTimeout)
			err := s.LoadHTTPToolCompatSettings(reloadCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.LegacyPrintf("service.setting", "Warning: refresh HTTP tool compatibility settings failed: %v", err)
			}
		}
	}
}
