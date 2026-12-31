<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AccountInspectionPerformance } from '../../data/dtos/accountInspectionDtos'
import { performanceMetrics, type MetricKey } from './performancePolicy'

const props = defineProps<{ stats: AccountInspectionPerformance; reasons?: string[] }>()
const { t } = useI18n()
const samples = computed(() => {
  const { avg_tps, tps_samples, avg_ttft_ms, ttft_samples, avg_cache_hit_rate, cache_samples, quality_window, transport } = props.stats
  return {
    tps: [avg_tps, tps_samples],
    ttft_ms: [avg_ttft_ms, ttft_samples],
    cache_percent: [avg_cache_hit_rate, cache_samples],
    quality_error_percent: [quality_window?.total ? quality_window.wrong / quality_window.total : null, quality_window?.total],
    http_error_percent: [transport?.http_responses ? transport.http_errors / transport.http_responses : null, transport?.http_responses],
    ws_disconnect_percent: [transport?.ws_turns ? transport.ws_disconnects / transport.ws_turns : null, transport?.ws_turns],
  } as const
})
function valueLabel(key: MetricKey) {
  const [value, count] = samples.value[key]
  if (!count || count < 0 || value == null || !Number.isFinite(value)) return '—'
  const display = key.endsWith('_percent') ? `${(100 * value).toFixed(1)}%` : value.toFixed(1)
  return `${display} (${count})`
}
const flagged = (key: MetricKey) => props.reasons?.some(reason => reason.startsWith(`performance_${key}_`))
</script>

<template>
  <details :open="performanceMetrics.some(({ key }) => flagged(key))" class="text-xs text-gray-600 dark:text-gray-300">
    <summary class="cursor-pointer text-primary-700 dark:text-primary-300">
      {{ t('admin.accountInspection.performance.observed', { minutes: stats.window_minutes }) }}
    </summary>
    <dl class="mt-2 space-y-1 tabular-nums">
      <div v-for="{ key } in performanceMetrics" :key="key" class="flex flex-wrap justify-between gap-x-2" :class="{ 'font-medium text-red-700 dark:text-red-300': flagged(key) }">
        <dt>{{ t(`admin.accountInspection.performance.metrics.${key}`) }}</dt>
        <dd>{{ valueLabel(key) }}</dd>
      </div>
    </dl>
  </details>
</template>
