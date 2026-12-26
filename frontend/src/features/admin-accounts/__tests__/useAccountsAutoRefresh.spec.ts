import { ref } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import * as accountQueries from '@/features/admin-accounts/data/datasources/adminAccountQueries'
import {
  AUTO_REFRESH_STORAGE_KEY,
  isSameCPACapacity,
  shouldReplaceAutoRefreshRow,
  useAccountsAutoRefresh
} from '@/features/admin-accounts/presentation/composables/useAccountsAutoRefresh'
import type { Account, CPACapacityStatus } from '@/types'

vi.mock('@/features/admin-accounts/data/datasources/adminAccountQueries', () => ({
  listWithEtag: vi.fn()
}))

const baseCapacity: CPACapacityStatus = {
  total_credentials: 10,
  enabled_credentials: 8,
  abnormal_credentials: 1,
  available_credentials: 7,
  capacity_credentials: 7,
  effective_concurrency: 14,
  concurrency_per_credential: 2,
  exclude_abnormal_credentials: true,
  fetched_at: '2026-12-03T10:00:00Z',
  state: 'fresh'
}

const baseAccount = {
  id: 1,
  name: 'acc-1',
  platform: 'openai',
  type: 'oauth',
  status: 'active',
  schedulable: true,
  updated_at: '2026-12-03T10:00:00Z',
  current_concurrency: 1,
  cpa_capacity: { ...baseCapacity }
} as unknown as Account

describe('useAccountsAutoRefresh shallow comparisons', () => {
  afterEach(() => {
    vi.useRealTimers()
    localStorage.removeItem(AUTO_REFRESH_STORAGE_KEY)
  })

  it('refreshes status counts on schedule even on 304, without replacing rows', async () => {
    vi.useFakeTimers()
    vi.mocked(accountQueries.listWithEtag).mockResolvedValue({ notModified: true, data: null, etag: 'same' })
    const accounts = ref([baseAccount])
    const original = accounts.value
    const refreshSummary = vi.fn()
    const refresh = useAccountsAutoRefresh({
      accounts,
      pagination: { page: 1, page_size: 10, total: 1, pages: 1 },
      params: {},
      isLoading: () => false,
      isAnyModalOpen: () => false,
      isMenuOrPopoverOpen: () => false,
      syncAccountListDerivedParams: vi.fn(),
      syncAccountRefs: vi.fn(),
      refreshTodayStatsBatch: vi.fn(),
      onUpstreamBillingNowUpdated: vi.fn(),
      onResetUpstreamBillingRateETag: vi.fn(),
      onAfterIncrementalRefresh: refreshSummary,
      loadAccounts: vi.fn()
    })
    refresh.setAutoRefreshInterval(5)
    refresh.setAutoRefreshEnabled(true)
    await vi.advanceTimersByTimeAsync(4999)
    expect(refreshSummary).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(accounts.value).toBe(original)
    expect(refreshSummary).toHaveBeenCalledOnce()
    await vi.advanceTimersByTimeAsync(5000)
    expect(refreshSummary).toHaveBeenCalledTimes(2)
    refresh.setAutoRefreshEnabled(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(refreshSummary).toHaveBeenCalledTimes(2)
  })

  it('detects a pause changing without a database row update', () => {
    const paused: Account = { ...baseAccount, quota_pause: { windows: ['5h', '7d'] } }
    expect(shouldReplaceAutoRefreshRow(baseAccount, paused)).toBe(true)
    expect(shouldReplaceAutoRefreshRow(paused, baseAccount)).toBe(true)
    expect(shouldReplaceAutoRefreshRow(paused, { ...paused, quota_pause: { windows: ['7d'] } })).toBe(true)
    expect(shouldReplaceAutoRefreshRow(paused, { ...paused, quota_pause: { windows: ['5h', '7d'] } })).toBe(false)
  })

  it('compares CPACapacityStatus fields without JSON.stringify', () => {
    expect(isSameCPACapacity(undefined, undefined)).toBe(true)
    expect(isSameCPACapacity(baseCapacity, { ...baseCapacity })).toBe(true)
    expect(isSameCPACapacity(baseCapacity, { ...baseCapacity, available_credentials: 6 })).toBe(false)
    expect(isSameCPACapacity(baseCapacity, { ...baseCapacity, state: 'stale' })).toBe(false)
    expect(isSameCPACapacity(baseCapacity, null)).toBe(false)
  })

  it('detects row changes accurately for incremental auto-refresh merges', () => {
    expect(shouldReplaceAutoRefreshRow(baseAccount, { ...baseAccount, cpa_capacity: { ...baseCapacity } })).toBe(false)
    expect(
      shouldReplaceAutoRefreshRow(baseAccount, {
        ...baseAccount,
        cpa_capacity: { ...baseCapacity, abnormal_credentials: 2 }
      })
    ).toBe(true)
    expect(shouldReplaceAutoRefreshRow(baseAccount, { ...baseAccount, current_concurrency: 2 })).toBe(true)
  })

  it('replaces rows when only the effective 429 policy changes in either direction', () => {
    const until = '2099-03-15T01:00:00Z'
    const current = { ...baseAccount, rate_limit_reset_at: until, temp_unschedulable_until: until }
    for (const next of [
      { ...current, rate_limit_ignored: true },
      { ...current, temp_unschedulable_ignored: true },
      { ...current, ignored_model_rate_limits: ['gpt-5.4'] },
    ]) {
      expect(shouldReplaceAutoRefreshRow(current, next)).toBe(true)
      expect(shouldReplaceAutoRefreshRow(next, current)).toBe(true)
    }
  })

  it('updates the observed route even when editing a proxy did not touch the account', () => {
    const current = { ...baseAccount, proxy_id: 3, proxy: { id: 3, host: 'first.example' } } as Account
    const next = { ...current, proxy: { ...current.proxy!, host: 'second.example' } }
    expect(shouldReplaceAutoRefreshRow(current, next)).toBe(true)
    expect(shouldReplaceAutoRefreshRow(current, { ...current, proxy: { ...current.proxy! } })).toBe(false)
  })
})
