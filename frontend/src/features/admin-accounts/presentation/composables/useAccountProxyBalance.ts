import { computed, onMounted, onScopeDispose, ref, shallowRef, watch, type Ref } from 'vue'
import { extractApiErrorCode } from '@/core/utils/apiError'
import {
  getAssignmentOptions,
  getAutoAssignmentSettings,
  type ProxyAssignmentOption
} from '@/features/admin-proxies/data/datasources/adminProxiesDatasource'
import {
  applyProxyBalance,
  previewProxyBalance,
  type ProxyBalanceInput,
  type ProxyBalancePreview
} from '@/features/admin-accounts/data/datasources/accountProxyBalanceDatasource'

const accountLimit = 20000
const proxyLimit = 2000
type PoolState = 'loading' | 'ready' | 'forced' | 'loadFailed' | 'forbidden' | 'empty' | 'unavailable'
type Notice = 'stale' | 'previewStale' | 'targetChanged' | 'previewFailed' | 'applyFailed' | 'applyInProgress' | 'applyRetryBackoff'

function proxyOption(proxy: ProxyAssignmentOption) {
  const expiresAt = proxy.expires_at ? Date.parse(proxy.expires_at) : Infinity
  if (!Number.isSafeInteger(proxy.id) || proxy.id <= 0 || proxy.status !== 'active' || !(expiresAt > Date.now())) return []
  if (!['healthy', 'unknown'].includes(proxy.health_status)) return []
  const host = proxy.host.includes(':') && !proxy.host.startsWith('[')
    ? `[${proxy.host}]`
    : proxy.host
  return [{
    id: proxy.id,
    name: proxy.name,
    protocol: proxy.protocol,
    host: proxy.host,
    port: proxy.port,
    address: `${proxy.protocol}://${host}:${proxy.port}`,
    healthy: proxy.health_status === 'healthy',
    expiresAt
  }]
}

function permissionDenied(error: unknown) {
  const status = (error as { status?: number } | null)?.status
  return status === 401 || status === 403
}

function completePreview(
  plan: ProxyBalancePreview,
  input: ProxyBalanceInput
) {
  const count = (n: number) => Number.isSafeInteger(n) && n >= 0
  const ids = new Set(input.proxy_ids)
  if (!(typeof plan?.plan_token === 'string' && !!plan.plan_token &&
    [plan.changed, plan.unchanged, plan.skipped_bound, plan.skipped_shadows, plan.cleared_fallbacks, plan.overridden_egress].every(count) &&
    plan.changed + plan.unchanged + plan.skipped_bound + plan.skipped_shadows === new Set(input.account_ids).size &&
    plan.cleared_fallbacks <= plan.changed && plan.overridden_egress <= plan.changed &&
    (input.mode === 'unbound' ? plan.unchanged === 0 : plan.skipped_bound === 0) &&
    (input.mode === 'rebalance' || (!plan.cleared_fallbacks && !plan.overridden_egress)) &&
    Array.isArray(plan.loads) && plan.loads.length === ids.size &&
    plan.loads.every(row => count(row?.before) && count(row.after) && ids.delete(row.proxy_id)))) {
    return false
  }
  if (!Array.isArray(plan.targets) || plan.targets.length !== input.proxy_ids.length) return false
  const targetIds = new Set(input.proxy_ids)
  if (!plan.targets.every(target => {
    if (!Number.isSafeInteger(target?.id) || target.id <= 0 ||
      typeof target.name !== 'string' || typeof target.protocol !== 'string' ||
      typeof target.host !== 'string' || !Number.isSafeInteger(target.port) || target.port <= 0) {
      return false
    }
    return targetIds.delete(target.id)
  }) || targetIds.size !== 0) {
    return false
  }
  let increase = 0
  let decrease = 0
  for (const row of plan.loads) {
    if (row.after >= row.before) increase += row.after - row.before
    else decrease += row.before - row.after
  }
  if (!Number.isSafeInteger(increase) || !Number.isSafeInteger(decrease)) return false
  if (input.mode === 'unbound') {
    return decrease === 0 && increase === plan.changed
  }
  return increase >= decrease && increase <= plan.changed && decrease <= plan.changed
}

export function useAccountProxyBalance(
  accountIds: Readonly<Ref<number[]>>,
  applied: (count: number, submittedIds: number[]) => void
) {
  const poolState = ref<PoolState>('loading')
  const proxies = shallowRef<ReturnType<typeof proxyOption>>([])
  const selected = ref(new Set<number>())
  const mode = ref<ProxyBalanceInput['mode']>('unbound')
  const notice = ref<Notice>()
  const previewing = ref(false)
  const applying = ref(false)
  const snapshot = shallowRef<{
    input: ProxyBalanceInput
    plan: ProxyBalancePreview
    key: string
  }>()
  const plan = computed(() => snapshot.value?.plan)
  const validAccounts = computed(() => accountIds.value.length > 0 && accountIds.value.length <= accountLimit)
  const validSelection = computed(() => validAccounts.value && selected.value.size > 0 && selected.value.size <= proxyLimit)
  let pending: AbortController | undefined
  let poolLoading: Promise<void> | undefined
  let disposed = false
  let initialSelection = true

  function resetPreview() {
    pending?.abort()
    pending = undefined
    previewing.value = false
    snapshot.value = undefined
    notice.value = undefined
  }

  // 翻页、全选或取消勾选都可能改变原始数组；预览只对当时的选择有效。
  watch(accountIds, resetPreview, { deep: true })
  watch([mode, selected], resetPreview, { deep: true })
  onScopeDispose(() => {
    disposed = true
    pending?.abort()
  })

  async function loadPool() {
    if (poolLoading) return poolLoading
    poolState.value = 'loading'
    notice.value = undefined
    const run = (async () => {
      try {
        const [settings, list] = await Promise.all([getAutoAssignmentSettings(), getAssignmentOptions()])
        if (disposed) return
        if (settings?.enabled !== false) {
          poolState.value = settings?.enabled === true ? 'forced' : 'loadFailed'
          return
        }
        const options = list.flatMap(proxyOption).sort((a, b) => a.id - b.id)
        // 代理失效后刷新只取原选择的交集，不把新代理偷偷加入目标范围。
        selected.value = new Set(options.filter(p => initialSelection || selected.value.has(p.id)).map(p => p.id))
        if (options.length) initialSelection = false
        proxies.value = options
        poolState.value = options.length ? 'ready' : 'empty'
      } catch (error) {
        if (!disposed) poolState.value = permissionDenied(error) ? 'forbidden' : 'loadFailed'
      }
    })()
    poolLoading = run
    try {
      await run
    } finally {
      if (poolLoading === run) poolLoading = undefined
    }
  }
  onMounted(loadPool)

  function handleFailure(error: unknown, fallback: Notice, phase: 'preview' | 'apply') {
    const code = extractApiErrorCode(error)
    if (permissionDenied(error)) poolState.value = 'forbidden'
    else if (code === 'PROXY_BALANCE_FORCED') poolState.value = 'forced'
    else if (code === 'PROXY_BALANCE_PROXY_UNAVAILABLE') poolState.value = 'unavailable'
    else if (code === 'PROXY_BALANCE_STALE') notice.value = phase === 'preview' ? 'previewStale' : 'stale'
    else if (code === 'IDEMPOTENCY_IN_PROGRESS') {
      notice.value = 'applyInProgress'
      return
    } else if (code === 'IDEMPOTENCY_RETRY_BACKOFF') {
      notice.value = 'applyRetryBackoff'
      return
    } else {
      // 网络超时时执行结果未知，保留同一份请求和幂等键供重试。
      notice.value = fallback
      return
    }
    snapshot.value = undefined
  }

  async function preview() {
    if (poolState.value !== 'ready' || !validSelection.value || previewing.value || applying.value || snapshot.value) return
    if (proxies.value.some(p => selected.value.has(p.id) && p.expiresAt <= Date.now())) {
      poolState.value = 'unavailable'
      return
    }
    const input = {
      account_ids: [...accountIds.value],
      proxy_ids: [...selected.value].sort((a, b) => a - b),
      mode: mode.value
    }
    const controller = new AbortController()
    pending = controller
    previewing.value = true
    notice.value = undefined
    try {
      const plan = await previewProxyBalance(input, controller.signal)
      if (controller.signal.aborted) return
      if (!completePreview(plan, input)) {
        notice.value = 'previewFailed'
        return
      }
      const current = new Map(proxies.value.map(proxy => [proxy.id, proxy]))
      if (!plan.targets.every(target => {
        const proxy = current.get(target.id)
        return !!proxy &&
          proxy.name === target.name &&
          proxy.protocol === target.protocol &&
          proxy.host === target.host &&
          proxy.port === target.port
      })) {
        notice.value = 'targetChanged'
        return
      }
      const id = globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
      snapshot.value = { input, plan, key: `account-proxy-balance-${id}` }
    } catch (error) {
      if (!controller.signal.aborted) handleFailure(error, 'previewFailed', 'preview')
    } finally {
      if (pending === controller) {
        previewing.value = false
        pending = undefined
      }
    }
  }

  async function apply() {
    const current = snapshot.value
    if (!current || !(current.plan.changed > 0) || applying.value || poolState.value !== 'ready') return
    applying.value = true
    notice.value = undefined
    try {
      const result = await applyProxyBalance(current.input, current.plan.plan_token, current.key)
      if (disposed) return
      // 畸形响应和网络超时一样，不能推断成功或丢掉可重试的幂等键。
      if (result?.changed !== current.plan.changed) {
        if (current === snapshot.value) notice.value = 'applyFailed'
        return
      }
      snapshot.value = undefined
      applied(result.changed, current.input.account_ids)
    } catch (error) {
      if (!disposed && current === snapshot.value) handleFailure(error, 'applyFailed', 'apply')
    } finally {
      applying.value = false
    }
  }

  return {
    poolState, proxies, selected, mode, notice, plan, previewing, applying,
    accountLimit, proxyLimit, validAccounts, validSelection,
    loadPool, resetPreview, preview, apply
  }
}
