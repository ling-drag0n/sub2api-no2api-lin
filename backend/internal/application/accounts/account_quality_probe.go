package accounts

import (
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
)

const (
	qualityActionRecord = "record"
	qualityActionGroup  = "switch_group"
	qualityActionPause  = "auto_pause"
	qualityTiboPrompt   = "Tell me whether you know who Tibo is in OpenAI based on your knowledge without searching online. Only return True or  False."
)

type QualityQuestionPreset struct {
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
	Answer string `json:"answer"`
}

func qualityQuestionPresets() []QualityQuestionPreset {
	return []QualityQuestionPreset{
		{ID: "candy", Prompt: accountQualityDefaultStage1Prompt, Answer: accountQualityDefaultStage1Answer},
		{ID: "tibo", Prompt: qualityTiboPrompt, Answer: "True"},
	}
}

func (s *AccountQualitySettings) normalizeProbeSettings() {
	if s.ActionMode == "" {
		s.ActionMode = qualityActionRecord
		if s.DegradedGroupID != nil {
			s.ActionMode = qualityActionGroup
		}
	}
	if s.ActionMode != qualityActionGroup {
		s.DegradedGroupID = nil
	}
	if s.ActionMode != qualityActionPause {
		s.AutoResumeManual = false
	}
	if s.AccountScope == "" {
		s.AccountScope = "oauth"
	}
	if s.AccountScope == "accounts" {
		ids := slices.Clone(s.AccountIDs)
		slices.Sort(ids)
		s.AccountIDs = slices.Compact(ids)
	} else {
		s.AccountIDs = nil
	}
	if s.AccountScope == "all" || s.AccountScope == "accounts" {
		s.SourceGroupID = nil
	}
	if s.QuestionPreset == "" {
		// 旧版空字段各自使用糖果题默认值，已有自定义文本不被覆盖。
		if strings.TrimSpace(s.Stage1Prompt) == "" {
			s.Stage1Prompt = accountQualityDefaultStage1Prompt
		}
		if strings.TrimSpace(s.Stage1Answer) == "" {
			s.Stage1Answer = accountQualityDefaultStage1Answer
		}
		s.QuestionPreset = "custom"
		if s.Stage1Prompt == accountQualityDefaultStage1Prompt && s.Stage1Answer == accountQualityDefaultStage1Answer {
			s.QuestionPreset = "candy"
		}
	}
	for _, preset := range qualityQuestionPresets() {
		if preset.ID == s.QuestionPreset {
			if strings.TrimSpace(s.Stage1Prompt) == "" {
				s.Stage1Prompt = preset.Prompt
			}
			if strings.TrimSpace(s.Stage1Answer) == "" {
				s.Stage1Answer = preset.Answer
			}
		}
	}
}

func (s AccountQualitySettings) validateProbeSettings() error {
	bad := func(message string) error {
		return infraerrors.BadRequest("INVALID_ACCOUNT_QUALITY_PROBE", message)
	}
	switch s.QuestionPreset {
	case "candy", "tibo", "custom":
	default:
		return bad("unsupported question_preset")
	}
	if s.Stage1Enabled && (strings.TrimSpace(s.Stage1Prompt) == "" || strings.TrimSpace(s.Stage1Answer) == "") {
		return bad("text probe requires a question and an expected answer")
	}
	switch s.ActionMode {
	case qualityActionRecord:
	case qualityActionPause:
		if !s.Stage1Enabled {
			return bad("auto_pause requires the text probe")
		}
	case qualityActionGroup:
		if s.DegradedGroupID == nil {
			return bad("switch_group requires degraded_group_id")
		}
	default:
		return bad("unsupported action_mode")
	}
	switch s.AccountScope {
	case "oauth", "all":
	case "group":
		if s.SourceGroupID == nil {
			return bad("group scope requires source_group_id")
		}
	case "accounts":
		if len(s.AccountIDs) == 0 || len(s.AccountIDs) > 1000 || s.AccountIDs[0] <= 0 {
			return bad("select between 1 and 1000 positive account IDs")
		}
	default:
		return bad("unsupported account_scope")
	}
	return nil
}

func (s AccountQualitySettings) supportsGroup(platform string) bool {
	if s.AccountScope == "oauth" {
		return qualityOAuthPlatform(platform)
	}
	return qualityTextProbePlatformSupported(platform)
}

// QualityProbeTarget 绑定本轮的账号和模型快照，保存结果和切组都复核同一个目标。
type QualityProbeTarget struct {
	Account                     domain.Account
	RequestedModel, MappedModel string
	UsageUpdates                map[string]any
	targeted                    bool
	retryAt                     time.Time
}

type qualityProbeTargetKey struct{}

func qualityProbeCooldown(ctx context.Context, a *domain.Account, model string, now time.Time) time.Time {
	until := a.SchedulingCooldownUntil(now)
	if t := a.ModelRateLimitUntil(ctx, model, now); t.After(until) {
		return t
	}
	return until
}

// 首测、到期补测和全量巡检只在触发方式上不同，共用范围、模型和冷却规则。
func (s AccountQualitySettings) planProbes(accounts []domain.Account, now time.Time, trigger string, due map[int64]time.Time) ([]QualityProbeTarget, []QualityProbeDue) {
	queue := make([]QualityProbeTarget, 0, len(accounts))
	var held []QualityProbeDue
	for i := range accounts {
		account := &accounts[i]
		if !s.probeInScope(account, now) {
			continue
		}
		requested, mapped, ok := qualityTextProbeModel(account, s.Model)
		if !ok {
			continue
		}
		if account.SIWCUsagePaused() && s.ActionMode != qualityActionPause {
			// 只延后范围内已有的补测。全量巡检不为关闭中的恢复策略创建任务。
			if trigger == "targeted" {
				held = append(held, QualityProbeDue{AccountID: account.ID, DueAt: now.Add(qualityRecheckInterval)})
			}
			continue
		}
		if until := qualityProbeCooldown(context.Background(), account, requested, now); !until.IsZero() {
			held = append(held, qualityRecheck(account.ID, until, now))
			continue
		}
		target := QualityProbeTarget{Account: *account, RequestedModel: requested, MappedModel: mapped, targeted: trigger == "targeted"}
		if s.alreadyProbed(&target, now, due[account.ID], trigger) {
			continue
		}
		queue = append(queue, target)
	}
	return queue, held
}

// 停调不影响复测；有效冷却单独排期，不与已过期或禁用的账号一起丢弃。
func qualityProbeAccountActive(a *domain.Account, now time.Time) bool {
	return a != nil && a.IsActive() && (a.ExpiresAt == nil || a.ExpiresAt.After(now))
}

func (s AccountQualitySettings) probeInScope(a *domain.Account, now time.Time) bool {
	if !qualityProbeAccountActive(a, now) {
		return false
	}
	switch s.AccountScope {
	case "oauth":
		if a.Type != domain.AccountTypeOAuth || !s.supportsGroup(a.Platform) {
			return false
		}
	case "accounts":
		if _, found := slices.BinarySearch(s.AccountIDs, a.ID); !found {
			return false
		}
	case "group":
		if s.SourceGroupID == nil {
			return false
		}
	case "all":
	default:
		return false
	}
	if s.SourceGroupID != nil && !accountHasGroup(a, *s.SourceGroupID) &&
		(s.ActionMode != qualityActionGroup || !inQualityRecoveryGroup(a, s.DegradedGroupID)) {
		return false
	}
	return true
}

// 仅对 Tibo 预置的布尔答案宽松解析。冲突、长解释和空输出都没有可靠的真假值。
func (s AccountQualitySettings) gradeQualityAnswer(answer string) string {
	if strings.TrimSpace(answer) == "" {
		return "uncertain"
	}
	expected := strings.ToLower(strings.TrimSpace(s.Stage1Answer))
	if s.QuestionPreset == "tibo" && (expected == "true" || expected == "false") {
		value := strings.Trim(strings.ToLower(answer), " \t\r\n`*_\"'。.!！")
		for _, prefix := range []string{"answer:", "answer：", "答案:", "答案："} {
			if strings.HasPrefix(value, prefix) {
				value = strings.Trim(strings.TrimPrefix(value, prefix), " \t\r\n`*_\"'。.!！")
				break
			}
		}
		switch value {
		case "true", "yes", "是", "对", "真", "知道":
			value = "true"
		case "false", "no", "否", "不是", "不对", "假", "不知道":
			value = "false"
		default:
			return "uncertain"
		}
		if value == expected {
			return "passed"
		}
	} else if qualityAnswerPassesExpected(answer, s.Stage1Answer) {
		return "passed"
	}
	return "wrong"
}

func (s AccountQualitySettings) recordAnswer(entry map[string]any, outcome, answer string) {
	entry["answer_outcome"], entry["question_preset"] = outcome, s.QuestionPreset
	entry["expected_answer"] = strings.TrimSpace(s.Stage1Answer)
	unmodified := (s.QuestionPreset == "candy" && s.Stage1Prompt == accountQualityDefaultStage1Prompt) ||
		(s.QuestionPreset == "tibo" && s.Stage1Prompt == qualityTiboPrompt)
	if !unmodified {
		entry["question"] = qualityPreviewText(s.Stage1Prompt, 180)
	}
	if outcome != "error" {
		entry["actual_answer"] = qualityPreviewText(answer, 512)
	}
}

func qualityPreviewText(text string, limit int) string {
	value, truncated := boundedQualityText(strings.TrimSpace(text), limit)
	if truncated {
		return value + "…"
	}
	return value
}

// 仅把参与当前判定的设置纳入计数。自动停调只看答题，不因调整绘图配置而重新计数。
func (s AccountQualitySettings) streakKey(target *QualityProbeTarget) string {
	fields := []string{s.ActionMode, s.Model, target.MappedModel, s.Effort}
	// 手动停调的账号从允许恢复后重新计数，不影响正常账号的停调阈值。
	if s.AutoResumeManual && target.Account.ManuallyPaused() {
		fields = append(fields, "resume_manual")
	}
	// 共享额度按本次授权复测。后台轮换令牌不会改变授权时间。
	if target.Account.SIWCUsagePaused() {
		fields = append(fields, domain.AccountPauseSourceSIWCUsageLimit, fmt.Sprint(target.Account.GetCredentialAsInt64("_oauth_granted_at")))
	}
	if s.Stage1Enabled {
		fields = append(fields, "text", s.QuestionPreset, s.Stage1Prompt, s.Stage1Answer)
		if s.ActionMode != qualityActionPause {
			fields = append(fields, fmt.Sprint(s.MinReasoningTokens))
		}
	}
	if s.Stage2Enabled && s.ActionMode != qualityActionPause {
		fields = append(fields, "drawing", s.Stage2Prompt, s.CodeMatchNormalClass, fmt.Sprint(s.CodeMatchThreshold))
	}
	if s.ActionMode == qualityActionGroup && s.DegradedGroupID != nil {
		fields = append(fields, fmt.Sprint(*s.DegradedGroupID))
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(fields, "\x00"))))
}

// 探测可能持续数分钟。只在将要改变调度或分组时复核已保存的策略，旧轮次仍保留历史。
func (s *AccountQualityMonitoringService) qualityPolicyCurrent(ctx context.Context, settings AccountQualitySettings) (bool, error) {
	if s.settingRepo == nil {
		return true, nil
	}
	current, err := s.GetSettings(ctx)
	if err != nil {
		return false, err
	}
	return reflect.DeepEqual(current, settings), nil
}

// QualityProbeSaveResult 区分答题历史、连续计数和调度动作的实际写入结果。
type QualityProbeSaveResult uint8

const (
	QualityProbeSkipped     QualityProbeSaveResult = iota // 仅保留历史，原有计数不变。
	QualityProbeStreakReset                               // 仅保留历史，其他操作已重置计数。
	QualityProbeSaved
	QualityProbeActionSkipped // 计数已保存，其他策略持有调度权。
	QualityProbeKeptLastAccount
	QualityProbeSuperseded // 目标已更换或已有更新结果，旧答卷也不能进入历史和导出。
)

// AccountQualityProbeRepository 只暴露质量巡检需要的读写能力，不扩大通用账号仓储的契约。
type AccountQualityProbeRepository interface {
	GetByIDs(context.Context, []int64) ([]*domain.Account, error)
	ListAllWithFilters(ctx context.Context, platform, accountType, status, search string, groupID int64, privacyMode string) ([]domain.Account, error)
	// pause 为 nil 时只写结果。账号已被接管时仅保留历史，不覆盖调度和计数。
	SaveQualityProbeResult(ctx context.Context, target *QualityProbeTarget, updates map[string]any, pause *bool) (QualityProbeSaveResult, error)
	// 分组或优先级已被人工修改时不覆盖，返回 false。
	BindQualityGroups(ctx context.Context, target *QualityProbeTarget, groupIDs []int64, markers map[string]any) (bool, error)
}

func (s *AccountQualityMonitoringService) saveQualityResult(ctx context.Context, target *QualityProbeTarget, settings AccountQualitySettings, updates map[string]any, next qualityVerdict, result *appsettings.AccountInspectionAccountResult) error {
	a := &target.Account
	var pause *bool
	if settings.ActionMode == qualityActionPause {
		stop := a.Schedulable && next.outcome == "wrong" && next.failures >= settings.FailureThreshold
		canResume := a.QualityAutoPaused() || a.SIWCUsagePaused() || (settings.AutoResumeManual && a.ManuallyPaused())
		resume := canResume && next.outcome == "passed" && next.passes >= settings.RecoveryThreshold
		if stop || resume {
			current, err := s.qualityPolicyCurrent(ctx, settings)
			if err != nil {
				return err
			}
			if current {
				pause = &stop
			}
		}
	}
	saved, err := s.accountRepo.SaveQualityProbeResult(ctx, target, updates, pause)
	if err != nil {
		if pause != nil {
			result.QualityAction = "auto_pause_failed"
		}
		return fmt.Errorf("save quality result for account %d: %w", a.ID, err)
	}
	switch saved {
	case QualityProbeSuperseded:
		return errQualityProbeDeferred
	case QualityProbeSkipped:
		return nil
	case QualityProbeStreakReset:
		result.QualityConsecutiveFailures, result.QualityConsecutivePasses = 0, 0
		return nil
	}
	result.QualityConsecutiveFailures, result.QualityConsecutivePasses = next.failures, next.passes
	switch saved {
	case QualityProbeActionSkipped:
		return nil
	case QualityProbeKeptLastAccount:
		result.QualityAction = "kept_last_account"
		return nil
	}
	if settings.ActionMode == qualityActionGroup && a.Schedulable {
		return s.applyQualityRouting(ctx, target, settings, next.outcome, result)
	}
	if pause != nil {
		result.Schedulable = !*pause
		result.QualityAction = "auto_resumed"
		if *pause {
			result.QualityAction = "auto_paused"
		}
	}
	return nil
}
