import { onMounted, onUnmounted, reactive, watch } from 'vue'
import { openAIUsageIdentity } from '@/core/utils/accountUsageRefresh'
import type { Account } from '@/types'
import type { OpenAIQuotaUsage } from '../../data/dtos/openAIQuotaDtos'
import { openOpenAIUsageSocket, type OpenAIUsagePushEvent } from '../../data/datasources/openAIUsageDatasource'
import { quotaObservationTime } from '../codexWindowObservation'

export type OpenAIUsageLiveTransport = 'connecting' | 'websocket' | 'polling' | 'timeout' | 'failed'

const HANDSHAKE_TIMEOUT_MS = 10_000

interface UsagePushEntry {
  id: number
  identity: string
  socket: WebSocket | null
  deadline: number
  attempts: number
  lastObservedAt: number
}

interface AccountsOpenAIUsagePushOptions {
  getAccounts: () => Account[]
  onQuota: (accountID: number, quota: OpenAIQuotaUsage) => void
  onStopped?: (accountID: number) => void
}

function isNormalOpenAIAccount(account: Account): boolean {
  // The persisted active status is the normal account state. A manually
  // unschedulable account can still be observed for quota changes.
  return account.status === 'active' && account.platform === 'openai' && account.type === 'oauth'
}

/** 只观察调用方明确指定的账号；账号管理页仅在抽屉打开时传入当前账号。 */
export function useAccountsOpenAIUsagePush(options: AccountsOpenAIUsagePushOptions) {
  const transports = reactive(new Map<number, OpenAIUsageLiveTransport>())
  const entries = new Map<number, UsagePushEntry>()
  let mounted = false
  let disposed = false
  let timer: ReturnType<typeof setTimeout> | undefined
  let wakeAt = Infinity

  const setTransport = (entry: UsagePushEntry, transport: OpenAIUsageLiveTransport) => {
    if (transports.get(entry.id) === transport) return
    transports.set(entry.id, transport)
  }

  const closeSocket = (entry: UsagePushEntry) => {
    const socket = entry.socket
    entry.socket = null
    if (!socket) return
    socket.onopen = socket.onmessage = socket.onerror = socket.onclose = null
    socket.close()
  }

  const stopEntry = (entry: UsagePushEntry) => {
    closeSocket(entry)
    entries.delete(entry.id)
    if (!entries.size) {
      clearTimeout(timer)
      wakeAt = Infinity
    }
    transports.delete(entry.id)
    options.onStopped?.(entry.id)
  }

  // 同一页的握手超时与退避重试共用一个定时器。观察中（包括无快照）的连接不轮询。
  const wakeAtDeadline = (at: number) => {
    if (at >= wakeAt) return
    clearTimeout(timer)
    wakeAt = at
    timer = setTimeout(() => {
      wakeAt = Infinity
      const now = Date.now()
      for (const entry of entries.values()) {
        if (entry.deadline > now) wakeAtDeadline(entry.deadline)
        else if (entry.socket) retry(entry, 'timeout')
        else connect(entry)
      }
    }, Math.max(0, at - Date.now()))
  }

  const retry = (entry: UsagePushEntry, reason: 'polling' | 'timeout' | 'failed') => {
    closeSocket(entry)
    setTransport(entry, reason)
    entry.deadline = Date.now() + Math.min(300_000, 60_000 * 2 ** Math.min(entry.attempts++, 3))
    wakeAtDeadline(entry.deadline)
  }

  const connect = (entry: UsagePushEntry) => {
    if (disposed || document.hidden || entry.socket) return
    try {
      const socket = openOpenAIUsageSocket(entry.id)
      if (!socket) { retry(entry, 'polling'); return }
      entry.socket = socket
      setTransport(entry, 'connecting')
      entry.deadline = Date.now() + HANDSHAKE_TIMEOUT_MS
      wakeAtDeadline(entry.deadline)
      socket.onopen = () => {
        if (entry.socket !== socket) return
        // 握手完成仅表示已在观察。空闲账号可能一直没有快照，不等首帧才灭黄灯。
        entry.deadline = Infinity
        setTransport(entry, 'polling')
      }
      socket.onerror = () => { if (entry.socket === socket) retry(entry, 'failed') }
      socket.onclose = event => {
        if (entry.socket !== socket) return
        // 管理端连接到期后用当前登录凭据重新握手，不进入故障退避。
        if (event.code === 1000 && event.reason === 'reauthenticate') {
          entry.socket = null
          connect(entry)
          return
        }
        retry(entry, 'failed')
      }
      socket.onmessage = (event) => {
        if (entry.socket !== socket) return
        try {
          const message = JSON.parse(event.data) as OpenAIUsagePushEvent
          if (message.type === 'fallback') {
            retry(entry, message.reason === 'upstream_unavailable' ? 'failed' : 'polling')
            return
          }
          if (message.type !== 'quota' || !message.quota || !Number.isFinite(message.quota.fetched_at) || message.quota.fetched_at <= 0 ||
              (message.transport !== 'websocket' && message.transport !== 'polling')) {
            retry(entry, 'failed')
            return
          }
          entry.deadline = Infinity
          setTransport(entry, message.transport)
          if (message.transport === 'websocket') entry.attempts = 0
          // 重连后的旧样本不能覆盖当前额度。
          const observedAt = quotaObservationTime(message.quota)
          if (observedAt < entry.lastObservedAt) return
          entry.lastObservedAt = observedAt
          options.onQuota(entry.id, message.quota)
        } catch { retry(entry, 'failed') }
      }
    } catch { retry(entry, 'failed') }
  }

  const desiredAccounts = () => options.getAccounts().filter(isNormalOpenAIAccount).map(account => [account.id, openAIUsageIdentity(account)] as const)
  const reconcile = (accounts = desiredAccounts()) => {
    if (!mounted || disposed || document.hidden) return
    const desired = new Map(accounts)
    for (const entry of entries.values()) {
      if (desired.get(entry.id) !== entry.identity) stopEntry(entry)
    }
    for (const [id, identity] of desired) {
      if (entries.has(id)) continue
      const entry: UsagePushEntry = { id, identity, socket: null, deadline: Infinity, attempts: 0, lastObservedAt: 0 }
      entries.set(id, entry)
      connect(entry)
    }
  }

  const stopAll = () => {
    for (const entry of entries.values()) stopEntry(entry)
  }
  const handleVisibility = () => { if (document.hidden) stopAll(); else reconcile() }

  watch(desiredAccounts, reconcile)
  onMounted(() => {
    mounted = true
    document.addEventListener('visibilitychange', handleVisibility)
    reconcile()
  })
  onUnmounted(() => {
    disposed = true
    document.removeEventListener('visibilitychange', handleVisibility)
    stopAll()
  })

  return { transports, stopAll, reconcile }
}
