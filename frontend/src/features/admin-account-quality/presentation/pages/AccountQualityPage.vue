<template>
  <AppLayout>
    <div class="mx-auto max-w-[1400px] space-y-5 pb-12">
      <header class="flex flex-wrap items-start justify-between gap-4 border-b border-gray-200 pb-4 dark:border-dark-700">
        <div>
          <div class="flex items-center gap-2">
            <Icon name="chart" size="lg" class="text-primary-600 dark:text-primary-400" />
            <h1 class="text-xl font-semibold text-gray-900 dark:text-white">{{ t('admin.accountQuality.title') }}</h1>
            <span class="rounded-md px-2 py-0.5 text-xs font-medium" :class="statusClass">{{ statusLabel }}</span>
          </div>
          <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.accountQuality.description') }}</p>
          <p class="mt-2 text-xs text-gray-400">{{ t('admin.accountInspection.lastRun') }} {{ run?.completed_at ? formatDateTime(run.completed_at) : '-' }} · {{ t('admin.accountInspection.nextRun') }} {{ run?.next_run_at && settings?.enabled ? formatDateTime(run.next_run_at) : '-' }}</p>
        </div>
        <div class="flex flex-wrap gap-2">
          <a class="btn btn-secondary inline-flex items-center gap-2" href="/monitor/quality/public" target="_blank" rel="noopener noreferrer">
            <Icon name="externalLink" size="sm" />
            <span>{{ t('admin.accountQuality.openPublic') }}</span>
          </a>
          <button class="btn btn-secondary" type="button" :disabled="loading || running || saving" @click="loadOverview()">{{ t('admin.accountInspection.refresh') }}</button>
          <button class="btn btn-primary" type="button" :disabled="loading || running || saving || run?.status === 'running'" @click="runNow">{{ running || run?.status === 'running' ? t('admin.accountInspection.running') : t('admin.accountQuality.runNow') }}</button>
        </div>
      </header>

      <div v-if="errorMessage || run?.error" class="rounded-lg border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700 dark:border-red-900/50 dark:bg-red-950/30 dark:text-red-300">{{ errorMessage || run?.error }}</div>

      <section v-if="run?.progress" class="rounded-lg border border-primary-200 bg-primary-50 p-4 dark:border-primary-900/60 dark:bg-primary-950/30">
        <div class="flex flex-wrap items-center justify-between gap-2 text-sm font-medium"><span>{{ t('admin.accountQuality.progressTitle') }}</span><span>{{ runProgress.completed }} / {{ runProgress.total }}</span></div>
        <div role="progressbar" :aria-label="t('admin.accountQuality.progressTitle')" :aria-valuenow="runProgress.completed" :aria-valuemax="runProgress.total || 1" aria-valuemin="0" class="mt-3 h-2 overflow-hidden rounded-full bg-primary-100 dark:bg-primary-900"><div class="h-full rounded-full bg-primary-600 transition-all" :style="{ width: `${progressPercent}%` }" /></div>
        <p class="mt-2 text-xs text-primary-800 dark:text-primary-200">{{ t('admin.accountQuality.progressCounts', { queued: runProgress.queued || 0, running: runProgress.running || 0 }) }} · {{ t('admin.accountQuality.pendingRounds', { count: runProgress.pending_runs || 0 }) }} · {{ t('admin.accountQuality.elapsed') }} {{ elapsed(run?.started_at, run?.completed_at) }}</p>
      </section>

      <AccountQualitySettingsForm
        v-if="settings"
        :saved="settings"
        :presets="presets"
        :groups="groups"
        :probe-platforms="overview?.probe_platforms ?? []"
        :loading="loading || running"
        :saving="saving"
        @save="saveSettings"
      />

      <section class="grid grid-cols-2 overflow-hidden rounded-lg border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800 sm:grid-cols-3 xl:grid-cols-6">
        <div v-for="item in summaryItems" :key="item.key" class="border-b border-r border-gray-200 px-4 py-3 dark:border-dark-700"><dt class="text-xs text-gray-500">{{ item.label }}</dt><dd class="mt-1 text-lg font-semibold text-gray-900 dark:text-white">{{ item.value }}</dd></div>
      </section>

      <section class="rounded-lg border border-gray-200 bg-white p-4 dark:border-dark-700 dark:bg-dark-800">
        <div class="flex flex-wrap items-center justify-between gap-2"><div><h2 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.accountQuality.reasoningDistribution') }}</h2><p class="mt-1 text-xs text-gray-500">{{ t('admin.accountQuality.reasoningDistributionHint') }}</p></div><div class="text-xs text-gray-500">{{ t('admin.accountQuality.reasoningAverage') }}: {{ reasoningAverage }}</div></div>
        <div class="mt-4 grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-6"><div v-for="bucket in reasoningBuckets" :key="bucket.key" class="rounded-md bg-gray-50 px-3 py-2 dark:bg-dark-900/60"><div class="text-xs text-gray-500">{{ reasoningBucketLabel(bucket.key) }}</div><div class="mt-1 text-lg font-semibold text-gray-900 dark:text-white">{{ bucket.count }}</div></div></div>
        <p class="mt-3 text-xs text-gray-400">{{ t('admin.accountQuality.reasoningMeasured', { measured: reasoningMeasured, unknown: reasoningUnknown }) }}</p>
      </section>

      <AccountQualityResults
        :run-id="run?.run_id"
        :truncated="run?.results_truncated"
        :results="overview?.results"
        :error="listError"
        :query="query"
        :page-size="pageSize"
        :loading="loading"
        :running="run?.status === 'running'"
        :elapsed="elapsed"
        @retry="loadOverview(false, 1)"
        @query="query = $event; loadOverview(false, 1)"
        @page="loadOverview(false, $event)"
        @page-size="pageSize = $event; loadOverview(false, 1)"
      />
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/common/widgets/layout/AppLayout.vue'
import Icon from '@/common/widgets/icons/Icon.vue'
import AccountQualityResults from '../widgets/AccountQualityResults.vue'
import AccountQualitySettingsForm from '../widgets/AccountQualitySettingsForm.vue'
import { useAppStore } from '@/core/stores/appStore'
import { extractApiErrorMessage } from '@/core/utils/apiError'
import { formatDateTime } from '@/core/utils/format'
import { getAll as getAllGroups } from '@/features/admin-groups/data/datasources/adminGroupQueries'
import { getOverview, runQualityMonitoring, updateSettings } from '../../data/datasources/accountQualityDatasource'
import type { AccountQualityOverview, AccountQualityQuestion, AccountQualitySettings } from '../../data/dtos/accountQualityDtos'

const { t } = useI18n()
const appStore = useAppStore()
const loading = ref(false)
const saving = ref(false)
const running = ref(false)
const errorMessage = ref('')
const listError = ref('')
const overview = ref<AccountQualityOverview | null>(null)
const run = computed(() => overview.value?.run)
const runProgress = computed(() => run.value?.progress ?? { total: 0, completed: 0 })
const progressPercent = computed(() => {
  const progress = runProgress.value
  return progress.total <= 0 ? 0 : Math.min(100, Math.round((progress.completed / progress.total) * 100))
})
const settings = ref<AccountQualitySettings>()
const presets = ref<AccountQualityQuestion[]>([])
const groups = ref<Array<{ id: number; name: string; platform?: string }>>([])
let timer: ReturnType<typeof setInterval> | null = null
const statusLabel = computed(() => run.value?.status === 'running' ? t('admin.accountInspection.status.running') : run.value?.status === 'failed' ? t('admin.accountInspection.status.failed') : run.value?.status === 'succeeded' ? t('admin.accountInspection.status.succeeded') : t('admin.accountInspection.status.idle')); const statusClass = computed(() => run.value?.status === 'failed' ? 'bg-red-50 text-red-700 dark:bg-red-950/40 dark:text-red-300' : run.value?.status === 'succeeded' ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-950/40 dark:text-emerald-300' : 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'); const summaryItems = computed(() => { const s = run.value?.summary ?? { inspected: 0, passed: 0, degraded: 0, uncertain: 0, errors: 0, switched: 0, reasoning_token_distribution: { average_tokens: null, measured_accounts: 0, unknown_accounts: 0, buckets: [] } }; return [{ key: 'inspected', label: t('admin.accountInspection.summary.inspected'), value: s.inspected }, { key: 'passed', label: t('admin.accountQuality.passed'), value: s.passed }, { key: 'degraded', label: t('admin.accountInspection.summary.qualityDegraded'), value: s.degraded }, { key: 'uncertain', label: t('admin.accountQuality.uncertain'), value: s.uncertain }, { key: 'errors', label: t('admin.accountQuality.errors'), value: s.errors }, { key: 'switched', label: t('admin.accountInspection.summary.qualitySwitched'), value: s.switched }] })
const reasoningDistribution = computed(() => run.value?.summary.reasoning_token_distribution ?? { average_tokens: null, measured_accounts: 0, unknown_accounts: 0, buckets: [] }); const reasoningBuckets = computed(() => reasoningDistribution.value.buckets); const reasoningAverage = computed(() => reasoningDistribution.value.average_tokens == null ? '-' : reasoningDistribution.value.average_tokens.toFixed(1)); const reasoningMeasured = computed(() => reasoningDistribution.value.measured_accounts); const reasoningUnknown = computed(() => reasoningDistribution.value.unknown_accounts)
function reasoningBucketLabel(key: string): string { const labels: Record<string, string> = { '0_49': t('admin.accountQuality.reasoningBuckets.0_49'), '50_99': t('admin.accountQuality.reasoningBuckets.50_99'), '100_249': t('admin.accountQuality.reasoningBuckets.100_249'), '250_499': t('admin.accountQuality.reasoningBuckets.250_499'), '500_999': t('admin.accountQuality.reasoningBuckets.500_999'), '1000_plus': t('admin.accountQuality.reasoningBuckets.1000_plus') }; return labels[key] ?? key }

const query = ref<Record<string, string>>({})
const pageSize = ref(50)
let listController: AbortController | undefined
const now = ref(Date.now())
let elapsedTimer: ReturnType<typeof setInterval> | undefined
let disposed = false
function elapsed(start?: string | null, end?: string | null): string {
  const started = Date.parse(start || '')
  if (!Number.isFinite(started)) return '—'
  const duration = Math.max(0, Math.floor(((end ? Date.parse(end) : now.value) - started) / 1000))
  return `${Math.floor(duration / 60)}m ${duration % 60}s`
}

async function loadOverview(refreshSettings = true, page = overview.value?.results.page || 1) {
  if (disposed || running.value) return
  listController?.abort()
  const controller = new AbortController()
  listController = controller
  loading.value = true
  listError.value = ''
  try {
    const data = await getOverview({ ...query.value, page, page_size: pageSize.value }, controller.signal)
    if (controller.signal.aborted) return
    const priorStatus = run.value?.status
    overview.value = data
    if (refreshSettings || !settings.value) {
      settings.value = data.settings
      presets.value = data.question_presets ?? []
      errorMessage.value = ''
    }
    if (priorStatus === 'running' && data.run.status === 'succeeded') appStore.showSuccess(t('admin.accountQuality.runCompleted', { count: data.run.summary.degraded }))
  } catch (error) {
    if (!controller.signal.aborted) listError.value = extractApiErrorMessage(error, t('admin.accountQuality.loadFailed'))
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}
async function saveSettings(payload: AccountQualitySettings) {
  saving.value = true
  try { settings.value = await updateSettings(payload); errorMessage.value = ''; appStore.showSuccess(t('admin.accountQuality.saved')) }
  catch (error) { errorMessage.value = extractApiErrorMessage(error, t('admin.accountQuality.saveFailed')) }
  finally { saving.value = false }
}
async function runNow() {
  running.value = true
  errorMessage.value = ''
  const filters = query.value
  const size = pageSize.value
  try {
    const data = await runQualityMonitoring({ ...filters, page: 1, page_size: size })
    if (disposed) return
    listError.value = ''
    overview.value = data
    if (data.run.status === 'running') appStore.showSuccess(t('admin.accountQuality.runStarted'))
    else appStore.showSuccess(t('admin.accountQuality.runCompleted', { count: data.run.summary.degraded }))
  } catch (error) {
    errorMessage.value = extractApiErrorMessage(error, t('admin.accountQuality.runFailed'))
  } finally {
    running.value = false
    if (query.value !== filters || pageSize.value !== size) void loadOverview(false, 1)
  }
}
onMounted(() => {
  void loadOverview()
  void getAllGroups().then(items => { groups.value = items.filter(item => item.status === 'active') }).catch(() => { groups.value = [] })
  timer = setInterval(() => { if (!loading.value && run.value?.status === 'running') void loadOverview(false) }, 5000)
  elapsedTimer = setInterval(() => { now.value = Date.now() }, 1000)
})
onBeforeUnmount(() => {
  disposed = true
  listController?.abort()
  if (timer) clearInterval(timer)
  clearInterval(elapsedTimer)
})
</script>
