<template>
  <form class="border-y border-gray-200 py-5 dark:border-dark-700" @submit.prevent="submit">
    <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.accountQuality.settingsTitle') }}</h2>
        <p class="mt-1 text-xs text-gray-500">{{ t('admin.accountQuality.settingsCaption') }}</p>
      </div>
      <button class="btn btn-primary" type="submit" :disabled="saving || loading || !!validationError">
        {{ saving ? t('admin.accountInspection.saving') : t('admin.accountInspection.save') }}
      </button>
    </div>

    <p v-if="validationError" class="mb-3 text-sm text-red-600 dark:text-red-400" role="alert">{{ validationError }}</p>
    <fieldset :disabled="saving" class="grid min-w-0 gap-4 md:grid-cols-2 xl:grid-cols-4">
      <label class="toggle-field"><span>{{ t('admin.accountInspection.quality.enabled') }}</span><Toggle v-model="settings.enabled" /></label>
      <label class="toggle-field"><span>{{ t('admin.accountInspection.quality.publicEnabled') }}</span><Toggle v-model="settings.public_enabled" /></label>
      <label class="field-group">
        <span class="field-label">{{ t('admin.accountInspection.quality.interval') }}</span>
        <select v-model.number="settings.interval_minutes" class="input">
          <option v-for="value in [5, 10, 15, 30, 60]" :key="value" :value="value">{{ t('admin.accountInspection.settings.minutes', { value }) }}</option>
        </select>
      </label>
      <label class="field-group">
        <span class="field-label">{{ t('admin.accountQuality.timeout') }}</span>
        <input v-model.number="settings.timeout_seconds" class="input" type="number" min="30" max="300" required />
        <span class="field-hint">{{ t('admin.accountQuality.timeoutHint') }}</span>
      </label>
      <label class="field-group">
        <span class="field-label">{{ t('admin.accountInspection.quality.model') }}</span>
        <input
          v-model="settings.model"
          list="quality-model-suggestions"
          class="input"
          :placeholder="t('admin.accountInspection.quality.modelPlaceholder')"
          aria-describedby="quality-model-hint"
        />
        <datalist id="quality-model-suggestions">
          <option v-for="model in modelSuggestions" :key="model" :value="model" />
        </datalist>
        <span id="quality-model-hint" class="field-hint">{{ t('admin.accountQuality.modelHint') }}</span>
      </label>
      <label class="field-group">
        <span class="field-label">{{ t('admin.accountInspection.quality.effort') }}</span>
        <select v-model="effectiveEffort" :disabled="effortOnlyUsesDefault" class="input" data-testid="quality-effort">
          <option value="default">{{ t('common.accountQuality.effortDefault') }}</option>
          <option v-for="value in effortOptions" :key="value" :value="value">{{ value }}</option>
        </select>
        <span v-if="effortHint" class="field-hint">{{ effortHint }}</span>
      </label>
      <label class="field-group">
        <span class="field-label">{{ t('admin.accountInspection.quality.maxConcurrent') }}</span>
        <input v-model.number="settings.max_concurrent" class="input" type="number" min="1" max="200" required />
        <span class="field-hint">{{ t('admin.accountInspection.quality.maxConcurrentHint') }}</span>
      </label>
      <label class="toggle-field"><span>{{ t('admin.accountQuality.injectTurnState') }}</span><Toggle v-model="settings.inject_turn_state" data-testid="quality-inject-turn-state" /></label>
    </fieldset>

    <fieldset :disabled="saving" class="probe-section">
      <div class="grid gap-4 md:grid-cols-2 xl:col-span-2">
        <label class="field-group" :class="{ 'md:col-span-2': settings.account_scope === 'all' }">
          <span class="field-label">{{ t('admin.accountQuality.scope') }}</span>
          <select v-model="settings.account_scope" data-testid="quality-account-scope" class="input" @change="resetScope">
            <option value="oauth">{{ t('admin.accountQuality.scopeOAuth') }}</option>
            <option value="all">{{ t('admin.accountQuality.scopeAll') }}</option>
            <option value="group">{{ t('admin.accountQuality.scopeGroup') }}</option>
            <option value="accounts">{{ t('admin.accountQuality.scopeAccounts') }}</option>
          </select>
        </label>
        <label v-if="needsSource" class="field-group">
          <span class="field-label">{{ t('admin.accountInspection.quality.sourceGroup') }}</span>
          <select v-model="settings.source_group_id" data-testid="quality-source-group" class="input" @change="resetTarget">
            <option :value="null">{{ settings.account_scope === 'oauth' ? t('admin.accountInspection.quality.allGroups') : t('admin.accountQuality.selectGroup') }}</option>
            <option v-for="group in sourceGroups" :key="group.id" :value="group.id">{{ group.name }} · {{ group.platform }} (#{{ group.id }})</option>
          </select>
        </label>
        <label v-else-if="settings.account_scope === 'accounts'" class="field-group">
          <span class="field-label">{{ t('admin.accountQuality.accountIds') }}</span>
          <input v-model="accountIds" data-testid="quality-account-ids" class="input" placeholder="12, 15, 28" :aria-invalid="!parsedIds" />
          <span class="field-hint">{{ t('admin.accountQuality.accountIdsHint') }}</span>
        </label>
      </div>
      <div class="grid gap-4 md:grid-cols-2 xl:col-span-2">
        <label class="field-group" :class="{ 'md:col-span-2': settings.action_mode === 'record' }">
          <span class="field-label">{{ t('admin.accountQuality.actionMode') }}</span>
          <select v-model="settings.action_mode" class="input" data-testid="quality-action-mode" @change="enableRequiredStage">
            <option value="record">{{ t('admin.accountQuality.recordOnly') }}</option>
            <option value="switch_group">{{ t('admin.accountQuality.switchGroup') }}</option>
            <option value="auto_pause">{{ t('admin.accountQuality.autoPause') }}</option>
          </select>
        </label>
        <label v-if="switchGroup" class="field-group">
          <span class="field-label">{{ t('admin.accountInspection.quality.degradedGroup') }}</span>
          <select v-model="settings.degraded_group_id" data-testid="quality-degraded-group" class="input">
            <option :value="null">{{ t('admin.accountQuality.selectGroup') }}</option>
            <option v-for="group in targetGroups" :key="group.id" :value="group.id">{{ group.name }} · {{ group.platform }} (#{{ group.id }})</option>
          </select>
        </label>
        <label v-else-if="autoPause" class="toggle-field md:mt-5">
          <span>{{ t('admin.accountQuality.autoResumeManual') }}</span>
          <Toggle v-model="settings.auto_resume_manual" data-testid="quality-auto-resume-manual" />
        </label>
      </div>
      <template v-if="settings.action_mode !== 'record'">
        <label class="field-group">
          <span class="field-label">{{ autoPause ? t('admin.accountQuality.pauseThreshold') : t('admin.accountInspection.quality.failureThreshold') }}</span>
          <input v-model.number="settings.failure_threshold" class="input" type="number" min="1" required />
        </label>
        <label class="field-group">
          <span class="field-label">{{ autoPause ? t('admin.accountQuality.resumeThreshold') : t('admin.accountInspection.quality.recoveryThreshold') }}</span>
          <input v-model.number="settings.recovery_threshold" class="input" type="number" min="1" required />
        </label>
        <p class="self-center text-xs leading-5 text-gray-500 dark:text-dark-400 xl:col-span-2">
          {{ autoPause ? t('admin.accountQuality.autoPauseHint') : t('admin.accountQuality.switchGroupHint') }}
          <span v-if="autoPause && settings.auto_resume_manual">{{ t('admin.accountQuality.autoResumeManualHint') }}</span>
        </p>
      </template>
      <p v-if="autoPause || saved.action_mode === 'auto_pause'" class="col-span-full text-xs text-amber-700 dark:text-amber-300">
        {{ t('admin.accountQuality.manualResumeHint') }}
      </p>
    </fieldset>

    <fieldset :disabled="saving" class="probe-section">
      <label class="toggle-field">
        <span>{{ t('admin.accountQuality.stage1Enabled') }}</span>
        <Toggle v-model="settings.stage1_enabled" data-testid="quality-stage1-switch" :disabled="autoPause" class="disabled:cursor-not-allowed disabled:opacity-60" />
      </label>
      <template v-if="settings.stage1_enabled">
        <label class="field-group">
          <span class="field-label">{{ t('admin.accountQuality.questionPreset') }}</span>
          <select v-model="selectedQuestion" class="input" data-testid="quality-question-preset">
            <option value="candy" :disabled="!presets.some(item => item.id === 'candy')">{{ t('admin.accountQuality.candy') }}</option>
            <option value="tibo" :disabled="!presets.some(item => item.id === 'tibo')">{{ t('admin.accountQuality.tibo') }}</option>
            <option value="custom">{{ t('admin.accountQuality.custom') }}</option>
          </select>
        </label>
        <label class="field-group">
          <span class="field-label">{{ t('admin.accountQuality.stage1Answer') }}</span>
          <input v-model="settings.stage1_answer" class="input" data-testid="quality-question-answer" maxlength="100" required />
          <span class="field-hint">{{ selectedQuestion === 'tibo' ? t('admin.accountQuality.booleanHint') : t('admin.accountQuality.exactHint') }}</span>
        </label>
        <label class="field-group">
          <span class="field-label">{{ t('admin.accountQuality.minReasoningTokens') }}</span>
          <input v-model.number="settings.min_reasoning_tokens" class="input" type="number" min="0" max="1000000" />
          <span class="field-hint">{{ t('admin.accountQuality.minReasoningTokensHint') }}</span>
        </label>
        <label class="field-group col-span-full">
          <span class="field-label">{{ t('admin.accountQuality.stage1Prompt') }}</span>
          <textarea v-model="settings.stage1_prompt" class="input min-h-24" data-testid="quality-question-prompt" maxlength="2000" required />
        </label>
      </template>
    </fieldset>

    <fieldset :disabled="saving" class="probe-section">
      <label class="toggle-field"><span>{{ t('admin.accountQuality.stage2Enabled') }}</span><Toggle v-model="settings.stage2_enabled" /></label>
      <template v-if="settings.stage2_enabled">
        <label class="field-group">
          <span class="field-label">{{ t('admin.accountQuality.codeMatchThreshold') }}</span>
          <input v-model.number="settings.code_match_threshold" data-testid="code-match-threshold" class="input" type="number" min="1" max="100" step="1" />
          <span class="field-hint">{{ t('admin.accountQuality.codeMatchHint') }}</span>
        </label>
        <label class="field-group md:col-span-2">
          <span class="field-label">{{ t('admin.accountQuality.codeMatchNormalClass') }}</span>
          <select v-model="settings.code_match_normal_class" data-testid="code-match-normal-class" class="input">
            <option value="model_a">{{ t('admin.accountQuality.codeMatchModelANormal') }}</option>
            <option value="other">{{ t('admin.accountQuality.codeMatchOtherNormal') }}</option>
          </select>
        </label>
        <label class="field-group col-span-full">
          <span class="field-label">{{ t('admin.accountQuality.stage2Prompt') }}</span>
          <textarea v-model="settings.stage2_prompt" class="input min-h-24" maxlength="2000" />
        </label>
      </template>
      <p class="col-span-full text-xs text-gray-500 dark:text-dark-400">{{ t('admin.accountQuality.stagePolicyHint') }}</p>
    </fieldset>
  </form>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Toggle from '@/common/widgets/forms/Toggle.vue'
import type { AccountQualityProbePlatform, AccountQualityQuestion, AccountQualitySettings } from '../../data/dtos/accountQualityDtos'

const props = defineProps<{
  saved: AccountQualitySettings
  presets: AccountQualityQuestion[]
  groups: Array<{ id: number; name: string; platform?: string }>
  probePlatforms?: AccountQualityProbePlatform[]
  loading: boolean
  saving: boolean
}>()
const emit = defineEmits<{ save: [settings: AccountQualitySettings] }>()
const { t } = useI18n()

function draft() {
  const saved = props.saved
  return {
    ...saved,
    model: saved.model?.trim() ?? '',
    effort: saved.effort?.trim() || 'medium',
    stage1_enabled: saved.action_mode === 'auto_pause' || (saved.stage1_enabled ?? false),
    stage2_enabled: saved.stage2_enabled ?? true,
    auto_resume_manual: saved.auto_resume_manual ?? false,
    public_enabled: saved.public_enabled ?? false,
    inject_turn_state: saved.inject_turn_state ?? false,
    question_preset: saved.question_preset ?? 'custom',
    account_scope: saved.account_scope ?? 'oauth',
    action_mode: saved.action_mode ?? (saved.degraded_group_id ? 'switch_group' : 'record'),
  } satisfies AccountQualitySettings
}

const settings = ref(draft())
const accountIds = ref('')
let customDraft: Pick<AccountQualitySettings, 'stage1_prompt' | 'stage1_answer'> | undefined
watch(() => props.saved, saved => {
  settings.value = draft()
  accountIds.value = (saved.account_ids ?? []).join(', ')
  customDraft = undefined
}, { immediate: true })

const autoPause = computed(() => settings.value.action_mode === 'auto_pause')
const switchGroup = computed(() => settings.value.action_mode === 'switch_group')
const needsSource = computed(() => ['oauth', 'group'].includes(settings.value.account_scope))
// 只有旧概览未提供能力目录时，才回退到原来的分组过滤规则。
const legacyOAuthPlatforms = ['openai', 'gemini']
const legacyTextPlatforms = [...legacyOAuthPlatforms, 'antigravity', 'ollama_cloud', 'kimi', 'zhipu', 'deepseek', 'minimax']
const scopeCapabilities = computed(() =>
  (props.probePlatforms ?? []).filter(item => settings.value.account_scope !== 'oauth' || item.oauth)
)
const sourceGroups = computed(() => {
  const platforms = props.probePlatforms?.length
    ? scopeCapabilities.value.map(item => item.platform)
    : settings.value.account_scope === 'oauth' ? legacyOAuthPlatforms : legacyTextPlatforms
  return props.groups.filter(group => group.platform && platforms.includes(group.platform))
})
const sourceGroup = computed(() => needsSource.value
  ? sourceGroups.value.find(group => group.id === settings.value.source_group_id)
  : undefined)
const selectedProbeCapabilities = computed(() => {
  const platform = sourceGroup.value?.platform
  return platform ? scopeCapabilities.value.filter(item => item.platform === platform) : scopeCapabilities.value
})
const modelSuggestions = computed(() => [
  ...new Set(selectedProbeCapabilities.value.flatMap(item => item.models).map(id => id.trim()).filter(Boolean)),
])
const effortOptions = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max']
const effortOnlyUsesDefault = computed(() =>
  selectedProbeCapabilities.value.length > 0 && selectedProbeCapabilities.value.every(item => !item.supports_effort)
)
// 切到不支持强度的分组时，展示和提交都使用默认值；切回来仍保留未保存的选择。
const effectiveEffort = computed({
  get: () => effortOnlyUsesDefault.value ? 'default' : settings.value.effort,
  set: (value: string) => { settings.value.effort = value },
})
const effortHint = computed(() => {
  if (effortOnlyUsesDefault.value) return t('admin.accountQuality.effortUnsupportedHint')
  if (selectedProbeCapabilities.value.some(item => !item.supports_effort)) return t('admin.accountQuality.effortMixedHint')
  return t('admin.accountQuality.effortHint')
})
const targetGroups = computed(() => {
  const source = sourceGroup.value
  return sourceGroups.value.filter(group => !source || (group.id !== source.id && group.platform === source.platform))
})

function resetTarget() {
  if (!targetGroups.value.some(group => group.id === settings.value.degraded_group_id)) settings.value.degraded_group_id = null
}
function resetScope() {
  if (!needsSource.value || !sourceGroups.value.some(group => group.id === settings.value.source_group_id)) settings.value.source_group_id = null
  resetTarget()
}
function enableRequiredStage() {
  if (autoPause.value) settings.value.stage1_enabled = true
}

const selectedQuestion = computed({
  get: () => settings.value.question_preset,
  set: (id: NonNullable<AccountQualitySettings['question_preset']>) => {
    const current = settings.value
    if (current.question_preset === 'custom') customDraft = { stage1_prompt: current.stage1_prompt, stage1_answer: current.stage1_answer }
    const preset = props.presets.find(item => item.id === id)
    if (preset) {
      current.stage1_prompt = preset.prompt
      current.stage1_answer = preset.answer
    } else if (id === 'custom' && customDraft) {
      Object.assign(current, customDraft)
    }
    current.question_preset = id
  },
})

const parsedIds = computed(() => {
  const tokens = accountIds.value.trim().split(/[\s,，]+/).filter(Boolean)
  if (!tokens.length || tokens.some(token => !/^\d+$/.test(token))) return null
  const ids = [...new Set(tokens.map(Number))]
  return ids.length <= 1000 && ids.every(id => Number.isSafeInteger(id) && id > 0) ? ids : null
})
const validationError = computed(() => {
  const config = settings.value
  if (config.account_scope === 'accounts' && !parsedIds.value) return t('admin.accountQuality.invalidIds')
  if (needsSource.value && (config.account_scope === 'group' || config.source_group_id) &&
      !sourceGroups.value.some(group => group.id === config.source_group_id)) return t('admin.accountQuality.selectSource')
  if (switchGroup.value && !targetGroups.value.some(group => group.id === config.degraded_group_id)) return t('admin.accountQuality.selectTarget')
  if (config.stage1_enabled && (!config.stage1_prompt?.trim() || !config.stage1_answer?.trim())) return t('admin.accountQuality.missingQuestion')
  return ''
})

function submit() {
  if (props.saving || props.loading || validationError.value) return
  const config = settings.value
  emit('save', {
    ...config,
    model: config.model.trim(),
    effort: effectiveEffort.value,
    auto_resume_manual: autoPause.value && config.auto_resume_manual,
    source_group_id: needsSource.value ? config.source_group_id : null,
    account_ids: config.account_scope === 'accounts' ? parsedIds.value ?? [] : [],
    degraded_group_id: switchGroup.value ? config.degraded_group_id : null,
  })
}
</script>

<style scoped>
.probe-section { @apply mt-4 grid min-w-0 gap-4 border-t border-gray-200 pt-4 dark:border-dark-700 md:grid-cols-2 xl:grid-cols-4; }
.field-group { @apply flex min-w-0 flex-col gap-1.5; }
.field-label { @apply text-xs text-gray-600 dark:text-dark-300; }
.field-hint { @apply text-xs leading-4 text-gray-500 dark:text-dark-400; }
.toggle-field { @apply flex items-center justify-between gap-3 self-start rounded-xl border border-gray-200/80 bg-gray-50 px-3.5 py-2.5 text-sm text-gray-700 dark:border-dark-700 dark:bg-dark-800/70 dark:text-gray-200; }
</style>
