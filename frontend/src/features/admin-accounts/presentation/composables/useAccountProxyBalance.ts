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
  if (!Number.isSafeInteger(proxy.id) || proxy.id <= 0) return []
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
    healthy: proxy.health_status === 'healthy'
  }]
}

function permissionDenied(error: unknown) {
  const status = (error as { status?: number } | null)?.status
  return status === 401 || status === 403
}

export function useAccountProxyBalance(
  accountIds: Readonly<Ref<number[]>>,
  applied: (count: number, submittedIds: number[]) => void
) {
  const poolState = ref<PoolState>('loading')
  const proxies = shallowRef<ReturnType<typeof proxyOption>>([])
  const proxyById = computed(() => new Map(proxies.value.map(p => [p.id, p])))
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
  let poolLoading = false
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
    if (poolLoading) return
    poolLoading = true
    poolState.value = 'loading'
    notice.value = undefined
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
    } finally {
      poolLoading = false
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

  // 确认页只核对摘要、风险提示和勾选的节点，分配及负载计算由服务端负责。
  function previewIssue(plan: ProxyBalancePreview, input: ProxyBalanceInput) {
    if (typeof plan?.plan_token !== 'string' || !plan.plan_token) return 'previewFailed'
    const count = (n: number) => Number.isSafeInteger(n) && n >= 0
    const summary = [plan.changed, plan.unchanged, plan.skipped_bound, plan.skipped_shadows]
    if (![...summary, plan.cleared_fallbacks, plan.overridden_egress].every(count) ||
      summary.reduce((sum, n) => sum + n, 0) !== input.account_ids.length ||
      (input.mode === 'unbound' && (plan.cleared_fallbacks || plan.overridden_egress))) return 'previewFailed'

    const size = input.proxy_ids.length
    if (!Array.isArray(plan.loads) || plan.loads.length !== size ||
      !Array.isArray(plan.targets) || plan.targets.length !== size) return 'previewFailed'
    const loads = new Map(plan.loads.map(row => [row?.proxy_id, row]))
    const targets = new Map(plan.targets.map(target => [target?.id, target]))
    for (const id of input.proxy_ids) {
      const load = loads.get(id)
      const target = targets.get(id)
      if (!load || !count(load.before) || !count(load.after) || !target || !Number.isSafeInteger(target.port)) {
        return 'previewFailed'
      }
      const proxy = proxyById.value.get(id)
      if (!proxy || proxy.name !== target.name || proxy.protocol !== target.protocol ||
        proxy.host !== target.host || proxy.port !== target.port) return 'targetChanged'
    }
  }

  async function preview() {
    if (poolState.value !== 'ready' || !validSelection.value || previewing.value || applying.value || snapshot.value) return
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
      const issue = previewIssue(plan, input)
      if (issue) {
        notice.value = issue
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
    poolState, proxies, proxyById, selected, mode, notice, plan, previewing, applying,
    accountLimit, proxyLimit, validAccounts, validSelection,
    loadPool, resetPreview, preview, apply
  }
}
