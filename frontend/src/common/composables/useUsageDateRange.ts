import { computed, ref, type Ref } from 'vue'
import { getLast24HourRange, parseRangeBoundary } from '@/core/utils/dateRange'
import type { UsageQueryParams } from '@/types'

export interface UsageDateRange {
  startDate: string
  endDate: string
  preset: string | null
}

export function useUsageDateRange(filters: Ref<UsageQueryParams>) {
  const startDate = computed(() => filters.value.start_date ?? '')
  const endDate = computed(() => filters.value.end_date ?? '')
  const granularity = ref<'day' | 'hour'>('hour')
  const rolling24Hours = ref(true)

  // 一轮查询共用同一个窗口，翻页、排序和导出不推进时间。
  function refreshDateRange() {
    if (!rolling24Hours.value) return false
    const { start, end } = getLast24HourRange()
    if (start === startDate.value && end === endDate.value) return false
    filters.value.start_date = start
    filters.value.end_date = end
    return true
  }

  function setDateRange(range?: UsageDateRange) {
    // 路由传入的精确时间也可能恰好相隔 24 小时，只有默认值和显式预设才滚动。
    rolling24Hours.value = !range || range.preset === 'last24Hours'
    if (range && !rolling24Hours.value) {
      filters.value.start_date = range.startDate
      filters.value.end_date = range.endDate
    } else {
      refreshDateRange()
    }
    const duration = parseRangeBoundary(endDate.value).getTime() - parseRangeBoundary(startDate.value).getTime()
    granularity.value = duration <= 86_400_000 ? 'hour' : 'day'
  }

  refreshDateRange()
  return { startDate, endDate, rolling24Hours, granularity, setDateRange, refreshDateRange }
}
