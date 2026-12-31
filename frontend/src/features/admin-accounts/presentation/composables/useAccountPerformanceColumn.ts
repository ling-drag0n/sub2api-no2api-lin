import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getMetricThresholds } from '@/features/admin-ops/data/datasources/opsSettingsQueries'
import type { Account } from '@/types'

export function useAccountPerformanceColumn(
  getAccounts: () => Account[],
  isVisible: () => boolean,
  isAdmin: () => boolean
) {
  const { t } = useI18n()
  const canConfigure = computed(isAdmin)
  const visible = computed(isVisible)
  const label = computed(() => {
    const minutes = getAccounts().find(row => row.hourly_usage?.performance?.window_minutes)?.hourly_usage?.performance?.window_minutes
    return t('admin.accounts.hourlyUsage.column', { minutes: minutes || 60 })
  })

  // 运维阈值只控制错误率颜色。隐藏列时不请求，也不接受先前请求的迟到结果。
  const upstreamErrorThreshold = ref<number | null>()
  watch(() => canConfigure.value && visible.value, async (enabled, _, onCleanup) => {
    if (!enabled || upstreamErrorThreshold.value !== undefined) return
    let active = true
    onCleanup(() => { active = false })
    try {
      const { upstream_error_rate_percent_max: bound } = await getMetricThresholds()
      if (active && (bound === null || (typeof bound === 'number' && bound >= 0 && bound <= 100))) {
        upstreamErrorThreshold.value = bound
      }
    } catch {
      // 运维接口不可用时仍显示观测值，保持中性色。
    }
  }, { immediate: true })

  // 只保留当前页和整列状态不一致的账号，虚拟滚动重建单元格时仍能恢复。
  const collapsed = ref(false)
  const overrides = reactive(new Map<number, boolean>())
  const isCollapsed = (id: number) => overrides.get(id) ?? collapsed.value
  function toggleAll() {
    collapsed.value = !collapsed.value
    overrides.clear()
  }
  function setCollapsed(id: number, value: boolean) {
    if (value === collapsed.value) overrides.delete(id)
    else overrides.set(id, value)
  }
  watch(getAccounts, accounts => {
    if (!overrides.size) return
    const current = new Set(accounts.map(row => row.id))
    for (const id of overrides.keys()) {
      if (!current.has(id)) overrides.delete(id)
    }
  })

  return { label, visible, canConfigure, upstreamErrorThreshold, collapsed, isCollapsed, toggleAll, setCollapsed }
}
