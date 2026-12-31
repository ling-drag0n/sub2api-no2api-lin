package settings

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

const (
	SettingKeyOpenAIWebSocketIngressMode    = "openai_websocket_ingress_mode"
	SettingKeyOpenAIWebSocketIngressEnabled = "openai_websocket_ingress_enabled"

	OpenAIWebSocketIngressModeAuto     = "auto"
	OpenAIWebSocketIngressModeEnabled  = "enabled"
	OpenAIWebSocketIngressModeDisabled = "disabled"

	openAIWebSocketIngressDBTimeout = 5 * time.Second
	openAIWebSocketIngressCacheTTL  = 60 * time.Second
)

type cachedOpenAIWebSocketIngressMode struct {
	mode      string
	expiresAt time.Time
}

func validOpenAIWebSocketIngressMode(mode string) bool {
	switch mode {
	case OpenAIWebSocketIngressModeAuto, OpenAIWebSocketIngressModeEnabled, OpenAIWebSocketIngressModeDisabled:
		return true
	default:
		return false
	}
}

func (s *SettingService) GetOpenAIWebSocketIngressMode(ctx context.Context) (string, error) {
	if s == nil || s.settingRepo == nil {
		return OpenAIWebSocketIngressModeAuto, nil
	}
	mode, err := s.settingRepo.GetValue(ctx, SettingKeyOpenAIWebSocketIngressMode)
	if err == nil {
		mode = strings.ToLower(strings.TrimSpace(mode))
		if mode == "" {
			return s.getOpenAIWebSocketIngressLegacyMode(ctx)
		}
		if !validOpenAIWebSocketIngressMode(mode) {
			return "", fmt.Errorf("invalid OpenAI WebSocket ingress mode %q", mode)
		}
		return mode, nil
	}
	if !errors.Is(err, domain.ErrSettingNotFound) {
		return "", fmt.Errorf("get OpenAI WebSocket ingress mode: %w", err)
	}
	return s.getOpenAIWebSocketIngressLegacyMode(ctx)
}

func (s *SettingService) getOpenAIWebSocketIngressLegacyMode(ctx context.Context) (string, error) {
	value, err := s.settingRepo.GetValue(ctx, SettingKeyOpenAIWebSocketIngressEnabled)
	if err != nil {
		if errors.Is(err, domain.ErrSettingNotFound) {
			return OpenAIWebSocketIngressModeAuto, nil
		}
		return "", fmt.Errorf("get legacy OpenAI WebSocket ingress setting: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return OpenAIWebSocketIngressModeAuto, nil
	case "true":
		return OpenAIWebSocketIngressModeEnabled, nil
	case "false":
		return OpenAIWebSocketIngressModeDisabled, nil
	default:
		return "", fmt.Errorf("invalid legacy OpenAI WebSocket ingress setting %q", value)
	}
}

func (s *SettingService) SetOpenAIWebSocketIngressMode(ctx context.Context, mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if !validOpenAIWebSocketIngressMode(mode) {
		return fmt.Errorf("mode must be auto, enabled, or disabled")
	}
	if s == nil || s.settingRepo == nil {
		return fmt.Errorf("setting repository is unavailable")
	}
	s.openAIWebSocketIngressMu.Lock()
	defer s.openAIWebSocketIngressMu.Unlock()
	if err := s.settingRepo.Set(ctx, SettingKeyOpenAIWebSocketIngressMode, mode); err != nil {
		return err
	}
	s.openAIWebSocketIngressCache.Store(newCachedOpenAIWebSocketIngressMode(mode))
	return nil
}

func (s *SettingService) ResolveOpenAIWebSocketIngressMode(ctx context.Context) string {
	if s == nil {
		return OpenAIWebSocketIngressModeAuto
	}
	if cached := s.openAIWebSocketIngressCache.Load(); cached != nil && time.Now().Before(cached.expiresAt) {
		return cached.mode
	}
	result, _, _ := s.openAIWebSocketIngressSF.Do(SettingKeyOpenAIWebSocketIngressMode, func() (any, error) {
		cached := s.openAIWebSocketIngressCache.Load()
		if cached != nil && time.Now().Before(cached.expiresAt) {
			return cached.mode, nil
		}
		if ctx == nil {
			ctx = context.Background()
		}
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIWebSocketIngressDBTimeout)
		defer cancel()
		mode, err := s.GetOpenAIWebSocketIngressMode(dbCtx)
		if err != nil {
			if cached := s.openAIWebSocketIngressCache.Load(); cached != nil {
				return cached.mode, nil
			}
			return OpenAIWebSocketIngressModeAuto, nil
		}
		// 刷新期间管理员可能已保存新值，旧查询不能覆盖新的入口模式。
		next := newCachedOpenAIWebSocketIngressMode(mode)
		if !s.openAIWebSocketIngressCache.CompareAndSwap(cached, next) {
			return s.openAIWebSocketIngressCache.Load().mode, nil
		}
		return mode, nil
	})
	if mode, ok := result.(string); ok && validOpenAIWebSocketIngressMode(mode) {
		return mode
	}
	return OpenAIWebSocketIngressModeAuto
}

func newCachedOpenAIWebSocketIngressMode(mode string) *cachedOpenAIWebSocketIngressMode {
	return &cachedOpenAIWebSocketIngressMode{mode: mode, expiresAt: time.Now().Add(openAIWebSocketIngressCacheTTL)}
}

type openAIWSAdaptiveIngressContextKey struct{}

// WithOpenAIWSAdaptiveIngress 保留升级时的自动模式，供该连接后续握手使用。
func WithOpenAIWSAdaptiveIngress(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAIWSAdaptiveIngressContextKey{}, true)
}

func OpenAIWSAdaptiveIngressFromContext(ctx context.Context) bool {
	active, _ := ctx.Value(openAIWSAdaptiveIngressContextKey{}).(bool)
	return active
}
