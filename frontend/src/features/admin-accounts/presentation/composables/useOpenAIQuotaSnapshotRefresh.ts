import { onScopeDispose, shallowReactive, watch } from 'vue'
import type { Account } from '@/types'
import { openAIUsageIdentity } from '@/core/utils/accountUsageRefresh'
import { readOpenAIQuotaSnapshots, type OpenAIQuotaSnapshotRow } from '../../data/datasources/openAIQuotaSnapshots'
import { provideOpenAIWindowStats, type OpenAIWindowStats } from './useAccountUsageCache'
import { accountMatchesFilters } from './accountSelection'

interface SnapshotOptions {
  getAccounts: () => Account[]
  getAdminID: () => number | undefined
  isLoading: () => boolean
  isModalOpen: () => boolean
  onListChanged: () => void
  getQuotaFilter: () => string | undefined
}

const NORMAL_REFRESH_MS = 30_000
const FAST_REFRESH_MS = 5_000
const FAST_REFRESH_WINDOW_MS = 120_000

function isOpenAIOAuth(account: Account) {
  return account.platform === 'openai' && account.type === 'oauth'
}

// 接口只返回受管字段；null 表示换绑或采样时已清除。保留账号的其余配置。
function applySnapshot(account: Account, row: OpenAIQuotaSnapshotRow) {
  const extra = account.extra ?? {}
  let next: Record<string, unknown> | undefined
  for (const [key, value] of Object.entries(row.extra)) {
    const before = extra[key]
    if (before === value || (before === undefined && value === null)) continue
    if (typeof value === 'object' && value !== null && JSON.stringify(before) === JSON.stringify(value)) continue
    next ??= { ...extra }
    if (value === null) delete next[key]
    else next[key] = value
  }
  if (next) account.extra = next
  const pause = row.quota_pause
  if (account.quota_pause?.until === pause?.until && account.quota_pause?.windows.join() === pause?.windows.join()) return false
  if (pause) account.quota_pause = pause
  else delete account.quota_pause
  return true
}

// 页面只读本地快照。上游首查、失败重试和停调判断都由后端负责。
export function useOpenAIQuotaSnapshotRefresh(options: SnapshotOptions) {
  const stats = shallowReactive(new Map<number, OpenAIWindowStats>())
  provideOpenAIWindowStats(stats)
  let timer: ReturnType<typeof setTimeout> | undefined
  let request: AbortController | undefined
  let fastUntil = 0
  let nextPageRead = 0
  let lastPageRead = Date.now()
  let previousIDs: Set<number> | undefined
  const waiting = new Map<number, unknown>()

  function cancel() {
    clearTimeout(timer)
    request?.abort()
    request = undefined
  }

  function invalidate() {
    cancel()
    stats.clear()
    lastPageRead = Date.now()
  }

  function schedule() {
    clearTimeout(timer)
    if (document.hidden) return
    const fast = fastUntil > Date.now() && (waiting.size || previousIDs)
    timer = setTimeout(() => refreshNow(Boolean(fast)), fast ? FAST_REFRESH_MS : NORMAL_REFRESH_MS)
  }

  // 只跟进本次新出现的账号或明确重授权的账号，已有空快照不触发加速。
  function afterGrant(account?: Account) {
    if (account && !isOpenAIOAuth(account)) return
    if (account) {
      const current = options.getAccounts().find(item => item.id === account.id)
      waiting.set(account.id, current?.extra?.codex_usage_updated_at)
      stats.delete(account.id)
    } else {
      previousIDs = new Set(options.getAccounts().map(item => item.id))
    }
    fastUntil = Date.now() + FAST_REFRESH_WINDOW_MS
    cancel()
    schedule()
  }

  async function refreshNow(fast = false) {
    if (document.hidden || request) return
    clearTimeout(timer)
    if (options.isLoading() || options.isModalOpen()) return schedule()
    const accounts = options.getAccounts().filter(isOpenAIOAuth)
    const visible = new Set(accounts.map(account => account.id))
    for (const id of stats.keys()) if (!visible.has(id)) stats.delete(id)
    if (previousIDs) {
      for (const account of accounts) {
        if (!previousIDs.has(account.id) && account.status === 'active') waiting.set(account.id, undefined)
      }
      previousIDs = undefined
    }
    for (const id of waiting.keys()) if (!visible.has(id) || Date.now() >= fastUntil) waiting.delete(id)
    if (!accounts.length) return schedule()
    // 加速读仅查待更新的账号，不让大页每 5 秒重算全部用量。
    const onlyWaiting = fast && waiting.size > 0 && Date.now() < nextPageRead
    const targets = onlyWaiting ? accounts.filter(account => waiting.has(account.id)) : accounts
    if (!onlyWaiting) nextPageRead = Date.now() + NORMAL_REFRESH_MS
    const initial = new Map(targets.map(account => [account.id, {
      account, identity: openAIUsageIdentity(account), extra: account.extra, stats: stats.get(account.id)
    }]))
    const controller = new AbortController()
    request = controller
    try {
      const rows = await readOpenAIQuotaSnapshots([...initial.keys()], controller.signal)
      if (controller.signal.aborted) return
      const current = new Map(options.getAccounts().map(account => [account.id, account]))
      let changed = false
      const filters = { oauth_quota: options.getQuotaFilter() }
      const observedAt = Date.now()
      for (const row of rows) {
        const start = initial.get(row.id)
        const account = current.get(row.id)
        if (!start || !account || account !== start.account || account.extra !== start.extra ||
            openAIUsageIdentity(account) !== start.identity) continue
        // 即使没有新采样，原来已耗尽的窗口也可能在两次读取之间到期。
        const checkFilter = !changed && !!filters.oauth_quota
        const matched = checkFilter && accountMatchesFilters(account, filters, lastPageRead)
        if (applySnapshot(account, row)) changed = true
        if (checkFilter && matched !== accountMatchesFilters(account, filters, observedAt)) changed = true
        // 在途批量请求不覆盖刚完成的单账号手查。
        if (stats.get(row.id) === start.stats) {
          stats.set(row.id, {
            five_hour: row.five_hour?.window_stats ?? null,
            seven_day: row.seven_day?.window_stats ?? null
          })
        }
        const stamp = row.extra.codex_usage_updated_at
        if (stamp && stamp !== waiting.get(row.id) &&
            (row.extra.codex_5h_used_percent != null || row.extra.codex_7d_used_percent != null)) waiting.delete(row.id)
      }
      if (!onlyWaiting) lastPageRead = observedAt
      if (changed) options.onListChanged()
    } catch (error) {
      if (!controller.signal.aborted) console.error('Failed to refresh OpenAI quota snapshots:', error)
    } finally {
      if (request === controller) {
        request = undefined
        schedule()
      }
    }
  }

  const visibilityChanged = () => { if (document.hidden) cancel(); else void refreshNow() }
  document.addEventListener('visibilitychange', visibilityChanged)
  watch(options.getAdminID, () => {
    invalidate()
    previousIDs = undefined
    waiting.clear()
  }, { flush: 'sync' })
  onScopeDispose(() => {
    document.removeEventListener('visibilitychange', visibilityChanged)
    invalidate()
  })
  return { invalidate, refreshNow, afterGrant }
}
