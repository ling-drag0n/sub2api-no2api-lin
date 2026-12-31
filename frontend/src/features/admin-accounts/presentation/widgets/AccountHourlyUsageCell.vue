<template>
  <div
    v-if="stats && (performance || stats.total_requests > 0)"
    class="text-left text-xs tabular-nums"
    :class="expanded ? 'w-full whitespace-normal sm:min-w-[300px]' : 'inline-flex items-center gap-1'"
  >
    <HelpTooltip trigger="click" width-class="w-80" class="!ml-0 min-w-0" :class="{ 'w-full': expanded }">
      <template #trigger="{ close: closeSamples }">
        <div class="w-full">
          <div
            v-for="(line, index) in visibleMetrics"
            :key="line.key"
            :data-metric="line.key"
            class="flex justify-between"
            :class="expanded ? 'py-0.5 max-sm:flex-col max-sm:items-end sm:gap-3' : 'min-w-24 items-center gap-3'"
          >
            <span class="inline-flex items-center text-gray-500 dark:text-gray-400 max-sm:flex-wrap max-sm:justify-end">
              {{ line.label }}
              <HelpTooltip v-if="expanded && line.hint" :content="line.hint" trigger="click" width-class="w-80">
                <template #trigger>
                  <button
                    type="button"
                    class="rounded px-1 text-gray-400 hover:text-primary-600"
                    :aria-label="line.label"
                    @click="closeSamples"
                  >ⓘ</button>
                </template>
              </HelpTooltip>
            </span>
            <button
              type="button"
              :data-testid="index === 0 ? 'performance-samples' : undefined"
              class="rounded text-right font-mono tabular-nums hover:underline focus-visible:ring-2 focus-visible:ring-primary-500 sm:whitespace-nowrap"
              :title="t('admin.accounts.hourlyUsage.samples')"
            >
              <template v-for="(part, i) in line.parts" :key="i">
                <span v-if="i" :class="muted"> / </span><span :class="part.color">{{ part.text }}</span>
              </template>
            </button>
          </div>
          <span v-if="expanded && capturedAt" class="text-gray-500 dark:text-gray-400" :title="performance?.captured_at">
            {{ t('admin.accounts.hourlyUsage.capturedAt') }} {{ capturedAt }}
          </span>
          <span v-if="performance?.stale" class="ml-1 text-amber-700 dark:text-amber-300">{{ t('admin.accounts.hourlyUsage.stale') }}</span>
        </div>
      </template>

      <div class="space-y-2 text-left tabular-nums">
        <div class="flex flex-wrap items-center justify-between gap-x-2 pr-5">
          <strong>{{ t('admin.accounts.hourlyUsage.samples') }} · {{ windowLabel }}</strong>
          <span v-if="capturedAt" class="text-gray-300">{{ t('admin.accounts.hourlyUsage.capturedAt') }} {{ capturedAt }}</span>
        </div>
        <dl class="space-y-1 border-y border-white/15 py-2">
          <div v-for="item in details" :key="item.label" class="flex flex-wrap justify-between gap-x-2">
            <dt class="text-gray-300">{{ item.label }}</dt>
            <dd class="ml-auto font-medium">{{ item.value }}</dd>
          </div>
        </dl>
        <p v-if="schedulerDelta" class="text-teal-200">{{ t('admin.accounts.hourlyUsage.schedulerDelta', { delta: schedulerDelta }) }}</p>
        <details class="text-gray-300">
          <summary class="cursor-pointer text-white">{{ t('admin.accounts.hourlyUsage.definitions') }}</summary>
          <ul class="mt-1 space-y-1">
            <li v-for="hint in hints" :key="hint">{{ hint }}</li>
          </ul>
        </details>
      </div>
    </HelpTooltip>
    <div class="flex items-center justify-between" :class="{ 'mt-1': expanded }">
      <RouterLink
        v-if="expanded && canConfigure"
        to="/admin/account-inspection#account-performance"
        class="text-primary-600 hover:underline dark:text-primary-400"
        data-testid="performance-configure"
        @click.stop
      >{{ t('admin.accounts.hourlyUsage.configure') }}</RouterLink>
      <button
        type="button"
        class="ml-auto flex min-h-6 items-center justify-center gap-1 rounded px-1 text-gray-500 hover:text-primary-700 focus-visible:ring-2 focus-visible:ring-primary-500 dark:text-gray-400 dark:hover:text-primary-300"
        :aria-expanded="!collapsed"
        :aria-label="toggleLabel"
        :title="toggleLabel"
        @click.stop="collapsed = !collapsed"
      >
        <span v-if="expanded">{{ t('admin.accounts.hourlyUsage.fold') }}</span>
        <Icon :name="collapsed ? 'chevronDown' : 'chevronUp'" size="xs" aria-hidden="true" />
      </button>
    </div>
  </div>
  <span v-else class="text-xs text-gray-400 dark:text-gray-500">-</span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import HelpTooltip from '@/common/widgets/feedback/HelpTooltip.vue'
import Icon from '@/common/widgets/icons/Icon.vue'
import { firstTokenSeverity, LATENCY_TEXT_CLASSES as colors } from '@/core/utils/latencyHealth'
import type { AccountHourlyUsageStats, AccountPerformanceQualityStats } from '@/types'

const props = defineProps<{
  stats?: AccountHourlyUsageStats | null
  upstreamErrorThreshold?: number | null
  canConfigure?: boolean
}>()

const { t } = useI18n()
const collapsed = defineModel<boolean>('collapsed', { default: false })
const toggleLabel = computed(() => collapsed.value
  ? t('admin.accounts.hourlyUsage.expand')
  : t('admin.accounts.hourlyUsage.collapse'))

const performance = computed(() => props.stats?.performance ?? null)
const windowLabel = computed(() => t('admin.accounts.hourlyUsage.window', { minutes: performance.value?.window_minutes || 60 }))
const expanded = computed(() => !!performance.value && !collapsed.value)
const muted = 'text-gray-500 dark:text-gray-400'
const noSample = computed(() => t('admin.accounts.hourlyUsage.noSample'))
const finite = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value)
const sampleCount = (n: unknown): number => finite(n) && Number.isSafeInteger(n) && n > 0 ? n : 0
const measured = (n: unknown, count: unknown, max = Infinity) =>
  sampleCount(count) && finite(n) && n >= 0 && n <= max ? n : null
function ratio(n?: number, total?: number, scale = 1) {
  const count = sampleCount(total)
  return count && finite(n) && Number.isSafeInteger(n) && n >= 0 && n <= count ? scale * n / count : null
}
const formatPercentagePoints = (n: number | null) => n == null ? noSample.value : n.toFixed(1) + '%'
const formatPercent = (rate: number | null) => formatPercentagePoints(rate == null ? null : rate * 100)
const seconds = (ms: number) => (ms / 1000).toFixed(2) + 's'
const ttftColor = (ms: number) => colors[firstTokenSeverity(ms)]
const cacheColor = (rate: number) => rate >= 0.8 ? colors.good : rate >= 0.5 ? colors.warn : rate >= 0.2 ? colors.slow : colors.critical
const tpsColor = (speed: number) => speed >= 20 ? colors.good : speed >= 10 ? colors.warn : colors.critical

const schedulerDelta = computed(() => {
  const value = performance.value?.scheduler_delta
  if (!finite(value) || value === 0) return null
  return (value > 0 ? '+' : '') + (Math.abs(value) < 0.01 ? value.toPrecision(2) : value.toFixed(2))
})

const tpsAverage = computed(() => measured(performance.value?.avg_tps, performance.value?.tps_samples))
const ttftAverage = computed(() => performance.value
  ? measured(performance.value.avg_ttft_ms, performance.value.ttft_samples)
  : measured(props.stats?.avg_first_token_ms, props.stats?.total_requests))
const ttftP25 = computed(() => measured(performance.value?.p25_ttft_ms, performance.value?.ttft_samples))
const cacheAverage = computed(() => measured(performance.value?.avg_cache_hit_rate, performance.value?.cache_samples, 1))
const cacheP95 = computed(() => measured(performance.value?.p95_cache_hit_rate, performance.value?.cache_samples, 1))
const tokenCacheRate = computed(() => measured(props.stats?.cache_hit_rate, props.stats?.total_requests, 1))
const successRate = computed(() => measured(props.stats?.success_rate, props.stats?.total_requests, 1))
const qualityRate = (item?: AccountPerformanceQualityStats | null) => ratio(item?.wrong, item?.total)
const qualityRates = computed(() =>
  [performance.value?.quality_30m, performance.value?.quality_60m, performance.value?.quality_180m].map(qualityRate)
)
const windowQualityTitle = computed(() => t('admin.accounts.hourlyUsage.windowQuality', {
  rate: formatPercent(qualityRate(performance.value?.quality_window)),
  count: sampleCount(performance.value?.quality_window?.total),
}))
const httpErrorPercent = computed(() => {
  const transport = performance.value?.transport
  // 先乘 100 再除，避免 29 / 100 * 100 落到 29% 告警线下方。
  return ratio(transport?.http_errors, transport?.http_responses, 100)
})
const wsDisconnectRate = computed(() => {
  const transport = performance.value?.transport
  return ratio(transport?.ws_disconnects, transport?.ws_turns)
})
const tpsSamples = computed(() => sampleCount(performance.value?.tps_samples))
const ttftSamples = computed(() => sampleCount(performance.value?.ttft_samples))
const cacheSamples = computed(() => sampleCount(performance.value?.cache_samples))
const qualitySampleSummary = computed(() => {
  const items = [
    ['30m', performance.value?.quality_30m],
    ['60m', performance.value?.quality_60m],
    ['180m', performance.value?.quality_180m],
  ] as const
  return items.map(([window, item]) => `${window}: ${item && sampleCount(item.total) > 0 ? `${sampleCount(item.wrong)}/${sampleCount(item.total)}` : t('admin.accounts.hourlyUsage.noSample')}`).join(' · ')
})
const successRateTitle = computed(() => t('admin.accounts.hourlyUsage.successHint', { count: sampleCount(props.stats?.total_requests) }))
const ttftTitle = computed(() => performance.value
  ? t('admin.accounts.hourlyUsage.ttftHint', { count: ttftSamples.value })
  : t('admin.accounts.hourlyUsage.legacyTtftHint'))
const tpsTitle = computed(() => t('admin.accounts.hourlyUsage.tpsHint', { count: tpsSamples.value }))
const cacheTitle = computed(() => t('admin.accounts.hourlyUsage.cacheHint', { count: cacheSamples.value }))
const tokenCacheTitle = computed(() => t('admin.accounts.hourlyUsage.tokenCacheHint', { count: sampleCount(props.stats?.successful_requests) }))
const qualityTitle = computed(() => t('admin.accounts.hourlyUsage.qualityHint', {
  windows: t('admin.accounts.hourlyUsage.qualityWindows'),
  samples: qualitySampleSummary.value,
}))
const httpTitle = computed(() => t('admin.accounts.hourlyUsage.httpHint', {
  scope: t('admin.accounts.hourlyUsage.httpScope'),
  count: sampleCount(performance.value?.transport?.http_responses),
}))
const wsTitle = computed(() => t('admin.accounts.hourlyUsage.wsHint', {
  scope: t('admin.accounts.hourlyUsage.wsScope'),
  count: sampleCount(performance.value?.transport?.ws_turns),
}))
const capturedAt = computed(() => {
  const raw = performance.value?.captured_at
  if (!raw) return ''
  const date = new Date(raw)
  return Number.isNaN(date.getTime()) ? '' : date.toLocaleTimeString()
})

interface MetricPart { text: string; color: string }
interface MetricLine { key: string; label: string; parts: MetricPart[]; hint?: string }
const part = (text: string, color = muted): MetricPart => ({ text, color })
const single = (key: string, label: string, value: MetricPart, hint?: string): MetricLine =>
  ({ key, label, parts: [value], hint })

// 两个数各自按原始值着色，单侧缺样本时保留另一侧和分隔符。
function pair(avg: number | null, percentile: number | null, format: (n: number) => string, color: (n: number) => string) {
  if (avg == null && percentile == null) return [part(noSample.value)]
  return [avg, percentile].map(n => n == null ? part('—') : part(format(n), color(n)))
}

const tps = computed(() => {
  const speed = tpsAverage.value
  return single('tps', t('admin.accounts.hourlyUsage.tps'),
    speed == null ? part(noSample.value) : part(speed.toFixed(1) + ' t/s', tpsColor(speed)))
})
const quality = computed(() => {
  const rates = qualityRates.value
  const observed = rates.filter(rate => rate != null)
  const color = observed.length === 0 ? muted : Math.max(...observed) > 0 ? colors.critical : colors.good
  const text = rates.map(rate => rate == null ? '—' : Number((rate * 100).toFixed(1)) + '%').join(' / ')
  return single('degradation', t('admin.accounts.hourlyUsage.degradation'), part(text, color), qualityTitle.value)
})
const upstream = computed(() => {
  const percent = httpErrorPercent.value
  const limit = props.upstreamErrorThreshold
  let color = muted
  if (percent != null && limit !== undefined) {
    color = limit != null && percent >= limit ? colors.critical
      : limit != null && percent >= limit * 0.8 ? 'text-yellow-600 dark:text-yellow-400'
        : 'text-green-600 dark:text-green-400'
  }
  const text = percent == null ? noSample.value : formatPercentagePoints(percent) + ' · ' + t('admin.accounts.hourlyUsage.localSample')
  return single('upstream', t('admin.accounts.hourlyUsage.upstreamHttp'), part(text, color), httpTitle.value)
})

// 旧接口只提供按 Token 加权的命中率，不能将它标为请求平均值。
const legacyMetrics = computed(() => {
  const ms = ttftAverage.value
  const rate = successRate.value
  const tokenRate = tokenCacheRate.value
  const latency = ms == null ? part('-') : part(ms < 1000 ? Math.round(ms) + 'ms' : seconds(ms), ttftColor(ms))
  return [
    single('ttft', t('admin.accounts.hourlyUsage.ttft'), latency),
    single('success', t('admin.accounts.hourlyUsage.successRate'), part(formatPercent(rate),
      rate == null ? muted : rate >= 0.99 ? colors.good : rate >= 0.95 ? colors.warn : colors.critical)),
    single('tokenCache', t('admin.accounts.hourlyUsage.tokenCache'), part(formatPercent(tokenRate),
      tokenRate == null ? muted : cacheColor(tokenRate))),
  ]
})

const visibleMetrics = computed<MetricLine[]>(() => {
  if (!performance.value) {
    const rows = legacyMetrics.value
    return collapsed.value ? [tokenCacheRate.value == null ? rows[0] : rows[2]] : rows
  }
  const avg = cacheAverage.value
  const ms = ttftAverage.value
  if (collapsed.value) {
    if (avg != null) return [single('cache', t('admin.accounts.hourlyUsage.cache'), part(formatPercent(avg), cacheColor(avg)))]
    if (ms != null) return [single('ttft', t('admin.accounts.hourlyUsage.ttft'), part(seconds(ms), ttftColor(ms)))]
    if (tpsAverage.value != null) return [tps.value]
    if (httpErrorPercent.value != null) return [upstream.value]
    if (qualityRates.value.some(n => n != null)) return [quality.value]
    return [single('cache', t('admin.accounts.hourlyUsage.cache'), part(noSample.value))]
  }
  return [
    tps.value,
    quality.value,
    { key: 'ttft', label: t('admin.accounts.hourlyUsage.ttftPair'), hint: ttftTitle.value,
      parts: pair(ms, ttftP25.value, seconds, ttftColor) },
    { key: 'cache', label: t('admin.accounts.hourlyUsage.cachePair'), hint: cacheTitle.value,
      parts: pair(avg, cacheP95.value, formatPercent, cacheColor) },
    upstream.value,
  ]
})

const details = computed(() => {
  const rows = [
    { label: t('admin.accounts.hourlyUsage.successRate'), value: formatPercent(successRate.value) },
    { label: t('admin.accounts.hourlyUsage.tokenCache'), value: formatPercent(tokenCacheRate.value) },
    { label: t('admin.accounts.hourlyUsage.error4xx') + ' / ' + t('admin.accounts.hourlyUsage.error5xx'), value: `${props.stats?.error_4xx ?? '-'} / ${props.stats?.error_5xx ?? '-'}` },
  ]
  if (!performance.value) return rows
  return [
    { label: t('admin.accounts.hourlyUsage.ttft') + ' P25', value: ttftP25.value == null ? '—' : seconds(ttftP25.value) },
    { label: t('admin.accounts.hourlyUsage.cache') + ' P95', value: formatPercent(cacheP95.value) },
    ...rows,
    { label: t('admin.accounts.hourlyUsage.upstreamHttp'), value: formatPercentagePoints(httpErrorPercent.value) },
    { label: t('admin.accounts.hourlyUsage.wsDisconnect'), value: formatPercent(wsDisconnectRate.value) },
    { label: t('admin.accounts.hourlyUsage.quality') + ' · ' + t('admin.accounts.hourlyUsage.qualityWindows'),
      value: qualityRates.value.map(rate => rate == null ? '–' : formatPercent(rate)).join(' / ') },
  ]
})
const hints = computed(() => performance.value
  ? [ttftTitle.value, tpsTitle.value, cacheTitle.value, tokenCacheTitle.value, qualityTitle.value,
    windowQualityTitle.value, httpTitle.value, wsTitle.value, successRateTitle.value]
  : [ttftTitle.value, tokenCacheTitle.value, successRateTitle.value])
</script>
