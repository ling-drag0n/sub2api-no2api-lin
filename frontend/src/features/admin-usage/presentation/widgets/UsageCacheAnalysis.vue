<template>
  <div v-if="loading" class="flex min-h-64 items-center justify-center" role="status">
    <LoadingSpinner />
  </div>
  <div v-else-if="failed" role="alert" class="flex min-h-64 items-center justify-center gap-3 text-sm">
    {{ t('usage.analysis.error') }}
    <button type="button" class="btn btn-secondary" @click="reload">{{ t('common.retry') }}</button>
  </div>
  <div v-else-if="!period" class="py-20 text-center text-sm text-gray-500 dark:text-dark-400">
    {{ t('usage.analysis.empty') }}
  </div>
  <div v-else class="overflow-hidden rounded-b-2xl tabular-nums">
    <dl class="grid grid-cols-2 gap-y-5 py-5 xl:grid-cols-4">
      <div
        v-for="(metric, i) in metrics"
        :key="metric.label"
        class="px-4 even:border-l dark:border-dark-700 sm:px-6 xl:[&:not(:first-child)]:border-l"
      >
        <dt class="flex items-center text-xs text-gray-500 dark:text-dark-400 sm:text-sm">
          {{ metric.label }}
          <HelpTooltip v-if="metric.hint" :content="metric.hint" />
        </dt>
        <dd
          class="mt-1 break-words text-base font-bold sm:text-xl xl:text-2xl"
          :class="i === 0 ? 'text-primary-700 dark:text-primary-400' : 'text-gray-900 dark:text-white'"
        >{{ metric.value }}</dd>
      </div>
    </dl>

    <dl v-if="summary.totals.eligible" class="mx-4 mb-5 grid gap-x-7 gap-y-3 sm:mx-5 md:grid-cols-3">
      <div v-for="item in coverage" :key="item.label" class="min-w-0">
        <dt class="flex items-center gap-1 text-xs text-gray-600 dark:text-dark-300">
          {{ item.label }}<HelpTooltip :content="item.hint" />
          <span class="ml-auto">{{ item.count.toLocaleString() }} / {{ summary.totals.eligible.toLocaleString() }}</span>
        </dt>
        <dd class="mt-1 flex items-center gap-3 text-sm font-semibold">
          <div class="h-1.5 flex-1 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
            <div class="h-full rounded-full bg-primary-500" :style="{ width: item.rate + '%' }" />
          </div>
          {{ formatCacheRate(item.rate) }}
        </dd>
      </div>
    </dl>
    <p v-if="summary.totals.historical" class="mx-4 mb-4 text-xs text-gray-500 dark:text-dark-400 sm:mx-5">
      {{ historicalLabel(summary.totals) }} · {{ t('usage.analysis.historyScope') }}
    </p>

    <section class="mx-4 border-t border-gray-100 py-6 dark:border-dark-700 sm:mx-5">
      <div class="mb-5 flex flex-wrap items-center justify-between gap-3">
        <h3 class="font-semibold">
          {{ t('usage.analysis.trend') }}
          <span class="ml-2 text-xs font-normal text-gray-500 dark:text-dark-400">
            {{ granularity === 'hour' ? t('admin.dashboard.hour') : t('admin.dashboard.day') }}
          </span>
        </h3>
        <div class="flex flex-wrap gap-x-5 gap-y-2 text-xs text-gray-600 dark:text-dark-300">
          <span v-for="(item, i) in series" :key="item.label" class="inline-flex items-center gap-2">
            <i class="w-5 border-t-2" :class="{ 'border-dashed': i === 0 }" :style="{ borderColor: item.color }" />
            {{ item.label }}
          </span>
        </div>
      </div>
      <div class="grid gap-5 xl:grid-cols-[minmax(0,1fr)_16rem]">
        <div class="relative h-64 min-w-0">
          <Line ref="trend" :data="chartData" :options="chartOptions" :plugins="[cursor]" :aria-label="t('usage.analysis.trend')" />
        </div>
        <div class="rounded-xl border border-gray-100 bg-gray-50 p-4 dark:border-dark-700 dark:bg-dark-800">
          <div class="mb-4 flex items-center justify-between gap-2">
            <span class="text-sm font-semibold">{{ periodLabel }}</span>
            <div class="flex gap-1.5">
              <button
                type="button" class="interval-button" :disabled="selected === 0"
                :aria-label="t('usage.analysis.previous')" @click="selected--"
              ><Icon name="chevronLeft" size="xs" /></button>
              <button
                type="button" class="interval-button" :disabled="selected === summary.periods.length - 1"
                :aria-label="t('usage.analysis.next')" @click="selected++"
              ><Icon name="chevronRight" size="xs" /></button>
            </div>
          </div>
          <dl class="space-y-2.5 text-sm">
            <div v-for="(item, i) in series" :key="item.label" class="flex justify-between gap-2">
              <dt class="inline-flex items-center gap-2 text-gray-600 dark:text-dark-300">
                <i class="h-2 w-2 rounded-full" :style="{ backgroundColor: item.color }" />{{ item.label }}
              </dt>
              <dd class="font-semibold">{{ formatCacheRate(period.rates[i]) }}</dd>
            </div>
          </dl>
          <dl class="mt-4 space-y-3 border-t pt-4 text-xs dark:border-dark-700">
            <div class="flex justify-between gap-2">
              <dt class="text-gray-500 dark:text-dark-400">{{ t('usage.analysis.periodRequests') }}</dt>
              <dd class="font-medium">{{ period.requests.toLocaleString() }}</dd>
            </div>
            <div v-if="period.coverage !== null" class="flex justify-between gap-2">
              <dt class="text-gray-500 dark:text-dark-400">{{ t('usage.analysis.coverageLabel') }}</dt>
              <dd class="font-medium">{{ formatCacheRate(period.coverage) }}</dd>
            </div>
            <div v-if="period.siwcRequests" class="flex justify-between gap-2">
              <dt class="text-gray-500 dark:text-dark-400">{{ t('usage.analysis.longInputs') }}</dt>
              <dd class="font-medium">{{ period.siwcLong.toLocaleString() }} / {{ period.siwcRequests.toLocaleString() }}</dd>
            </div>
          </dl>
        </div>
      </div>
    </section>
    <div class="flex flex-wrap items-center justify-between gap-3 px-4 pb-4 pt-2 sm:px-5">
      <h3 class="font-semibold">{{ t('usage.analysis.distribution') }}</h3>
      <div class="inline-flex rounded-lg bg-gray-100 p-1 text-xs dark:bg-dark-900" role="group" :aria-label="t('usage.analysis.distribution')">
        <button
          v-for="split in [false, true]" :key="String(split)" type="button" :aria-pressed="byTransport === split"
          class="rounded-md px-3 py-1.5 font-medium transition-colors"
          :class="byTransport === split
            ? 'bg-white text-primary-700 shadow-sm dark:bg-dark-700 dark:text-primary-300'
            : 'text-gray-600 hover:text-gray-900 dark:text-dark-300 dark:hover:text-white'"
          @click="byTransport = split"
        >{{ t(split ? 'usage.analysis.byTransport' : 'usage.analysis.byRoute') }}</button>
      </div>
    </div>
    <DataTable
      :columns="columns"
      :data="byTransport ? summary.transports : summary.routes"
      row-key="id"
      default-sort-key="missed"
      default-sort-order="desc"
      :sticky-actions-column="false"
    >
      <template #cell-route="{ value, row }">
        <span class="inline-flex items-center gap-2 font-medium">
          <i class="h-2 w-2 rounded-full" :style="{ backgroundColor: routeColors[value as CacheRoute] }" />
          {{ labels[value as CacheRoute] }}
        </span>
        <div v-if="byTransport" class="text-xs text-gray-500 dark:text-dark-400">
          {{ transportLabel(row.transport) || t('usage.analysis.unknownTransport') }}
        </div>
        <div v-if="row.historical" class="text-xs text-gray-500 dark:text-dark-400">{{ historicalLabel(row) }}</div>
      </template>
      <template #cell-requests="{ value, row }">
        {{ value.toLocaleString() }}
        <div v-if="row.eligible" class="text-xs text-gray-500 dark:text-dark-400">{{ reportedLabel(row) }}</div>
      </template>
      <template #cell-rate="{ value, row }">
        <span class="font-semibold text-primary-700 dark:text-primary-400">{{ formatCacheRate(value) }}</span>
        <div v-if="row.eligible" class="text-xs text-gray-500 dark:text-dark-400">{{ coverageLabel(row) }}</div>
      </template>
      <template #cell-firstTokenMean="{ value, row }">
        <template v-if="value !== null">
          {{ value.toLocaleString(undefined, { maximumFractionDigits: 1 }) }} ms
          <div class="text-xs text-gray-500 dark:text-dark-400">
            {{ t('usage.analysis.samples', { count: row.firstTokenSamples.toLocaleString() }) }}
          </div>
        </template>
        <span v-else>—</span>
      </template>
      <template #cell-identifiedRate="{ value, row }">
        {{ formatCacheRate(value) }}
        <div v-if="row.eligible" class="text-xs text-gray-500 dark:text-dark-400">
          {{ t('usage.analysis.dispatch', { rate: formatCacheRate(row.dispatchRate) }) }}
        </div>
      </template>
      <template #cell-share="{ value, row }">
        <span v-if="value !== null" class="mr-2 inline-block h-1.5 w-10 overflow-hidden rounded-full bg-gray-100 align-middle dark:bg-dark-700 2xl:w-16">
          <i class="block h-full rounded-full" :style="{ width: value + '%', backgroundColor: routeColors[row.route as CacheRoute] }" />
        </span>
        {{ formatCacheRate(value) }}
      </template>
      <template #cell-actions="{ row }">
        <span v-if="!row.requests" class="text-xs text-gray-500 dark:text-dark-400">{{ t('usage.cacheDiagnostic.missing') }}</span>
        <span v-else-if="byTransport && !row.transport" :title="t('usage.analysis.unknownTransport')">—</span>
        <button v-else type="button" class="inline-flex items-center gap-1 font-medium text-primary-600 hover:underline dark:text-primary-400" @click="showDetails(row)">
          {{ t('usage.analysis.details') }}<Icon name="chevronRight" size="xs" />
        </button>
      </template>
    </DataTable>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, useTemplateRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Chart as ChartJS, CategoryScale, LinearScale, LineElement, PointElement, type ChartOptions, type Plugin } from 'chart.js'
import { Line, type ChartComponentRef } from 'vue-chartjs'
import DataTable from '@/common/widgets/data/DataTable.vue'
import HelpTooltip from '@/common/widgets/feedback/HelpTooltip.vue'
import LoadingSpinner from '@/common/widgets/feedback/LoadingSpinner.vue'
import Icon from '@/common/widgets/icons/Icon.vue'
import { formatLocalDate, hasTimeComponent } from '@/core/utils/dateRange'
import { getCacheAnalysis, type AdminUsageQueryParams, type CacheBucket } from '../../data/datasources/adminUsageDatasource'
import type { CacheRoute, CacheTransport } from '../../data/dtos/cacheDiagnostic'
import { cacheRouteLabels, formatCacheRate, routeColors, summarizeCache } from '../cacheMetrics'
import { transportLabel } from '../cacheComparison'

ChartJS.register(CategoryScale, LinearScale, LineElement, PointElement)
const { t } = useI18n()
const props = defineProps<{ filters: AdminUsageQueryParams; granularity: 'hour' | 'day' }>()
const emit = defineEmits<{ 'select-route': [route: CacheRoute, transport?: CacheTransport] }>()
const byTransport = ref(false)
function showDetails({ route, transport }: { route: CacheRoute; transport?: CacheTransport }) {
  if (transport) emit('select-route', route, transport)
  else emit('select-route', route)
}
const loading = ref(false)
const failed = ref(false)
const buckets = shallowRef<CacheBucket[]>([])
const selected = ref(0)
let request: AbortController | undefined

const summary = computed(() => summarizeCache(buckets.value, props.granularity))
const labels = computed(() => cacheRouteLabels(t))
type CacheTotals = ReturnType<typeof summarizeCache>['totals']
const reportedLabel = ({ reported, eligible }: CacheTotals) => t('usage.analysis.reported', {
  reported: reported.toLocaleString(), eligible: eligible.toLocaleString(),
})
const coverageLabel = ({ coverage }: CacheTotals) => t('usage.analysis.coverage', { rate: formatCacheRate(coverage) })
const historicalLabel = ({ historical }: CacheTotals) => t('usage.analysis.historical', { count: historical.toLocaleString() })
const formatTokens = (value: number, row: CacheTotals) => row.requests ? value.toLocaleString() : '—'
const metrics = computed(() => {
  const { totals } = summary.value
  return [
    { label: t('usage.analysis.hitRate'), value: formatCacheRate(totals.rate), hint: t('usage.analysis.definition') },
    { label: t('usage.analysis.missed'), value: formatTokens(totals.missed, totals), hint: t('usage.analysis.missedHint') },
    { label: t('usage.cacheReadTokens'), value: formatTokens(totals.read, totals) },
    { label: t('usage.analysis.total'), value: formatTokens(totals.input, totals) },
  ]
})
const coverage = computed(() => {
  const { totals } = summary.value
  return [
    { label: t('usage.analysis.coverageLabel'), hint: t('usage.analysis.reportHint'), count: totals.reported, rate: totals.coverage },
    { label: t('usage.analysis.dispatchRate'), hint: t('usage.analysis.dispatchHint'), count: totals.dispatched, rate: totals.dispatchRate },
    { label: t('usage.analysis.identifiedRate'), hint: t('usage.analysis.identifiedHint'), count: totals.identified, rate: totals.identifiedRate },
  ]
})
const columns = computed(() => [
  { key: 'route', label: t('usage.analysis.route') },
  { key: 'requests', label: t('usage.analysis.periodRequests'), sortable: true, class: 'text-right' },
  { key: 'input', label: t('usage.analysis.total'), sortable: true, class: 'text-right', formatter: formatTokens },
  { key: 'rate', label: t('usage.analysis.rate'), sortable: true, class: 'text-right' },
  { key: 'firstTokenMean', label: t('usage.analysis.avgFirstToken'), sortable: true, class: 'text-right' },
  { key: 'identifiedRate', label: t('usage.analysis.identifiedRate'), sortable: true, class: 'text-right' },
  { key: 'missed', label: t('usage.analysis.missed'), sortable: true, class: 'text-right font-semibold', formatter: formatTokens },
  { key: 'share', label: t('usage.analysis.share'), class: 'text-right' },
  { key: 'actions', label: t('common.actions'), class: 'text-right' },
])

const series = computed(() => [
  { label: t('usage.analysis.overall'), color: '#64748b' },
  ...summary.value.routes.map(({ route }) => ({ label: labels.value[route], color: routeColors[route] })),
])
const period = computed(() => summary.value.periods[selected.value])
const clock = (time: number) => new Date(time).toTimeString().slice(0, 5)
const periodLabel = computed(() => {
  const { time, end } = period.value
  const day = formatLocalDate(new Date(time))
  if (props.granularity === 'day') return day
  const { start_date, end_date } = props.filters
  const from = start_date && hasTimeComponent(start_date) ? Math.max(time, Date.parse(start_date)) : time
  const to = end_date && hasTimeComponent(end_date) ? Math.min(end, Date.parse(end_date)) : end
  return `${day.slice(5)}  ${clock(from)} – ${clock(to)}`
})
const chartLabels = computed(() => {
  const { periods } = summary.value
  const dates = periods.map(({ time }) => formatLocalDate(new Date(time)))
  if (props.granularity === 'day') return dates
  const spansDays = dates[0] !== dates[dates.length - 1]
  return periods.map(({ time }, i) => spansDays ? `${dates[i].slice(5)} ${clock(time)}` : clock(time))
})
const chartData = computed(() => ({
  labels: chartLabels.value,
  datasets: series.value.map(({ label, color }, i) => ({
    label,
    data: summary.value.periods.map(p => p.rates[i]),
    borderColor: color,
    backgroundColor: color,
    borderWidth: 2,
    borderDash: i === 0 ? [5, 4] : [],
    pointRadius: 2,
    pointHoverRadius: 4,
  })),
}))
// 移动光标时只重绘标线，不重建所有数据集。
const trend = useTemplateRef<ChartComponentRef<'line'>>('trend')
const cursor: Plugin<'line'> = {
  id: 'cache-period',
  beforeDatasetsDraw({ ctx, scales, chartArea }) {
    const x = scales.x.getPixelForValue(selected.value)
    ctx.save()
    ctx.strokeStyle = '#94a3b8'
    ctx.setLineDash([4, 4])
    ctx.beginPath()
    ctx.moveTo(x, chartArea.top)
    ctx.lineTo(x, chartArea.bottom)
    ctx.stroke()
    ctx.restore()
  },
}
watch(selected, () => trend.value?.chart?.draw())
const selectPeriod: NonNullable<ChartOptions<'line'>['onHover']> = (event, _, chart) => {
  if (event.x == null) return
  const index = chart.scales.x.getValueForPixel(event.x)
  if (index != null && summary.value.periods[index]) selected.value = index
}
const chartOptions: ChartOptions<'line'> = {
  responsive: true,
  maintainAspectRatio: false,
  animation: false,
  interaction: { mode: 'index', intersect: false },
  onHover: selectPeriod,
  onClick: selectPeriod,
  plugins: { legend: { display: false }, tooltip: { enabled: false } },
  scales: {
    y: {
      min: 0, max: 100,
      ticks: { stepSize: 25, callback: value => value + '%', color: '#8490a2' },
      grid: { color: 'rgba(148,163,184,.2)' },
      border: { display: false, dash: [4, 4] },
    },
    x: { ticks: { maxRotation: 0, color: '#8490a2' }, grid: { display: false }, border: { display: false } },
  },
}

async function reload() {
  request?.abort()
  request = new AbortController()
  const { signal } = request
  loading.value = true
  failed.value = false
  try {
    const data = await getCacheAnalysis({ ...props.filters, granularity: props.granularity }, signal)
    if (signal.aborted) return
    buckets.value = data
    selected.value = Math.max(0, summary.value.periods.length - 1)
  } catch {
    if (!signal.aborted) failed.value = true
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

watch(() => [props.filters, props.granularity], reload, { deep: true, immediate: true })
onBeforeUnmount(() => request?.abort())
defineExpose({ reload })
</script>

<style scoped>
.interval-button {
  @apply inline-flex h-7 w-7 items-center justify-center rounded-md border border-gray-200 bg-white text-gray-600 hover:text-primary-600 disabled:cursor-default disabled:opacity-40 dark:border-dark-600 dark:bg-dark-900 dark:text-dark-300;
}
</style>
