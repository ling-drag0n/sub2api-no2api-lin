package accounts

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

func (s *AccountQualityMonitoringService) validateQualityGroups(ctx context.Context, settings AccountQualitySettings) error {
	if err := settings.validateProbeSettings(); err != nil {
		return err
	}
	if settings.SourceGroupID == nil && settings.DegradedGroupID == nil {
		return nil
	}
	if s.groupRepo == nil {
		return fmt.Errorf("quality group repository is unavailable")
	}
	var source, target *domain.Group
	var err error
	if settings.SourceGroupID != nil {
		source, err = s.groupRepo.GetByID(ctx, *settings.SourceGroupID)
		if err != nil || source == nil || source.Status != domain.StatusActive || !settings.supportsGroup(source.Platform) {
			return fmt.Errorf("quality source group is missing, inactive, or unsupported")
		}
	}
	if settings.DegradedGroupID != nil {
		target, err = s.groupRepo.GetByID(ctx, *settings.DegradedGroupID)
		if err != nil || target == nil || target.Status != domain.StatusActive || !settings.supportsGroup(target.Platform) {
			return fmt.Errorf("quality degraded group is missing, inactive, or unsupported")
		}
	}
	if source != nil && target != nil && source.Platform != target.Platform {
		return fmt.Errorf("quality source and degraded groups must use the same platform")
	}
	return nil
}

const (
	accountQualityStatusExtraKey      = "account_quality_status"
	accountQualityFailuresExtraKey    = "account_quality_consecutive_failures"
	accountQualityPassesExtraKey      = domain.AccountQualityPassesExtraKey
	accountQualityLastCheckedExtraKey = domain.AccountQualityLastCheckedExtraKey
	accountQualityHistoryExtraKey     = domain.AccountQualityHistoryExtraKey
)

// 已排队但尚未发题，账号进入冷却或失去资格，不生成一次虚假的失败记录。
var errQualityProbeDeferred = errors.New("quality probe deferred")

// qualityStageOutcome separates answer failures from operational errors.
type qualityStageOutcome struct {
	status            string
	answerOutcome     string
	passed            bool
	operational       bool
	incomplete        bool
	errorMessage      string
	latencyMs         int64
	reasoningTokens   *int64
	turnState         string
	injectedTurnState string
	artifact          *QualityArtifact
	detail            domain.AccountQualityStageDetail
}

type qualityFirstOutputTimerKey struct{}

// 绘图仅约束首个有效输出，收到内容后仍受整轮超时约束。
func qualityStageContext(ctx context.Context, stage string, timeoutSeconds int) (context.Context, func()) {
	timeout := time.Duration(timeoutSeconds) * time.Second
	if stage != "stage2" {
		return context.WithTimeout(ctx, timeout)
	}
	probeCtx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(timeout, func() { cancel(context.DeadlineExceeded) })
	return context.WithValue(probeCtx, qualityFirstOutputTimerKey{}, timer), func() {
		timer.Stop()
		cancel(nil)
	}
}

func markQualityProbeOutput(ctx context.Context) {
	if timer, ok := ctx.Value(qualityFirstOutputTimerKey{}).(*time.Timer); ok {
		timer.Stop()
	}
}

func (s *AccountQualityMonitoringService) runQualityStage(ctx context.Context, account domain.Account, settings AccountQualitySettings, stage, prompt, injectedTurnState string, beforeRender ...func()) (outcome qualityStageOutcome) {
	probeCtx, cancel := qualityStageContext(ctx, stage, settings.TimeoutSeconds)
	defer cancel()
	probeCtx = withAccountTestTurnState(probeCtx, injectedTurnState)
	started := time.Now().UTC()
	defer func() { outcome.detail.Status = outcome.status }()
	probe, err := s.accountTestSvc.RunQualityTestBackground(probeCtx, account.ID, strings.TrimSpace(settings.Model), prompt, settings.Effort)
	if errors.Is(err, errQualityProbeDeferred) {
		outcome.status = "skipped"
		return
	}
	outcome.status, outcome.operational = "error", true
	if err != nil {
		outcome.errorMessage = err.Error()
		outcome.latencyMs = time.Since(started).Milliseconds()
		return
	}
	if probe == nil {
		outcome.errorMessage = "quality probe returned no result"
		outcome.latencyMs = time.Since(started).Milliseconds()
		return
	}
	outcome.latencyMs, outcome.reasoningTokens = probe.LatencyMs, probe.ReasoningTokens
	outcome.turnState, outcome.injectedTurnState = probe.TurnState, probe.InjectedTurnState
	if outcome.injectedTurnState == "" {
		outcome.injectedTurnState = boundedAccountTestTurnState(injectedTurnState)
	}
	outcome.detail = qualityStageDetail(probe)
	if stage != "stage2" {
		// Stage 1 is a text answer; never expose an accidental SVG-looking
		// substring from that answer as executable preview content.
		outcome.detail.PreviewHTML = ""
		outcome.detail.PreviewHTMLTruncated = false
		outcome.detail.PreviewStatus = "unavailable"
	}
	if probe.Status != "success" {
		if stage == "stage2" && strings.TrimSpace(probe.ResponseText) != "" {
			// A stream can contain useful partial HTML before terminating. Analyze
			// that source instead of discarding it as an empty request failure.
			s.matchQualityDrawing(probeCtx, probe.ResponseText, settings, &outcome, beforeRender)
			if outcome.detail.CodeMatch != nil {
				if !outcome.detail.CodeMatch.SourceComplete {
					outcome.incomplete = true
					return outcome
				}
				// A complete source accompanied by a failed upstream status is still
				// an operational failure, not a successful quality pass.
				outcome.status, outcome.passed, outcome.operational = "error", false, true
			}
		}
		outcome.errorMessage = strings.TrimSpace(probe.ErrorMessage)
		if outcome.errorMessage == "" {
			outcome.errorMessage = "quality probe request failed"
		}
		return outcome
	}
	if stage == "stage1" {
		// 在推理用量和绘图判定前保留纯答题结果，供历史点和自动停调使用。
		outcome.answerOutcome = settings.gradeQualityAnswer(probe.ResponseText)
		switch outcome.answerOutcome {
		case "uncertain":
			outcome.status, outcome.operational, outcome.errorMessage = "uncertain", false, "missing or ambiguous text answer"
			return outcome
		case "wrong":
			outcome.status, outcome.operational, outcome.errorMessage = "wrong", false, "answer did not match the configured answer"
			return outcome
		}
		if settings.MinReasoningTokens > 0 {
			if probe.ReasoningTokens == nil {
				outcome.status, outcome.errorMessage = "uncertain", "upstream did not report reasoning tokens"
				outcome.operational = false
				return outcome
			}
			if *probe.ReasoningTokens < settings.MinReasoningTokens {
				outcome.status, outcome.errorMessage = "wrong", fmt.Sprintf("reasoning tokens below threshold: %d < %d", *probe.ReasoningTokens, settings.MinReasoningTokens)
				outcome.operational = false
				return outcome
			}
		}
		outcome.status, outcome.passed, outcome.operational = "passed", true, false
		return outcome
	}
	s.matchQualityDrawing(probeCtx, probe.ResponseText, settings, &outcome, beforeRender)

	return outcome
}

// runQualityProbeQueue performs enabled stages in order; disabling either
// stage skips its upstream request.
func (s *AccountQualityMonitoringService) runQualityProbeQueue(ctx context.Context, queue []QualityProbeTarget, results []appsettings.AccountInspectionAccountResult, settings AccountQualitySettings, progress func(int, string, bool)) error {
	runtimeConfig := s.loadQualityRuntimeConfig(ctx)
	turnStateSettings := appsettings.CodexSimulationSettings{}
	if settings.InjectTurnState {
		turnStateSettings = s.loadAccountQualityTurnStateSettings(ctx)
	}
	sem := make(chan struct{}, settings.MaxConcurrent)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	recordErr := func(err error) {
		if err != nil {
			errMu.Lock()
			if firstErr == nil {
				firstErr = err
			}
			errMu.Unlock()
		}
	}
	for i := range queue {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			recordErr(ctx.Err())
			continue
		}
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			defer func() { <-sem }()
			target := &queue[index]
			account := &target.Account
			probeCtx := context.WithValue(ctx, qualityProbeTargetKey{}, target)
			result := &results[index]
			notify := func(stage string, done bool) {
				result.QualityPhase = stage
				if done {
					finished := time.Now().UTC()
					result.QualityCompletedAt = &finished
				}
				if progress != nil {
					progress(index, stage, done)
				}
			}
			// 运行报告包含仅入历史或保存失败的答卷；只有账号已提交的判定能延续到下一轮。
			failures, passes, status := qualityCounters(account.Extra)
			streakKey := settings.streakKey(target)
			oldKey := qualityStreakKey(account.Extra)
			if oldKey != streakKey {
				failures, passes = 0, 0
			}
			if account.QualityAutoPaused() || (settings.ActionMode == qualityActionGroup && inQualityRecoveryGroup(account, settings.DegradedGroupID)) {
				status = "degraded"
			} else if oldKey != "" && oldKey != streakKey {
				status = "healthy"
			}
			result.QualityConsecutiveFailures, result.QualityConsecutivePasses = failures, passes
			result.QualityStage1Status, result.QualityStage2Status = "disabled", "disabled"
			if !settings.Stage1Enabled && !settings.Stage2Enabled {
				result.QualityStatus = "disabled"
				notify("skipped", true)
				return
			}
			started := time.Now().UTC()
			result.QualityStartedAt = &started
			result.QualityStatus = "running"
			details := domain.AccountQualityProbeDetails{Runtime: qualityRuntimeSnapshot(target, runtimeConfig)}
			var artifact *QualityArtifact
			var stageErrors []string
			wrong, operational, uncertain, interrupted := false, false, false, false
			observe := func(name string, stage qualityStageOutcome) {
				result.QualityLatencyMs += stage.latencyMs
				if stage.incomplete {
					interrupted = true
					if stage.errorMessage != "" {
						stageErrors = append(stageErrors, name+": "+stage.errorMessage)
					}
					return
				}
				if stage.status == "wrong" {
					wrong = true
				}
				if stage.operational {
					operational = true
				}
				if stage.status == "uncertain" {
					uncertain = true
				}
				if stage.errorMessage != "" {
					stageErrors = append(stageErrors, name+": "+stage.errorMessage)
				}
			}
			stageTurnState := func() string {
				if !settings.InjectTurnState || !account.IsOpenAIOAuth() {
					return ""
				}
				return appsettings.RandomCodexTurnStateForAccount(turnStateSettings, account.ID)
			}
			recordTurnState := func(stage qualityStageOutcome) {
				result.QualityInjectedTurnStates = appendUniqueTurnState(result.QualityInjectedTurnStates, stage.injectedTurnState)
				if stage.status == "passed" {
					result.QualityTurnStates = appendUniqueTurnState(result.QualityTurnStates, stage.turnState)
				}
			}
			if settings.Stage1Enabled {
				result.QualityStage1Status = "running"
				notify("stage1", false)
				stage := s.runQualityStage(probeCtx, *account, settings, "stage1", settings.Stage1Prompt, stageTurnState())
				result.QualityStage1Status, result.QualityReasoningTokens = stage.status, stage.reasoningTokens
				if stage.status == "skipped" {
					if settings.Stage2Enabled {
						result.QualityStage2Status = "skipped"
					}
					result.QualityStatus = "skipped"
					notify("skipped", true)
					return
				}
				result.QualityAnswerOutcome = stage.answerOutcome
				if result.QualityAnswerOutcome == "" {
					result.QualityAnswerOutcome = "error"
				}
				details.Stage1 = &stage.detail
				recordTurnState(stage)
				observe("stage1", stage)
			}
			// 请求已失败或本轮只复测 SIWC 额度时，跳过绘图。
			recoveringSIWC := account.SIWCUsagePaused()
			if settings.Stage2Enabled && (operational || recoveringSIWC) {
				result.QualityStage2Status = "skipped"
			} else if settings.Stage2Enabled {
				result.QualityStage2Status = "running"
				notify("stage2", false)
				stage := s.runQualityStage(probeCtx, *account, settings, "stage2", settings.Stage2Prompt, stageTurnState(), func() { notify("rendering", false) })
				result.QualityStage2Status = stage.status
				if stage.status == "skipped" && !settings.Stage1Enabled {
					result.QualityStatus = "skipped"
					notify("skipped", true)
					return
				}
				result.QualityCodeMatch = stage.detail.CodeMatch
				details.Stage2, artifact = &stage.detail, stage.artifact
				recordTurnState(stage)
				if stage.artifact != nil {
					result.QualityLabel, result.QualityConfidence = stage.artifact.Label, stage.artifact.Confidence
				}
				observe("stage2", stage)
			}
			// An interrupted drawing is evidence-only. When the text stage ran,
			// its answer is authoritative for the account verdict. If text was
			// disabled, retain an uncertain result rather than treating a partial
			// drawing as a pass or a hard quality failure.
			if interrupted && !settings.Stage1Enabled {
				uncertain = true
			}
			result.QualityError = strings.Join(stageErrors, "; ")
			// 绘图遇冷却不重复计入已完成的答题；同一版凭据连续请求失败才回到普通巡检。
			if settings.Stage1Enabled && result.QualityAnswerOutcome != "error" ||
				target.targeted && latestQualityEntry(account.Extra)["outcome"] == "error" && !qualityProbeVersionChanged(account) {
				target.retryAt = time.Time{}
			}
			// 先确定本轮处置依据，再统一更新结果页、账号持久状态和连续次数。
			outcome := "passed"
			switch {
			case settings.ActionMode == qualityActionPause:
				outcome = result.QualityAnswerOutcome
			case operational:
				outcome = "error"
			case result.QualityStage2Status == "skipped":
				outcome = "uncertain"
			case wrong:
				outcome = "wrong"
			case uncertain:
				outcome = "uncertain"
			}
			switch outcome {
			case "wrong":
				failures++
				passes = 0
				status = "degraded"
				result.QualityStatus = "degraded"
			case "passed":
				passes++
				failures = 0
				if passes >= settings.RecoveryThreshold {
					status = "healthy"
				}
				result.QualityStatus = status
			default:
				if recoveringSIWC {
					passes = 0
				}
				result.QualityStatus = outcome
			}
			if status == "degraded" {
				result.Reasons = appendUniqueReason(result.Reasons, "quality_probe_degraded")
			}
			notify("saving", false)
			next := qualityVerdict{outcome: outcome, status: status, failures: failures, passes: passes}
			entry := map[string]any{"stage1_status": result.QualityStage1Status, "stage2_status": result.QualityStage2Status}
			if target.targeted {
				entry["targeted"] = true
			}
			if version := qualityOAuthVersion(account); version != "" {
				entry["oauth_version"] = version
			}
			if details.Stage1 != nil {
				settings.recordAnswer(entry, result.QualityAnswerOutcome, details.Stage1.Answer)
			}
			if result.QualityReasoningTokens != nil {
				entry["reasoning_tokens"] = *result.QualityReasoningTokens
			}
			updates := next.extraUpdate(account.Extra, started, result.QualityError, entry)
			// 计数仍由账号上的连续成功/失败字段持有。旧策略没有指纹时从零开始。
			updates[domain.AccountQualityAnswerStreakExtraKey] = map[string]any{"policy_key": streakKey}
			err := s.saveQualityResult(ctx, target, settings, updates, next, result)
			if errors.Is(err, errQualityProbeDeferred) {
				// 旧目标的答卷不进入运行汇总、异常导出或公开对话。
				*result = neutralAccountInspectionResult(account, result.ObservedAt)
				result.QualityStatus = "skipped"
				result.QualityStage1Status, result.QualityStage2Status = "skipped", "skipped"
				notify("skipped", true)
				return
			}
			recordErr(err)
			if s.qualityArtifacts != nil {
				run := &domain.AccountQualityRun{AccountID: account.ID, Model: strings.TrimSpace(settings.Model), Effort: settings.Effort, Status: outcome, StartedAt: started, FinishedAt: time.Now().UTC(), LatencyMs: result.QualityLatencyMs, Details: details, Error: result.QualityError}
				if outcome == "passed" {
					run.Status = "ready"
				}
				if artifact != nil {
					run.Label, run.Confidence, run.ModelVersion = artifact.Label, artifact.Confidence, artifact.ModelVersion
					run.PNG, run.WebP = artifact.PNG, artifact.WebP
				}
				if err := s.qualityArtifacts.Save(ctx, run); err != nil {
					recordErr(fmt.Errorf("save quality conversation: %w", err))
				} else {
					result.QualityRunID = run.ID
				}
			}
			notify("complete", true)
		}(i)
	}
	wg.Wait()
	if settings.Enabled && s.probeQueue != nil {
		var held []QualityProbeDue
		now := time.Now().UTC()
		for i := range queue {
			if !queue[i].retryAt.IsZero() {
				held = append(held, qualityRecheck(queue[i].Account.ID, queue[i].retryAt, now))
			}
		}
		s.scheduleRechecks(ctx, held)
	}
	return firstErr
}

func appendUniqueTurnState(values []string, value string) []string {
	value = boundedAccountTestTurnState(value)
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

// 本轮候选判定用于生成写入内容和阈值动作。结果行只公布仓储确认生效的计数。
type qualityVerdict struct {
	outcome, status  string
	failures, passes int
}

func (v qualityVerdict) extraUpdate(extra map[string]any, checkedAt time.Time, errorMessage string, entry map[string]any) map[string]any {
	const limit = 24
	history := make([]map[string]any, 0, 2*limit+1)
	if raw, ok := extra[accountQualityHistoryExtraKey].([]any); ok {
		for _, value := range raw {
			if item, ok := value.(map[string]any); ok {
				history = append(history, item)
			}
		}
	}
	if raw, ok := extra[accountQualityHistoryExtraKey].([]map[string]any); ok {
		history = append(history, raw...)
	}
	checked := checkedAt.UTC().Format(time.RFC3339Nano)
	entry["checked_at"], entry["outcome"] = checked, v.outcome
	if strings.TrimSpace(errorMessage) != "" {
		entry["error"] = truncateQualityError(strings.TrimSpace(errorMessage))
	}
	history = append(history, entry)
	// 最近 24 次尝试供故障诊断；更早的记录只补足 24 个明确答题点，不推断旧版综合结论。
	write, answers := len(history), 0
	for i := len(history) - 1; i >= 0; i-- {
		answer, _ := history[i]["answer_outcome"].(string)
		definite := answer == "passed" || answer == "wrong"
		if i < len(history)-limit && (!definite || answers >= limit) {
			continue
		}
		if definite {
			answers++
		}
		write--
		history[write] = history[i]
	}
	return map[string]any{
		accountQualityStatusExtraKey:      v.status,
		accountQualityFailuresExtraKey:    v.failures,
		accountQualityPassesExtraKey:      v.passes,
		accountQualityLastCheckedExtraKey: checked,
		accountQualityHistoryExtraKey:     history[write:],
	}
}

func truncateQualityError(value string) string {
	runes := []rune(value)
	if len(runes) > 240 {
		return string(runes[:240])
	}
	return value
}

func inQualityRecoveryGroup(account *domain.Account, degradedGroupID *int64) bool {
	// The configured degraded group is an explicit recovery queue. This also
	// covers accounts placed there before quality-routing markers existed.
	if degradedGroupID != nil && *degradedGroupID > 0 && accountHasGroup(account, *degradedGroupID) {
		return true
	}
	// Keep following accounts moved by an older configuration so a healthy
	// streak can still restore their recorded original bindings.
	if account == nil || account.Extra == nil {
		return false
	}
	target, ok := gatewayprotocol.ResolveAccountExtraNumber(account.Extra, domain.AccountQualityRoutingGroupExtraKey)
	return ok && target > 0 && accountHasGroup(account, int64(target))
}

func accountHasGroup(account *domain.Account, groupID int64) bool {
	if account == nil || groupID <= 0 {
		return false
	}
	for _, id := range account.GroupIDs {
		if id == groupID {
			return true
		}
	}
	for _, group := range account.AccountGroups {
		if group.GroupID == groupID {
			return true
		}
	}
	return false
}

func qualityAnswerPasses(answer string) bool {
	return regexp.MustCompile(`(^|[^0-9])21([^0-9]|$)`).MatchString(answer)
}

func qualityAnswerPassesExpected(answer, expected string) bool {
	// Stage one is an exact-answer gate: any explanation, alternate number, or
	// extra text is considered a failed answer. Keep the legacy
	// qualityAnswerPasses helper for the account-inspection compatibility path.
	expected = strings.TrimSpace(expected)
	if expected == "" {
		expected = accountQualityDefaultStage1Answer
	}
	return strings.TrimSpace(answer) == expected
}

func qualityCounters(extra map[string]any) (failures, passes int, status string) {
	if extra == nil {
		return 0, 0, "healthy"
	}
	if value, ok := gatewayprotocol.ResolveAccountExtraNumber(extra, accountQualityFailuresExtraKey); ok && value > 0 {
		failures = int(value)
	}
	if value, ok := gatewayprotocol.ResolveAccountExtraNumber(extra, accountQualityPassesExtraKey); ok && value > 0 {
		passes = int(value)
	}
	if raw, ok := extra[accountQualityStatusExtraKey].(string); ok && raw == "degraded" {
		status = raw
	} else {
		status = "healthy"
	}
	return
}

func qualityStreakKey(extra map[string]any) string {
	raw, _ := extra[domain.AccountQualityAnswerStreakExtraKey].(map[string]any)
	value, _ := raw["policy_key"].(string)
	return value
}

func appendUniqueReason(reasons []string, reason string) []string {
	for _, existing := range reasons {
		if existing == reason {
			return reasons
		}
	}
	return append(reasons, reason)
}

func (s *AccountQualityMonitoringService) applyQualityRouting(ctx context.Context, target *QualityProbeTarget, settings AccountQualitySettings, outcome string, result *appsettings.AccountInspectionAccountResult) error {
	account := &target.Account
	switchGroup := outcome == "wrong" && result.QualityConsecutiveFailures >= settings.FailureThreshold
	restore := outcome == "passed" && result.QualityConsecutivePasses >= settings.RecoveryThreshold &&
		(inQualityRecoveryGroup(account, settings.DegradedGroupID) || account.Extra[domain.AccountQualityRoutingGroupExtraKey] != nil)
	if !switchGroup && !restore {
		return nil
	}
	if current, err := s.qualityPolicyCurrent(ctx, settings); err != nil || !current {
		return err
	}
	if switchGroup {
		return s.switchQualityGroup(ctx, target, settings.DegradedGroupID, result)
	}
	return s.restoreQualityGroups(ctx, target, settings.SourceGroupID, settings.DegradedGroupID, result)
}

func qualityRoutingChanged(account *domain.Account) bool {
	target, ok := gatewayprotocol.ResolveAccountExtraNumber(account.Extra, domain.AccountQualityRoutingGroupExtraKey)
	return ok && target > 0 && !sameGroupIDs(account.GroupIDs, []int64{int64(target)})
}

func (s *AccountQualityMonitoringService) bindQualityGroups(ctx context.Context, probe *QualityProbeTarget, ids []int64, markers map[string]any, result *appsettings.AccountInspectionAccountResult, action string) error {
	changed, err := s.accountRepo.BindQualityGroups(ctx, probe, ids, markers)
	if err != nil {
		result.QualityAction = "group_switch_failed"
		return fmt.Errorf("update quality groups for account %d: %w", probe.Account.ID, err)
	}
	if !changed {
		result.QualityAction = "manual_group_change_preserved"
		return nil
	}
	result.QualityAction = action
	return nil
}

func (s *AccountQualityMonitoringService) switchQualityGroup(ctx context.Context, probe *QualityProbeTarget, targetID *int64, result *appsettings.AccountInspectionAccountResult) error {
	account := &probe.Account
	if targetID == nil || *targetID <= 0 || s.groupRepo == nil {
		result.QualityAction = "degraded"
		return nil
	}
	if qualityRoutingChanged(account) {
		result.QualityAction = "manual_group_change_preserved"
		return nil
	}
	target, err := s.groupRepo.GetByID(ctx, *targetID)
	if err != nil || target == nil || target.Status != domain.StatusActive {
		result.QualityAction, result.QualityError = "group_switch_failed", "degraded group is missing or inactive"
		return nil
	}
	// 全部账号、OAuth 和指定 ID 都可能跨平台，其他平台保留答题结果但不迁移。
	if target.Platform != account.Platform {
		result.QualityAction = "group_platform_skipped"
		return nil
	}
	if sameGroupIDs(account.GroupIDs, []int64{*targetID}) {
		result.QualityAction = "degraded_group_already_active"
		return nil
	}
	// 调整降智组时只更新目的地。空数组表示原本未分组，不能序列化成 null。
	markers := map[string]any{domain.AccountQualityRoutingGroupExtraKey: *targetID}
	if account.Extra[domain.AccountQualityOriginalGroupsExtraKey] == nil {
		markers[domain.AccountQualityOriginalGroupsExtraKey] = append([]int64{}, account.GroupIDs...)
	}
	return s.bindQualityGroups(ctx, probe, []int64{*targetID}, markers, result, "switched_group")
}

func (s *AccountQualityMonitoringService) restoreQualityGroups(ctx context.Context, probe *QualityProbeTarget, sourceGroupID, degradedGroupID *int64, result *appsettings.AccountInspectionAccountResult) error {
	account := &probe.Account
	if qualityRoutingChanged(account) {
		result.QualityAction = "manual_group_change_preserved"
		return nil
	}
	var original []int64
	switch values := account.Extra[domain.AccountQualityOriginalGroupsExtraKey].(type) {
	case nil:
		// 只有无历史标记且仅绑定当前降智组的旧账号，才回退到配置的源分组。
		if sourceGroupID == nil || degradedGroupID == nil || !sameGroupIDs(account.GroupIDs, []int64{*degradedGroupID}) {
			result.QualityAction = "healthy"
			return nil
		}
		original = []int64{*sourceGroupID}
	case []int64:
		original = values
	case []any:
		original = make([]int64, 0, len(values))
		for _, value := range values {
			n, ok := gatewayprotocol.ResolveAccountExtraNumber(map[string]any{"v": value}, "v")
			if !ok || n <= 0 || float64(int64(n)) != n {
				return fmt.Errorf("invalid original quality group for account %d", account.ID)
			}
			original = append(original, int64(n))
		}
	default:
		return fmt.Errorf("invalid original quality groups for account %d", account.ID)
	}
	return s.bindQualityGroups(ctx, probe, original, nil, result, "restored_group")
}

func sameGroupIDs(left, right []int64) bool {
	if len(left) != len(right) {
		return false
	}
	seen := make(map[int64]struct{}, len(left))
	for _, id := range left {
		seen[id] = struct{}{}
	}
	for _, id := range right {
		if _, ok := seen[id]; !ok {
			return false
		}
	}
	return true
}
