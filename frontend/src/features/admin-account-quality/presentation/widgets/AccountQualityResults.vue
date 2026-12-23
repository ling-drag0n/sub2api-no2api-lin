<template>
  <ResultTable
    class="quality-results"
    :title="t('admin.accountQuality.resultsTitle')"
    :placeholder="t('admin.accountInspection.results.search')"
    :empty-text="running ? t('admin.accountQuality.progressPreparing') : t('admin.accountInspection.results.noResults')"
    :error="error"
    :loading="loading"
    :page="results?.page || 1"
    :page-size="pageSize"
    :total="results?.total || 0"
    :query="query"
    :filters="filters"
    :columns="columns"
    @retry="emit('retry')"
    @query="emit('query', $event)"
    @page="emit('page', $event)"
    @page-size="emit('pageSize', $event)"
  >
    <template v-if="truncated" #description>
      <p class="muted -mt-1 px-4 pb-3">{{ t('admin.accountQuality.storedResultsOnly') }}</p>
    </template>
    <template #actions>
      <th scope="col" class="w-12"><span class="sr-only">{{ t('common.accountQuality.details') }}</span></th>
    </template>
    <tbody v-for="row in results?.items" :key="row.account_id">
      <tr class="result-row hover:bg-gray-50 dark:hover:bg-dark-700/40" :class="{ 'bg-gray-50 dark:bg-dark-700/40': expanded.has(row.account_id) }">
        <th scope="row" class="account text-left font-normal">
          <div class="truncate font-medium text-gray-900 dark:text-gray-100" :title="row.name">{{ row.name }}</div>
          <div class="muted mt-1 truncate">#{{ row.account_id }} · {{ platformLabel(row.platform) }}</div>
        </th>
        <td class="status">
          <span class="badge" :class="qualityStatusClass(row.quality_status)">
            <span class="h-1.5 w-1.5 shrink-0 rounded-full bg-current" aria-hidden="true"></span>
            {{ qualityStatusLabel(row.quality_status) }}
          </span>
          <p v-if="row.quality_consecutive_failures" class="muted mt-1">
            {{ t('admin.accountQuality.failStreak', { count: row.quality_consecutive_failures }) }}
          </p>
          <p v-if="row.quality_consecutive_passes" class="muted mt-1">
            {{ t('admin.accountQuality.passStreak', { count: row.quality_consecutive_passes }) }}
          </p>
        </td>
        <td class="stages">
          <div v-if="row.quality_answer_outcome" :class="{ 'font-medium text-red-600 dark:text-red-400': row.quality_answer_outcome === 'wrong' }">
            {{ answerLabel(row.quality_answer_outcome) }}
          </div>
          <div v-else-if="row.quality_phase && row.quality_phase !== row.quality_status">{{ phaseLabel(row.quality_phase) }}</div>
          <div v-if="row.quality_stage1_status || row.quality_stage2_status" class="muted flex flex-wrap gap-x-3 gap-y-1">
            <span>{{ t('admin.accountQuality.textStage') }} {{ qualityStageLabel(row.quality_stage1_status) }}</span>
            <span>{{ t('admin.accountQuality.drawingStage') }} {{ qualityStageLabel(row.quality_stage2_status) }}</span>
          </div>
        </td>
        <td class="metric tokens">
          <span class="mobile-label muted">{{ t('admin.accountQuality.tokenColumn') }}</span>
          {{ row.quality_reasoning_tokens == null ? t('common.unknown') : row.quality_reasoning_tokens.toLocaleString() }}
        </td>
        <td class="metric duration">
          <span class="mobile-label muted">{{ t('admin.accountQuality.probeLatency') }}</span>
          <span v-if="row.quality_status === 'running'">
            {{ elapsed(row.quality_started_at) }}
            <span v-if="row.quality_answer_outcome && row.quality_phase" class="muted block">{{ phaseLabel(row.quality_phase) }}</span>
          </span>
          <span v-else-if="row.quality_latency_ms != null">{{ Math.round(row.quality_latency_ms).toLocaleString() }} ms</span>
          <span v-else>—</span>
        </td>
        <td class="action text-xs leading-5">
          <div v-if="row.quality_action" class="line-clamp-2" :title="actionLabel(row.quality_action)">{{ actionLabel(row.quality_action) }}</div>
          <p
            v-if="row.quality_error || row.quality_label"
            class="truncate"
            :title="row.quality_error || row.quality_label"
            :class="row.quality_error ? 'text-red-600 dark:text-red-400' : 'muted'"
          >
            {{ row.quality_error || row.quality_label }}
          </p>
          <span v-else-if="!row.quality_action" class="no-action muted">—</span>
        </td>
        <td class="toggle">
          <button
            type="button"
            class="inline-flex h-9 w-9 items-center justify-center rounded-md text-gray-500 hover:bg-gray-100 hover:text-primary-600 focus-visible:ring-2 focus-visible:ring-primary-500 dark:text-gray-400 dark:hover:bg-dark-700"
            :aria-expanded="expanded.has(row.account_id)"
            :aria-label="`${t('common.accountQuality.details')} · ${row.name} #${row.account_id}`"
            :title="expanded.has(row.account_id) ? t('common.collapse') : t('common.accountQuality.details')"
            @click="toggleDetails(row.account_id)"
          >
            <Icon :name="expanded.has(row.account_id) ? 'chevronUp' : 'chevronDown'" size="sm" aria-hidden="true" />
          </button>
        </td>
      </tr>
      <tr v-if="expanded.has(row.account_id)" class="detail-row">
        <td colspan="7" class="bg-gray-50 px-4 pb-4 pt-1 text-xs leading-5 [overflow-wrap:anywhere] dark:bg-dark-700/40">
          <div class="flex flex-wrap items-baseline gap-x-5 gap-y-1 border-t border-gray-200 pt-3 dark:border-dark-600">
            <strong class="font-medium">{{ row.name }}</strong>
            <span v-if="row.quality_phase">{{ phaseLabel(row.quality_phase) }}</span>
            <span v-if="row.quality_started_at">{{ t('admin.accountQuality.elapsed') }} {{ elapsed(row.quality_started_at, row.quality_completed_at) }}</span>
            <span v-if="row.quality_code_match">
              {{ t('admin.accountQuality.codeMatchScore', { score: row.quality_code_match.score, threshold: row.quality_code_match.threshold }) }}
            </span>
            <span v-if="row.quality_action">{{ actionLabel(row.quality_action) }}</span>
            <span v-if="row.quality_label">{{ row.quality_label }}</span>
          </div>
          <p v-if="row.quality_error" class="mt-2 whitespace-pre-wrap text-red-700 dark:text-red-300">{{ row.quality_error }}</p>
          <div v-if="row.quality_turn_states?.length || row.quality_injected_turn_states?.length" class="mt-3">
            <p class="muted font-medium">{{ t('admin.accountQuality.turnState') }}</p>
            <div class="states mt-1 grid gap-3">
              <div v-if="row.quality_turn_states?.length" data-testid="quality-captured-turn-states">
                <p class="mb-1 font-medium">{{ t('admin.accountQuality.turnStateCaptured') }}</p>
                <code v-for="state in row.quality_turn_states" :key="state">{{ state }}</code>
              </div>
              <div v-if="row.quality_injected_turn_states?.length" data-testid="quality-injected-turn-states">
                <p class="mb-1 font-medium">{{ t('admin.accountQuality.turnStateInjected') }}</p>
                <code v-for="state in row.quality_injected_turn_states" :key="state">{{ state }}</code>
              </div>
            </div>
          </div>
        </td>
      </tr>
    </tbody>
  </ResultTable>
</template>

<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import ResultTable from '@/common/widgets/data/ResultTable.vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/common/widgets/icons/Icon.vue'
import { platformLabel } from '@/core/utils/platformColors'
import type { AccountQualityOverview } from '../../data/dtos/accountQualityDtos'

const props = defineProps<{
  results?: AccountQualityOverview['results']
  runId?: string
  truncated?: boolean
  error?: string
  pageSize: number
  query: Record<string, string>
  loading: boolean
  running: boolean
  elapsed: (start?: string | null, end?: string | null) => string
}>()
const emit = defineEmits<{
  retry: []
  query: [query: Record<string, string>]
  page: [page: number]
  pageSize: [size: number]
}>()
const { t } = useI18n()
const expanded = reactive(new Set<number>())
watch([() => props.runId, () => props.results?.page, () => props.query, () => props.pageSize], () => expanded.clear())

const columns = computed(() => [
  { key: 'name', label: t('admin.accountInspection.results.account'), class: 'w-[23%]' },
  { key: 'quality_status', label: t('admin.accountInspection.results.state'), class: 'w-[13%]' },
  { key: 'quality_answer_outcome', label: t('admin.accountQuality.stageResults'), class: 'w-[19%]' },
  { key: 'quality_reasoning_tokens', label: t('admin.accountQuality.tokenColumn'), title: t('admin.accountQuality.reasoningTokens'), class: 'w-[13%] text-right' },
  { key: 'quality_latency_ms', label: t('admin.accountQuality.probeLatency'), class: 'w-[12%] text-right' },
  { key: 'quality_action', label: t('admin.accountInspection.results.action'), class: 'pl-5' },
])
const filters = computed(() => [
  {
    key: 'status', label: t('admin.accountInspection.results.all'),
    options: ['healthy', 'degraded', 'uncertain', 'error', 'queued', 'running', 'skipped', 'disabled']
      .map(value => ({ value, label: qualityStatusLabel(value) })),
  },
  {
    key: 'answer', label: t('admin.accountQuality.allAnswers'),
    options: ['passed', 'wrong', 'error', 'uncertain'].map(value => ({ value, label: answerLabel(value) })),
  },
  {
    key: 'action', label: t('admin.accountQuality.allActions'),
    options: [
      'auto_paused', 'auto_resumed', 'kept_last_account', 'auto_pause_failed', 'switched_group',
      'restored_group', 'degraded_group_already_active', 'manual_group_change_preserved',
      'group_platform_skipped', 'group_switch_failed', 'degraded', 'healthy', 'none',
    ].map(value => ({ value, label: actionLabel(value) })),
  },
])

function toggleDetails(id: number) {
  if (expanded.has(id)) {
    expanded.delete(id)
  } else {
    expanded.add(id)
  }
}

function qualityStageLabel(status?: string): string {
  switch (status) {
    case 'passed': return t('admin.accountQuality.stagePassed')
    case 'wrong': return t('admin.accountQuality.stageWrong')
    case 'interrupted': return t('admin.accountQuality.outputInterrupted')
    default: return qualityStatusLabel(status)
  }
}

function qualityStatusLabel(status?: string): string {
  switch (status) {
    case 'running': return t('admin.accountInspection.running')
    case 'queued': return t('admin.accountQuality.queued')
    case 'disabled': return t('admin.accountQuality.stageDisabled')
    case 'skipped': return t('admin.accountQuality.skipped')
    case 'healthy': return t('admin.accountQuality.passed')
    case 'degraded': return t('common.accountQuality.degraded')
    case 'uncertain': return t('admin.accountQuality.uncertain')
    case 'error': return t('admin.accountQuality.errors')
    default: return '—'
  }
}

function qualityStatusClass(status?: string): string {
  switch (status) {
    case 'healthy': return 'badge-success'
    case 'degraded':
    case 'uncertain': return 'badge-warning'
    case 'error': return 'badge-danger'
    case 'running': return 'badge-primary'
    default: return 'badge-gray'
  }
}

function answerLabel(answer: string): string {
  if (answer === 'passed') return t('admin.accountQuality.answerCorrect')
  if (answer === 'wrong') return t('admin.accountQuality.answerWrong')
  if (answer === 'error') return t('admin.accountQuality.answerError')
  if (answer === 'uncertain') return t('admin.accountQuality.answerUnknown')
  return t('common.unknown')
}

function actionLabel(action?: string): string {
  switch (action) {
    case 'none': return t('admin.accountQuality.noAction')
    case 'auto_paused': return t('admin.accountQuality.autoPaused')
    case 'auto_resumed': return t('admin.accountQuality.autoResumed')
    case 'kept_last_account': return t('admin.accountQuality.keptLastAccount')
    case 'auto_pause_failed': return t('admin.accountQuality.autoPauseFailed')
    case 'switched_group': return t('admin.accountInspection.quality.switched')
    case 'degraded_group_already_active': return t('admin.accountInspection.quality.alreadyDegraded')
    case 'restored_group': return t('admin.accountInspection.quality.restored')
    case 'manual_group_change_preserved': return t('admin.accountInspection.quality.manualChange')
    case 'group_platform_skipped': return t('admin.accountQuality.groupPlatformSkipped')
    case 'group_switch_failed': return t('admin.accountInspection.quality.switchFailed')
    case 'degraded': return t('admin.accountInspection.quality.degraded')
    case 'healthy': return t('admin.accountInspection.quality.healthy')
    default: return action ? t('common.unknown') : '—'
  }
}

function phaseLabel(phase?: string): string {
  const labels: Record<string, string> = {
    queued: t('admin.accountQuality.queued'),
    stage1: t('admin.accountQuality.stage1Running'),
    stage2: t('admin.accountQuality.stage2Running'),
    rendering: t('admin.accountQuality.rendering'),
    saving: t('admin.accountQuality.persisting'),
    complete: t('admin.accountQuality.completed'),
    skipped: t('admin.accountQuality.skipped'),
    cancelled: t('admin.accountQuality.cancelled')
  }
  return labels[phase || ''] || '—'
}
</script>

<style scoped>
.muted {
  @apply text-xs text-gray-500 dark:text-gray-400;
}

.result-row > * {
  @apply px-2 py-3;
}

tbody + tbody .result-row > * {
  @apply border-t border-gray-100 dark:border-dark-700;
}

.result-row .account {
  @apply pl-4;
}

.stages > div + div {
  @apply mt-1;
}

.action {
  @apply pl-5;
}

.metric {
  @apply text-right tabular-nums;
}

.mobile-label {
  display: none;
}

.states {
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 20rem), 1fr));
}

.states code {
  @apply mb-1 block max-h-32 overflow-auto whitespace-pre-wrap break-all rounded border bg-white px-2 py-1.5 text-xs dark:bg-dark-900;
}

@container (max-width: 56rem) {
  tbody, .detail-row, .detail-row td {
    display: block;
  }

  .result-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) max-content 2.25rem;
    grid-template-areas:
      "account status toggle"
      "stages stages stages"
      "tokens duration duration"
      "action action action";
    @apply items-center gap-x-2 px-4 py-3;
  }

  tbody + tbody .result-row {
    @apply border-t;
  }

  .result-row > *, .result-row .account, tbody + tbody .result-row > * {
    @apply min-w-0 border-0 p-0;
  }

  .account { grid-area: account; }
  .status { grid-area: status; text-align: right; }
  .toggle { grid-area: toggle; }
  .tokens { grid-area: tokens; }
  .duration { grid-area: duration; justify-content: end; }
  .stages { grid-area: stages; }
  .action { grid-area: action; }
  .no-action { display: none; }

  .stages, .metric {
    @apply mt-2 flex flex-wrap items-baseline gap-x-2 text-left text-xs;
  }

  .stages {
    @apply justify-between;
  }

  .stages > div + div { margin-top: 0; }
  .mobile-label { display: inline; }
  .action > .line-clamp-2 { display: block; }
  .action > :first-child:not(.no-action) { margin-top: 0.5rem; }
}

@container (min-width: 36rem) and (max-width: 56rem) {
  .result-row {
    grid-template-columns: minmax(0, 1.3fr) minmax(0, 1fr) auto 2.25rem;
    grid-template-areas:
      "account stages status toggle"
      "action tokens duration duration";
    @apply gap-x-4;
  }

  .stages { @apply mt-0 block text-sm; }
  .stages > div + div { @apply mt-1; }
  .action { align-self: start; }
  .duration { @apply pr-11; }
}
</style>
