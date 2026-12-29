import { computed, ref, type Ref } from 'vue'
import { getLast24HourRange, getTodayRange, parseRangeBoundary } from '@/core/utils/dateRange'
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
  const relativePreset = ref<'today' | 'last24Hours' | null>('today')
  const rolling24Hours = computed(() => relativePreset.value === 'last24Hours')

  // 一轮查询共用同一个窗口，翻页、排序和导出不推进时间。
  function refreshDateRange() {
    if (!relativePreset.value) return false
    const { start, end } = rolling24Hours.value ? getLast24HourRange() : getTodayRange()
    if (start === startDate.value && end === endDate.value) return false
    filters.value.start_date = start
    filters.value.end_date = end
    return true
  }

  function setDateRange(range?: UsageDateRange) {
    // 链接和自定义范围显式传入 null，只有初始加载和重置使用默认值。
    const preset = range ? range.preset : 'today'
    relativePreset.value = preset === 'today' || preset === 'last24Hours' ? preset : null
    if (range && !relativePreset.value) {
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
