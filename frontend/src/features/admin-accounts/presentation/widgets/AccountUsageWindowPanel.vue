<template>
  <div v-if="windows.length" data-testid="openai-rate-limit-buckets" class="space-y-1.5">
    <UsageProgressBar
      v-for="window in windows"
      :key="window.key"
      :data-testid="`openai-rate-limit-${window.key}`"
      :title="`${window.label} · ${formatResetTitle(window.resetsAt)}`"
      :label="window.label"
      :utilization="window.usedPercent"
      :resets-at="window.resetsAt"
      :color="window.color"
      :window-stats="getLocalStats(window.label)"
      :estimated-total-cost="getEstimatedTotalCost(window)"
      hide-expired-usage
      show-now-when-idle
      stretch
    />
  </div>

  <div v-if="localOnlyStats.length" data-testid="openai-local-window-stats" class="space-y-1.5 tabular-nums [overflow-wrap:anywhere]">
    <UsageProgressBar
      v-for="row in localOnlyStats"
      :key="row.label"
      :data-testid="`openai-local-${row.label}`"
      :label="row.label"
      :utilization="0"
      :color="row.label === '5h' ? 'indigo' : 'emerald'"
      :window-stats="row.stats"
      stats-only
    />
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import UsageProgressBar from './UsageProgressBar.vue'
import { estimateWeeklyWindowTotalCost } from '@/features/admin-accounts/presentation/usageWindowCostEstimate'
import type { WindowStats } from '@/types'
import type { RateLimitDisplayWindow } from './usageWindowDisplay'

const props = defineProps<{
  windows: RateLimitDisplayWindow[]
  fiveHour?: WindowStats | null
  sevenDay?: WindowStats | null
  formatResetTitle: (resetsAt: string | null) => string
}>()

const localStatsRows = computed(() => [
  { label: '5h', stats: props.fiveHour },
  { label: '7d', stats: props.sevenDay },
].filter((row): row is { label: string; stats: NonNullable<typeof row.stats> } => row.stats != null))

const localOnlyStats = computed(() =>
  localStatsRows.value.filter(row => !props.windows.some(window => window.label === row.label))
)

const getLocalStats = (label: string) =>
  localStatsRows.value.find(row => row.label === label)?.stats ?? null

const getEstimatedTotalCost = (window: RateLimitDisplayWindow): number | null => {
  if (window.label !== '7d') return null
  return estimateWeeklyWindowTotalCost(
    window.windowDurationMins,
    window.usedPercent,
    getLocalStats('7d'),
  )
}
</script>
