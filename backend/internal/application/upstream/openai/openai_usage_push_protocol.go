package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	platformegress "github.com/DR-lin-eng/sub2api-no2api/internal/platform/egress"
)

const OpenAIUsagePushTopic = "codex-work-usage-push-v1"
const openAIUsageSnapshotWatchdog = 5 * time.Minute

var errUsageOwnerChanged = errors.New("usage account identity changed")

type openAIUsageSnapshotState struct {
	stream           string
	sequence         int64
	generated        int64
	published        int64
	minimumGenerated int64
}

func (s *openAIUsageSnapshotState) parse(raw []byte, expected *gatewayprotocol.OpenAIQuotaUsage, received time.Time) (*gatewayprotocol.OpenAIQuotaUsage, error) {
	var message struct {
		Type    string `json:"type"`
		Payload struct {
			Version   int                        `json:"version"`
			Stream    string                     `json:"stream_id"`
			Sequence  int64                      `json:"sequence"`
			Generated *int64                     `json:"generated_at_ms"`
			Published *int64                     `json:"change_published_at_ms"`
			Usage     map[string]json.RawMessage `json:"usage_by_client"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		return nil, fmt.Errorf("invalid usage snapshot")
	}
	p := message.Payload
	if message.Type != "usage.snapshot" || p.Version != 1 || p.Stream == "" || p.Sequence <= 0 || p.Generated == nil || *p.Generated < 0 || p.Published != nil && *p.Published < 0 {
		return nil, fmt.Errorf("unsupported usage snapshot")
	}
	var usage gatewayprotocol.OpenAIQuotaUsage
	if err := json.Unmarshal(p.Usage["electron"], &usage); err != nil {
		return nil, fmt.Errorf("missing electron usage")
	}
	if usage.UserID == "" || usage.UserID != expected.UserID || usage.AccountID != expected.AccountID || usage.PlanType == "" || usage.PlanType != expected.PlanType {
		return nil, fmt.Errorf("usage snapshot identity mismatch")
	}
	if usage.RateLimit == nil && len(usage.RateLimitsByLimitID) == 0 && len(usage.SpendControl) == 0 {
		return nil, fmt.Errorf("usage snapshot contains no quota")
	}
	if *p.Generated < s.minimumGenerated {
		return nil, nil
	}
	if s.stream != "" {
		if p.Stream != s.stream {
			return nil, fmt.Errorf("usage stream changed")
		}
		// 同一毫秒可以有多次额度变化，连续性由流内序号决定。
		if p.Sequence <= s.sequence || *p.Generated < s.generated || p.Published != nil && *p.Published < s.published {
			return nil, nil
		}
		if p.Sequence != s.sequence+1 {
			return nil, fmt.Errorf("usage snapshot gap")
		}
	}
	s.stream, s.sequence, s.generated = p.Stream, p.Sequence, *p.Generated
	if p.Published != nil {
		s.published = *p.Published
	}
	usage.ObservedAt = received.UTC()
	usage.FetchedAt = usage.ObservedAt.Unix()
	return &usage, nil
}

func ValidUsageWebSocketURL(value string) bool {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "wss" || u.User != nil || u.Fragment != "" || u.Port() != "" && u.Port() != "443" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "chatgpt.com" || strings.HasSuffix(host, ".chatgpt.com") || host == "openai.com" || strings.HasSuffix(host, ".openai.com")
}

func (s *OpenAIQuotaService) registerUsagePush(ctx context.Context, accountID int64, expected *gatewayprotocol.OpenAIQuotaUsage) (time.Duration, int64, error) {
	status, headers, body, err := s.usageHTTP(ctx, accountID, http.MethodPost, "/codex/notification/subscriptions", nil, nil)
	if err != nil || status < 200 || status >= 300 {
		return 0, 0, fmt.Errorf("usage subscription unavailable")
	}
	var result struct {
		AccountID      string `json:"account_id"`
		AccountUserID  string `json:"account_user_id"`
		RenewalSeconds int64  `json:"renewal_seconds"`
	}
	if err := json.Unmarshal(body, &result); err != nil || result.AccountID != expected.AccountID || result.AccountUserID == "" || result.RenewalSeconds <= 0 || result.RenewalSeconds > 86400 {
		return 0, 0, fmt.Errorf("invalid usage subscription")
	}
	account, err := s.quotaCredentialAccount(ctx, accountID)
	if err != nil {
		return 0, 0, err
	}
	if id := account.GetCredential("account_user_id"); id != "" && id != result.AccountUserID {
		return 0, 0, fmt.Errorf("usage subscription identity mismatch")
	}
	if !strings.EqualFold(gatewayprotocol.OpenAIQuotaWorkspaceID(account), expected.AccountID) {
		return 0, 0, errUsageOwnerChanged
	}
	watermark, _ := strconv.ParseInt(headers.Get("X-OpenAI-Codex-Initial-Snapshot-At-Ms"), 10, 64)
	return min(time.Duration(result.RenewalSeconds)*time.Second*9/10, 5*time.Minute), watermark, nil
}

func (s *OpenAIQuotaService) runUsagePush(ctx context.Context, target gatewayprotocol.OpenAIUsageSnapshotTarget, emit func(OpenAIUsagePushEvent)) error {
	accountID := target.AccountID
	setupCtx, setupCancel := context.WithTimeout(ctx, 35*time.Second)
	defer setupCancel()
	repo, ok := s.accountRepo.(gatewayprotocol.OpenAIUsageSnapshotRepository)
	if !ok {
		return errors.New("usage snapshot repository is not configured")
	}
	// Retain the existing HTTP read as a baseline while the first push is
	// pending, and establish the authoritative account/user/plan identity.
	baseline, err := s.QueryUsage(setupCtx, accountID)
	if err != nil {
		return err
	}
	if baseline.UserID == "" || baseline.AccountID == "" || baseline.PlanType == "" {
		return fmt.Errorf("usage push identity unavailable")
	}
	// 旧导入账号可能只有工作区；此时以首次响应锁定流内用户，写库仍精确匹配原凭据字段。
	if !strings.EqualFold(target.Workspace, baseline.AccountID) || target.User != "" && target.User != baseline.UserID {
		return errUsageOwnerChanged
	}
	// Persist the HTTP baseline even when discovery/WS is unavailable. The
	// background retry then keeps quota available without a browser request.
	if err := persistUsagePushSnapshot(setupCtx, repo, target, baseline); err != nil {
		return err
	}
	emit(OpenAIUsagePushEvent{Type: "quota", Transport: "polling", Quota: baseline})
	status, _, discovery, err := s.usageHTTP(setupCtx, accountID, http.MethodGet, "/celsius/ws/user", nil, nil)
	if err != nil || status != 200 {
		return fmt.Errorf("usage push discovery unavailable")
	}
	var endpoint struct {
		URL string `json:"websocket_url"`
	}
	if err := json.Unmarshal(discovery, &endpoint); err != nil || !ValidUsageWebSocketURL(endpoint.URL) {
		return fmt.Errorf("invalid usage push endpoint")
	}
	account, err := s.quotaCredentialAccount(setupCtx, accountID)
	if err != nil {
		return err
	}
	var route platformegress.Route
	if _, _, _, _, err := s.prepareUpstreamCall(setupCtx, accountID, &route); err != nil {
		return err
	}
	dialer := s.usagePushDialer
	if dialer == nil {
		dialer = openaiws.NewConfiguredOpenAIWSClientDialer(s.cfg)
	}
	// The discovery URL carries its own short-lived authorization. The App
	// opens it without OAuth headers; never forward bearer tokens to it.
	conn, _, _, err := openaiws.DialOpenAIWSRouteWithProfile(dialer, setupCtx, endpoint.URL, http.Header{}, route, s.quotaTLSProfile(account))
	if err != nil {
		return fmt.Errorf("usage push connection failed")
	}
	readCtx, cancelRead := context.WithCancel(ctx)
	readerDone := make(chan struct{})
	defer func() { cancelRead(); _ = conn.Close(); <-readerDone }()
	type frame struct {
		data     []byte
		err      error
		received time.Time
	}
	frames := make(chan frame, 1)
	go func() {
		defer close(readerDone)
		for {
			data, err := conn.ReadMessage(readCtx)
			if len(data) > 1<<20 {
				err = fmt.Errorf("usage push frame exceeds size limit")
			}
			select {
			case frames <- frame{data: data, err: err, received: time.Now()}:
			case <-readCtx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	command := func(id int, value any) error {
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return conn.WriteJSON(writeCtx, []any{map[string]any{"id": id, "command": value}})
	}
	if err := command(1, map[string]any{"type": "connect", "presence": map[string]any{"type": "presence", "state": "foreground"}}); err != nil {
		return err
	}
	if err := command(2, map[string]any{"type": "subscribe", "topic_id": OpenAIUsagePushTopic}); err != nil {
		return err
	}
	presence := map[string]any{"type": "presence", "state": "foreground", "metadata": map[string]any{"codex_usage_push": true, "codex_usage_client": "electron"}}
	connected, subscribed, present := false, false, false
	registered, hasSnapshot := false, false
	lastPresence := time.Now()
	requestID := 3
	state := &openAIUsageSnapshotState{}
	var pending map[string]any
	persist := func() error {
		if len(pending) == 0 {
			return nil
		}
		err := persistUsagePushUpdates(ctx, repo, target, pending)
		if err == nil {
			pending = nil
		} else if err != errUsageOwnerChanged {
			return nil // 暂时写入失败，下一轮合并重试。
		}
		return err
	}
	defer func() {
		// 主动换流或失去租约后不再补写，避免覆盖接管方的快照。
		if ctx.Err() == nil {
			_ = persist()
		}
	}()
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	flush := time.NewTicker(5 * time.Second)
	defer flush.Stop()
	renew := time.NewTimer(24 * time.Hour)
	defer renew.Stop()
	now := time.Now()
	resetAt := now.Add(nextUsageResetDelay(baseline, now))
	reset := time.NewTimer(min(time.Until(resetAt), openAIUsageSnapshotWatchdog))
	defer reset.Stop()
	resetTimer := func(usage *gatewayprotocol.OpenAIQuotaUsage) {
		now := time.Now()
		next := now.Add(nextUsageResetDelay(usage, now))
		// 推送可能只含一个窗口，不能把基线或另一窗口已安排的复查推迟。
		if resetAt.IsZero() || next.Before(resetAt) {
			resetAt = next
		}
		// 心跳不证明额度有更新。持续静默时也走现有的 HTTP 复查，不必断开健康的 WS。
		reset.Reset(min(time.Until(resetAt), openAIUsageSnapshotWatchdog))
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-setupCtx.Done():
			if !hasSnapshot {
				return fmt.Errorf("initial usage snapshot timed out")
			}
			// Once initialized, use the lifetime context, not the setup deadline.
			setupCtx = context.Background()
		case <-flush.C:
			if err := persist(); err != nil {
				return err
			}
		case <-heartbeat.C:
			if time.Since(lastPresence) > 35*time.Second {
				return fmt.Errorf("usage push presence lost")
			}
			requestID++
			if err := command(requestID, presence); err != nil {
				return err
			}
		case <-renew.C:
			fresh, err := s.quotaCredentialAccount(ctx, accountID)
			if err != nil {
				return err
			}
			var freshRoute platformegress.Route
			if _, _, _, _, err := s.prepareUpstreamCall(ctx, accountID, &freshRoute); err != nil {
				return err
			}
			if !strings.EqualFold(gatewayprotocol.OpenAIQuotaWorkspaceID(fresh), gatewayprotocol.OpenAIQuotaWorkspaceID(account)) || fresh.GetChatGPTUserID() != account.GetChatGPTUserID() || fmt.Sprint(freshRoute) != fmt.Sprint(route) {
				return errUsageOwnerChanged
			}
			delay, _, err := s.registerUsagePush(ctx, accountID, baseline)
			if err != nil {
				return err
			}
			renew.Reset(delay)
		case <-reset.C:
			// 静默补查与窗口共用定时器，提前触发时仍保留已知的重置点。
			resetAt = usageResetDeadlineAfterTimer(time.Now(), resetAt)
			usage, err := s.queryQuotaWindows(ctx, accountID)
			if err != nil {
				return fmt.Errorf("usage reset refresh failed")
			}
			if usage.UserID != baseline.UserID || usage.AccountID != baseline.AccountID || usage.PlanType != baseline.PlanType {
				return errUsageOwnerChanged
			}
			pending, _ = mergeUsagePushUpdates(pending, target, usage)
			if err := persist(); err != nil {
				return err
			}
			transport := "polling"
			if hasSnapshot {
				transport = "websocket"
			}
			emit(OpenAIUsagePushEvent{Type: "quota", Transport: transport, Quota: usage})
			resetTimer(usage)
		case frame := <-frames:
			if frame.err != nil {
				return fmt.Errorf("usage push disconnected")
			}
			var messages []struct {
				ID      int             `json:"id"`
				Reply   json.RawMessage `json:"reply"`
				Type    string          `json:"type"`
				Topic   string          `json:"topic_id"`
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal(frame.data, &messages); err != nil {
				var control struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(frame.data, &control) == nil && control.Type != "" && control.Type != "error" {
					continue
				}
				return fmt.Errorf("invalid usage push frame")
			}
			for _, message := range messages {
				if message.ID != 0 {
					var reply struct {
						Type  string `json:"type"`
						Topic string `json:"topic_id"`
					}
					if json.Unmarshal(message.Reply, &reply) != nil {
						return fmt.Errorf("invalid usage push reply")
					}
					switch message.ID {
					case 1:
						if reply.Type != "connect" {
							return fmt.Errorf("usage connect rejected")
						}
						connected = true
						if err := command(3, presence); err != nil {
							return err
						}
					case 2:
						if reply.Type != "subscribe" || reply.Topic != OpenAIUsagePushTopic {
							return fmt.Errorf("usage subscribe rejected")
						}
						subscribed = true
					default:
						if reply.Type == "presence" {
							present = true
							lastPresence = time.Now()
						}
					}
					if connected && subscribed && present && !registered {
						delay, watermark, err := s.registerUsagePush(setupCtx, accountID, baseline)
						if err != nil {
							return err
						}
						registered = true
						state.minimumGenerated = watermark
						renew.Reset(delay)
					}
					continue
				}
				if message.Type != "message" || message.Topic != OpenAIUsagePushTopic {
					continue
				}
				if !registered {
					continue
				}
				usage, err := state.parse(message.Payload, baseline, frame.received)
				if err != nil {
					return err
				}
				if usage == nil {
					continue
				}
				// 窗口推送未带卡数时保持缺省，不能把握手前的余额标成最新采样。
				var observedWindow bool
				pending, observedWindow = mergeUsagePushUpdates(pending, target, usage)
				if !hasSnapshot {
					hasSnapshot = true
					setupCancel()
					setupCtx = context.Background()
					if err := persist(); err != nil {
						return err
					}
				}
				emit(OpenAIUsagePushEvent{Type: "quota", Transport: "websocket", Quota: usage})
				if observedWindow {
					resetTimer(usage)
				}
			}
		}
	}
}

func usageResetDeadlineAfterTimer(now, resetAt time.Time) time.Time {
	if now.Before(resetAt) {
		return resetAt
	}
	return time.Time{}
}

func nextUsageResetDelay(usage *gatewayprotocol.OpenAIQuotaUsage, now time.Time) time.Duration {
	next := 24 * time.Hour
	consider := func(at int64) {
		if at <= usage.FetchedAt {
			return // 已确认空闲的窗口可能返回 reset_at == fetched_at。
		}
		delay := time.Unix(at, 0).Add(time.Second).Sub(now)
		if delay <= 0 && usage.FetchedAt > 0 {
			next = 0 // 建连期间已跨过基线的重置点。
		} else if delay > 0 && delay < next {
			next = delay
		}
	}
	limits := []*gatewayprotocol.OpenAIRateLimit{usage.RateLimit, usage.CodeReviewRateLimit}
	for _, additional := range usage.AdditionalRateLimits {
		limits = append(limits, additional.RateLimit)
	}
	for _, limit := range limits {
		if limit == nil {
			continue
		}
		for _, window := range []*gatewayprotocol.OpenAIRateLimitWindow{limit.PrimaryWindow, limit.SecondaryWindow} {
			if window != nil {
				at := window.ResetAt
				if at == 0 && window.ResetAfterSeconds > 0 {
					at = usage.FetchedAt + window.ResetAfterSeconds
				}
				consider(at)
			}
		}
	}
	for _, bucket := range usage.RateLimitsByLimitID {
		consider(bucket.ResetsAt)
		for _, window := range []*gatewayprotocol.OpenAIAppServerRateLimitWindow{bucket.Primary, bucket.Secondary} {
			if window != nil {
				consider(window.ResetsAt)
			}
		}
	}
	var spend struct {
		Individual struct {
			ResetAt int64 `json:"reset_at"`
		} `json:"individual_limit"`
	}
	if json.Unmarshal(usage.SpendControl, &spend) == nil {
		consider(spend.Individual.ResetAt)
	}
	return next
}

func persistUsagePushSnapshot(ctx context.Context, repo gatewayprotocol.OpenAIUsageSnapshotRepository, target gatewayprotocol.OpenAIUsageSnapshotTarget, usage *gatewayprotocol.OpenAIQuotaUsage) error {
	updates, _ := mergeUsagePushUpdates(nil, target, usage)
	if len(updates) == 0 {
		return nil
	}
	return persistUsagePushUpdates(ctx, repo, target, updates)
}

// 每次只覆盖本帧实际观测到的窗口，包括显式清空的重置时间。
// 原始桶保留最近一次上游快照，避免把不同时间的桶伪装成同一次采样。
func mergeUsagePushUpdates(pending map[string]any, target gatewayprotocol.OpenAIUsageSnapshotTarget, usage *gatewayprotocol.OpenAIQuotaUsage) (map[string]any, bool) {
	snapshot, updates := projectCodexUsage(target, usage)
	if snapshot == nil {
		return pending, false
	}
	if pending == nil {
		pending = make(map[string]any, len(updates)+1)
	}
	maps.Copy(pending, updates)
	pending[openAIQuotaRateLimitSnapshotKey] = snapshot
	return pending, updates["codex_5h_observed_at"] != nil || updates["codex_7d_observed_at"] != nil
}

func persistUsagePushUpdates(ctx context.Context, repo gatewayprotocol.OpenAIUsageSnapshotRepository, target gatewayprotocol.OpenAIUsageSnapshotTarget, updates map[string]any) error {
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	applied, err := repo.SaveOpenAIUsageSnapshot(writeCtx, target, updates)
	if err == nil && !applied {
		return errUsageOwnerChanged
	}
	return err
}
