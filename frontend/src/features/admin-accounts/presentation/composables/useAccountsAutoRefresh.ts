import { computed, ref, shallowRef, toRaw, type Ref } from 'vue'
import { useIntervalFn } from '@vueuse/core'
import * as accountQueries from '@/features/admin-accounts/data/datasources/adminAccountQueries'
import { accountUsageRouteKey, buildAccountUsageRefreshKey, buildGrokUsageRefreshKey } from '@/core/utils/accountUsageRefresh'
import type { Account, CPACapacityStatus } from '@/types'

export const AUTO_REFRESH_STORAGE_KEY = 'account-auto-refresh'
export const AUTO_REFRESH_INTERVALS = [5, 10, 15, 30] as const
export type AutoRefreshIntervalSeconds = (typeof AUTO_REFRESH_INTERVALS)[number]
const AUTO_REFRESH_SILENT_WINDOW_MS = 15000

export function isSameCPACapacity(
  current: CPACapacityStatus | null | undefined,
  next: CPACapacityStatus | null | undefined
): boolean {
  if (current === next) return true
  if (!current || !next) return false
  return (
    current.state === next.state &&
    current.total_credentials === next.total_credentials &&
    current.enabled_credentials === next.enabled_credentials &&
    current.abnormal_credentials === next.abnormal_credentials &&
    current.available_credentials === next.available_credentials &&
    current.capacity_credentials === next.capacity_credentials &&
    current.effective_concurrency === next.effective_concurrency &&
    current.concurrency_per_credential === next.concurrency_per_credential &&
    current.exclude_abnormal_credentials === next.exclude_abnormal_credentials &&
    current.fetched_at === next.fetched_at
  )
}

export function shouldReplaceAutoRefreshRow(current: Account, next: Account): boolean {
  return (
    current.updated_at !== next.updated_at ||
    current.current_concurrency !== next.current_concurrency ||
    current.session_id_growth_per_minute !== next.session_id_growth_per_minute ||
    current.current_window_cost !== next.current_window_cost ||
    current.active_sessions !== next.active_sessions ||
    !isSameCPACapacity(current.cpa_capacity, next.cpa_capacity) ||
    current.hourly_usage?.total_requests !== next.hourly_usage?.total_requests ||
    current.hourly_usage?.avg_first_token_ms !== next.hourly_usage?.avg_first_token_ms ||
    current.hourly_usage?.success_rate !== next.hourly_usage?.success_rate ||
    current.hourly_usage?.error_4xx !== next.hourly_usage?.error_4xx ||
    current.hourly_usage?.error_5xx !== next.hourly_usage?.error_5xx ||
    current.schedulable !== next.schedulable ||
    current.status !== next.status ||
    current.rate_limit_reset_at !== next.rate_limit_reset_at ||
    current.rate_limit_ignored !== next.rate_limit_ignored ||
    JSON.stringify(current.ignored_model_rate_limits) !== JSON.stringify(next.ignored_model_rate_limits) ||
    current.overload_until !== next.overload_until ||
    current.temp_unschedulable_until !== next.temp_unschedulable_until ||
    current.temp_unschedulable_ignored !== next.temp_unschedulable_ignored ||
    current.quota_pause?.until !== next.quota_pause?.until ||
    current.quota_pause?.windows.join(',') !== next.quota_pause?.windows.join(',') ||
    current.stream_degraded !== next.stream_degraded ||
    current.stream_degradation_level !== next.stream_degradation_level ||
    current.stream_next_probe_at !== next.stream_next_probe_at ||
    accountUsageRouteKey(current) !== accountUsageRouteKey(next) ||
    buildAccountUsageRefreshKey(current) !== buildAccountUsageRefreshKey(next) ||
    buildGrokUsageRefreshKey(current) !== buildGrokUsageRefreshKey(next)
  )
}

export interface UseAccountsAutoRefreshOptions {
  accounts: Ref<Account[]>
  pagination: { page: number; page_size: number; total: number; pages: number }
  params: accountQueries.AccountListFilters
  isLoading: () => boolean
  isAnyModalOpen: () => boolean
  isMenuOrPopoverOpen: () => boolean
  syncAccountListDerivedParams: () => void
  syncAccountRefs: (account: Account) => void
  refreshTodayStatsBatch: () => Promise<void>
  onUpstreamBillingNowUpdated: (now: number) => void
  onResetUpstreamBillingRateETag: () => void
  onAfterIncrementalRefresh?: () => void
  loadAccounts: () => Promise<void>
}

export function useAccountsAutoRefresh(options: UseAccountsAutoRefreshOptions) {
  const showAutoRefreshDropdown = ref(false)
  const autoRefreshDropdownRef = ref<HTMLElement | null>(null)
  const autoRefreshEnabled = ref(false)
  const autoRefreshIntervalSeconds = ref<AutoRefreshIntervalSeconds>(30)
  const autoRefreshCountdown = ref(0)
  const autoRefreshETag = ref<string | null>(null)
  const activeRefresh = shallowRef<AbortController>()
  const autoRefreshSilentUntil = ref(0)
  const hasPendingListSync = ref(false)
  const usageManualRefreshToken = ref(0)

  const loadSavedAutoRefresh = () => {
    try {
      const saved = localStorage.getItem(AUTO_REFRESH_STORAGE_KEY)
      if (!saved) return
      const parsed = JSON.parse(saved) as { enabled?: boolean; interval_seconds?: number }
      autoRefreshEnabled.value = parsed.enabled === true
      const interval = Number(parsed.interval_seconds)
      if (AUTO_REFRESH_INTERVALS.includes(interval as AutoRefreshIntervalSeconds)) {
        autoRefreshIntervalSeconds.value = interval as AutoRefreshIntervalSeconds
      }
    } catch (error) {
      console.error('Failed to load saved auto refresh settings:', error)
    }
  }

  const saveAutoRefreshToStorage = () => {
    try {
      localStorage.setItem(
        AUTO_REFRESH_STORAGE_KEY,
        JSON.stringify({
          enabled: autoRefreshEnabled.value,
          interval_seconds: autoRefreshIntervalSeconds.value
        })
      )
    } catch (error) {
      console.error('Failed to save auto refresh settings:', error)
    }
  }

  const cancelRefresh = () => {
    activeRefresh.value?.abort()
    activeRefresh.value = undefined
  }

  const resetAutoRefreshCache = () => {
    cancelRefresh()
    autoRefreshETag.value = null
    options.onResetUpstreamBillingRateETag()
  }

  const enterAutoRefreshSilentWindow = () => {
    cancelRefresh()
    autoRefreshSilentUntil.value = Date.now() + AUTO_REFRESH_SILENT_WINDOW_MS
    autoRefreshCountdown.value = autoRefreshIntervalSeconds.value
  }

  const inAutoRefreshSilentWindow = () => Date.now() < autoRefreshSilentUntil.value

  const mergeAccountsIncrementally = (nextRows: Account[]) => {
    const currentRows = options.accounts.value
    const currentByID = new Map(currentRows.map(row => [row.id, row]))
    let changed = nextRows.length !== currentRows.length
    const mergedRows = nextRows.map((nextRow) => {
      const currentRow = currentByID.get(nextRow.id)
      if (!currentRow) {
        changed = true
        return nextRow
      }
      if (shouldReplaceAutoRefreshRow(currentRow, nextRow)) {
        changed = true
        options.syncAccountRefs(nextRow)
        return nextRow
      }
      return currentRow
    })
    if (!changed) {
      for (let i = 0; i < mergedRows.length; i += 1) {
        if (mergedRows[i].id !== currentRows[i]?.id) {
          changed = true
          break
        }
      }
    }
    if (changed) {
      options.accounts.value = mergedRows
    }
  }

  const refreshAccountsIncrementally = async () => {
    if (activeRefresh.value || options.isLoading()) return
    options.syncAccountListDerivedParams()
    const request = new AbortController()
    activeRefresh.value = request
    try {
      const result = await accountQueries.listWithEtag(
        options.pagination.page,
        options.pagination.page_size,
        toRaw(options.params),
        { etag: autoRefreshETag.value, signal: request.signal }
      )

      // 切页、筛选或操作账号后，已失效的响应不能回写旧行或旧 ETag。
      if (request.signal.aborted || options.isLoading()) return
      if (result.etag) {
        autoRefreshETag.value = result.etag
      }
      if (!result.notModified && result.data) {
        options.pagination.total = result.data.total || 0
        options.pagination.pages = result.data.pages || 0
        mergeAccountsIncrementally(result.data.items || [])
        hasPendingListSync.value = false
      }
      // 冷却自然到期不会改写账号行，列表 304 时状态计数仍可能变化。
      options.onAfterIncrementalRefresh?.()
      options.onUpstreamBillingNowUpdated(Date.now())

      await options.refreshTodayStatsBatch()
    } catch (error) {
      if (!request.signal.aborted) console.error('Auto refresh failed:', error)
    } finally {
      if (activeRefresh.value === request) activeRefresh.value = undefined
    }
  }

  const { pause, resume: resumeAutoRefresh } = useIntervalFn(
    async () => {
      if (!autoRefreshEnabled.value) return
      if (document.hidden) return
      if (options.isLoading() || activeRefresh.value) return
      if (options.isAnyModalOpen()) return
      if (options.isMenuOrPopoverOpen()) return
      if (inAutoRefreshSilentWindow()) {
        autoRefreshCountdown.value = Math.max(
          0,
          Math.ceil((autoRefreshSilentUntil.value - Date.now()) / 1000)
        )
        return
      }

      if (autoRefreshCountdown.value <= 1) {
        autoRefreshCountdown.value = autoRefreshIntervalSeconds.value
        await refreshAccountsIncrementally()
        return
      }

      autoRefreshCountdown.value -= 1
    },
    1000,
    { immediate: false }
  )

  const pauseAutoRefresh = () => {
    pause()
    cancelRefresh()
  }

  const setAutoRefreshEnabled = (enabled: boolean) => {
    autoRefreshEnabled.value = enabled
    saveAutoRefreshToStorage()
    if (enabled) {
      autoRefreshCountdown.value = autoRefreshIntervalSeconds.value
      resumeAutoRefresh()
    } else {
      pauseAutoRefresh()
      autoRefreshCountdown.value = 0
    }
  }

  const setAutoRefreshInterval = (seconds: AutoRefreshIntervalSeconds) => {
    autoRefreshIntervalSeconds.value = seconds
    saveAutoRefreshToStorage()
    if (autoRefreshEnabled.value) {
      autoRefreshCountdown.value = seconds
    }
  }

  const syncPendingListChanges = async () => {
    hasPendingListSync.value = false
    await options.loadAccounts()
    usageManualRefreshToken.value += 1
  }

  const initAutoRefreshOnMount = () => {
    if (autoRefreshEnabled.value) {
      autoRefreshCountdown.value = autoRefreshIntervalSeconds.value
      resumeAutoRefresh()
    } else {
      pauseAutoRefresh()
    }
  }

  if (typeof window !== 'undefined') {
    loadSavedAutoRefresh()
  }

  return {
    showAutoRefreshDropdown,
    autoRefreshDropdownRef,
    autoRefreshIntervals: AUTO_REFRESH_INTERVALS,
    autoRefreshEnabled,
    autoRefreshIntervalSeconds,
    autoRefreshCountdown,
    autoRefreshETag,
    autoRefreshFetching: computed(() => !!activeRefresh.value),
    hasPendingListSync,
    usageManualRefreshToken,
    setAutoRefreshEnabled,
    setAutoRefreshInterval,
    resetAutoRefreshCache,
    enterAutoRefreshSilentWindow,
    inAutoRefreshSilentWindow,
    mergeAccountsIncrementally,
    refreshAccountsIncrementally,
    syncPendingListChanges,
    initAutoRefreshOnMount,
    pauseAutoRefresh
  }
}
