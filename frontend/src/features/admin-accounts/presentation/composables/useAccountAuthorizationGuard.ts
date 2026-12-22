import { onScopeDispose, ref, shallowRef, watch } from 'vue'
import type { Account } from '@/types'
import {
  isAuthorizationGuardAccount,
  listAuthorizationGuardAccounts,
  type AuthorizationGuardRegistration,
} from '@/features/admin-authorization-guard/authorizationGuardAccounts'

interface Options {
  getAccounts: () => Account[]
  getAdminID: () => number | null
  isDialogOpen: () => boolean
}

// 只维护当前页的守护投影，不扩展通用账号 DTO，也不逐行发请求。
export function useAccountAuthorizationGuard(options: Options) {
  const registrations = shallowRef(new Map<number, AuthorizationGuardRegistration>())
  const loading = ref(false)
  const error = ref(false)
  let controller: AbortController | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  let disposed = false

  function stopPolling() {
    if (timer !== undefined) clearTimeout(timer)
    timer = undefined
  }

  function pollWhileRunning() {
    stopPolling()
    if (![...registrations.value.values()].some(reg =>
      reg.last_job && ['queued', 'running', 'retry_wait'].includes(reg.last_job.status),
    )) return
    timer = setTimeout(() => {
      if (document.hidden || options.isDialogOpen()) pollWhileRunning()
      else void refresh()
    }, 2_000)
  }

  async function refresh() {
    stopPolling()
    controller?.abort()
    const request = new AbortController()
    controller = request
    const ids = options.getAccounts().filter(isAuthorizationGuardAccount).map(account => account.id)
    if (!options.getAdminID() || !ids.length) {
      registrations.value = new Map()
      loading.value = false
      error.value = false
      return
    }
    loading.value = true
    error.value = false
    try {
      const rows = await listAuthorizationGuardAccounts(ids, request.signal)
      if (disposed || request.signal.aborted) return
      registrations.value = new Map(rows.flatMap(reg => reg.account_id == null ? [] : [[reg.account_id, reg] as const]))
      pollWhileRunning()
    } catch {
      if (disposed || request.signal.aborted) return
      registrations.value = new Map()
      error.value = true
    } finally {
      if (!disposed && !request.signal.aborted) loading.value = false
    }
  }

  watch([options.getAccounts, options.getAdminID], ([, adminID], previous) => {
    // 切换管理员时先清理旧投影，再发起当前身份的读取。
    if (adminID !== previous?.[1]) registrations.value = new Map()
    void refresh()
  }, { immediate: true })

  onScopeDispose(() => {
    disposed = true
    controller?.abort()
    stopPolling()
  })

  return { registrations, loading, error, refresh }
}
