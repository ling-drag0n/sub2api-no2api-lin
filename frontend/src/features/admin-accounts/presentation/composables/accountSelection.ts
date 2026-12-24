import type { Account } from '@/types'
import { ACCOUNT_OAUTH_QUOTA_FILTER } from '@/features/admin-accounts/data/dtos/accountQuotaFilters'
import { ACCOUNT_OAUTH_PLAN_FILTER } from '@/features/admin-accounts/data/dtos/accountPlanFilters'
import { accountCooldownWindows, accountQuotaPauseIsActive } from '../accountFailureDisplay'
import { quotaNumber as readQuotaNumber, resolveCodexWindows } from '../codexWindowObservation'

interface AccountIDRow {
  id: number
}

interface AccountListPage {
  items: AccountIDRow[]
  total: number
  pages?: number
}

type AccountPageFetcher = (
  page: number,
  pageSize: number,
  filters: Record<string, unknown>
) => Promise<AccountListPage>

const selectAllPageSize = 1000
const ACCOUNT_UNGROUPED_GROUP_QUERY_VALUE = 'ungrouped'
const ACCOUNT_PRIVACY_MODE_UNSET_QUERY_VALUE = '__unset__'

export interface AccountSelectionFilters {
  platform?: string
  type?: string
  status?: string
  oauth_quota?: string
  plan_type?: string
  excel_bps?: 'enabled' | 'disabled' | ''
  group?: string
  privacy_mode?: string
  search?: string
}

const normalizePlanType = (value: unknown): string =>
  typeof value === 'string' ? value.trim().toLowerCase().replace(/[\s_-]+/g, '') : ''

const accountMatchesOAuthPlan = (account: Account, filter: string): boolean => {
  if (account.platform !== 'openai' || account.type !== 'oauth') return false
  const plan = normalizePlanType((account.credentials as Record<string, unknown> | undefined)?.plan_type)
  if (!plan) return false
  if (filter === ACCOUNT_OAUTH_PLAN_FILTER.pro) return plan === 'pro' || plan === 'chatgptpro'
  return plan === normalizePlanType(filter)
}

const quotaResetIsActive = (value: unknown, now: number, unixSeconds = false): boolean => {
  if (value == null || value === '') return true
  if (unixSeconds) {
    const seconds = readQuotaNumber(value)
    return seconds == null || seconds > now / 1000
  }
  if (typeof value !== 'string' && !(value instanceof Date)) return true
  const timestamp = new Date(value).getTime()
  return Number.isNaN(timestamp) || timestamp > now
}

const snapshotObject = (value: unknown): Record<string, unknown> | null => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  return value as Record<string, unknown>
}

const openAIQuotaMatches = (account: Account, filter: string, now: number): boolean => {
  if (account.type !== 'oauth') return false
  const { windows } = resolveCodexWindows(account)
  const label = filter === ACCOUNT_OAUTH_QUOTA_FILTER.fiveHourExhausted ? '5h'
    : filter === ACCOUNT_OAUTH_QUOTA_FILTER.sevenDayExhausted ? '7d' : null
  const main = windows.filter(window => window.rawDetails == null &&
    (label ? window.label === label : window.label === '5h' || window.label === '7d'))
  const exhausted = main.some(window => window.usedPercent >= 100 && quotaResetIsActive(window.resetsAt, now))
  return filter === ACCOUNT_OAUTH_QUOTA_FILTER.hasQuota ? main.length > 0 && !exhausted : exhausted
}

const accountHasOpenAIQuotaReset = (account: Account, now: number): boolean => {
  if (account.platform !== 'openai' || account.type !== 'oauth' || !account.extra) return false
  const extra = account.extra as Record<string, unknown>
  const resetCredits = snapshotObject(extra.codex_reset_credit_snapshot)
  const count = readQuotaNumber(resetCredits?.available_count ?? resetCredits?.availableCount) ?? 0
  if (count <= 0 || !Array.isArray(resetCredits?.credits)) return false
  return resetCredits.credits.some(rawCredit => {
    const credit = snapshotObject(rawCredit)
    const expiresAt = credit?.expires_at ?? credit?.expiresAt
    if (typeof expiresAt !== 'string' || expiresAt.trim() === '') return false
    const expiry = Date.parse(expiresAt)
    return Number.isNaN(expiry) || expiry > now
  })
}

const accountHasKnownOAuthQuota = (account: Account): boolean => {
  if (account.type !== 'oauth' || !account.extra) return false
  const extra = account.extra as Record<string, unknown>
  const knownKeys = [
    'session_window_utilization', 'passive_usage_7d_utilization',
    'passive_usage_7d_oi_utilization'
  ]
  if (knownKeys.some(key => readQuotaNumber(extra[key]) != null)) return true
  const billing = snapshotObject(extra.grok_billing_snapshot)
  return !!billing && ['usage_percent', 'used_percent'].some(key => readQuotaNumber(billing[key]) != null)
}

const accountHasExhaustedOAuthQuota = (account: Account, now: number): boolean => {
  if (account.type !== 'oauth' || !account.extra) return false
  const ratioWindows = [
    ['session_window_utilization', 'session_window_end'],
    ['passive_usage_7d_utilization', 'passive_usage_7d_reset'],
    ['passive_usage_7d_oi_utilization', 'passive_usage_7d_oi_reset']
  ]
  if (ratioWindows.some(([usageKey, resetKey]) => {
    const resetValue = resetKey === 'session_window_end' ? account.session_window_end : account.extra?.[resetKey]
    return (readQuotaNumber(account.extra?.[usageKey]) ?? -1) >= 1 && quotaResetIsActive(resetValue, now, resetKey !== 'session_window_end')
  })) return true
  const billing = account.extra.grok_billing_snapshot
  if (billing && typeof billing === 'object' && !Array.isArray(billing)) {
    const snapshot = billing as Record<string, unknown>
    const billingWindowActive = quotaResetIsActive(snapshot.period_end, now) && quotaResetIsActive(snapshot.billing_period_end, now)
    if (billingWindowActive && ['usage_percent', 'used_percent'].some(key => (readQuotaNumber(snapshot[key]) ?? -1) >= 100)) return true
  }
  return false
}

export function accountMatchesFilters(account: Account, filters: AccountSelectionFilters, now = Date.now()): boolean {
  if (filters.platform && account.platform !== filters.platform) return false
  if (filters.type && account.type !== filters.type) return false
  if (filters.excel_bps) {
    const credentials = (account.credentials ?? {}) as Record<string, unknown>
    const authMode = String(credentials.auth_mode ?? credentials.openai_auth_mode ?? '').toLowerCase()
    if (
      account.platform !== 'openai' || account.type !== 'oauth' || account.parent_account_id != null ||
      ['personalaccesstoken', 'personal_access_token', 'agentidentity', 'siwc'].includes(authMode)
    ) return false
    const extra = (account.extra ?? {}) as Record<string, unknown>
    const enabled = typeof extra.excel_bps_enabled === 'boolean'
      ? extra.excel_bps_enabled
      : extra.openai_excel_bps === true
    if (filters.excel_bps === 'enabled' && !enabled) return false
    if (filters.excel_bps === 'disabled' && enabled) return false
  }
  const quotaFilter = filters.oauth_quota ?? ''
  if (filters.plan_type && !accountMatchesOAuthPlan(account, filters.plan_type)) return false
  if (quotaFilter === ACCOUNT_OAUTH_QUOTA_FILTER.withReset) {
    if (!accountHasOpenAIQuotaReset(account, now)) return false
  } else if (quotaFilter && account.platform === 'openai') {
    if (!openAIQuotaMatches(account, quotaFilter, now)) return false
  } else {
    if (quotaFilter === ACCOUNT_OAUTH_QUOTA_FILTER.fiveHourExhausted || quotaFilter === ACCOUNT_OAUTH_QUOTA_FILTER.sevenDayExhausted) return false
    if (quotaFilter === ACCOUNT_OAUTH_QUOTA_FILTER.exhausted && !accountHasExhaustedOAuthQuota(account, now)) return false
    if (quotaFilter === ACCOUNT_OAUTH_QUOTA_FILTER.hasQuota &&
      (!accountHasKnownOAuthQuota(account) || accountHasExhaustedOAuthQuota(account, now))) return false
  }
  if (filters.status) {
    const active = (until: string | null) => !!until && Date.parse(until) > now
    const windows = accountCooldownWindows(account)
    const isRateLimited = active(windows.rateLimit)
    const isTempUnschedulable = active(windows.temporary) || (!isRateLimited && active(windows.overload))
    const isQuotaPaused = accountQuotaPauseIsActive(account, now)

    if (filters.status === 'active') {
      if (account.status !== 'active' || isRateLimited || isTempUnschedulable || isQuotaPaused || !account.schedulable) return false
    } else if (filters.status === 'rate_limited') {
      if (account.status !== 'active' || !isRateLimited || isTempUnschedulable) return false
    } else if (filters.status === 'temp_unschedulable') {
      if (account.status !== 'active' || !isTempUnschedulable) return false
    } else if (filters.status === 'unschedulable') {
      if (account.status !== 'active' || account.schedulable || isRateLimited || isTempUnschedulable) return false
    } else if (filters.status === 'quota_paused') {
      if (!isQuotaPaused) return false
    } else if (account.status !== filters.status) return false
  }
  if (filters.group) {
    const groupIds = account.group_ids ?? account.groups?.map((group) => group.id) ?? []
    if (filters.group === ACCOUNT_UNGROUPED_GROUP_QUERY_VALUE) {
      if (groupIds.length > 0) return false
    } else if (!groupIds.includes(Number(filters.group))) return false
  }
  const privacyMode = typeof account.extra?.privacy_mode === 'string' ? account.extra.privacy_mode : ''
  if (filters.privacy_mode) {
    if (filters.privacy_mode === ACCOUNT_PRIVACY_MODE_UNSET_QUERY_VALUE) {
      if (privacyMode.trim() !== '') return false
    } else if (privacyMode !== filters.privacy_mode) return false
  }
  const search = String(filters.search || '').trim().toLowerCase()
  return !search || account.name.toLowerCase().includes(search)
}

export async function fetchAllAccountIds(
  fetchPage: AccountPageFetcher,
  filters: Record<string, unknown>
): Promise<number[]> {
  const requestFilters = {
    ...filters,
    lite: '1',
    include_scheduler_score: '0'
  }
  const firstPage = await fetchPage(1, selectAllPageSize, requestFilters)
  const pageCount = Math.max(
    firstPage.pages ?? 0,
    Math.ceil(firstPage.total / selectAllPageSize)
  )
  const ids = firstPage.items.map(account => account.id)

  for (let page = 2; page <= pageCount; page++) {
    const result = await fetchPage(page, selectAllPageSize, requestFilters)
    ids.push(...result.items.map(account => account.id))
  }

  const uniqueIDs = Array.from(new Set(ids))
  if (uniqueIDs.length !== firstPage.total) {
    throw new Error('account list result is incomplete')
  }
  return uniqueIDs
}
