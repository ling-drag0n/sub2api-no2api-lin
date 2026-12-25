import { defineComponent, ref } from 'vue'
import { mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'
import type { OpenAIQuotaSnapshotRow } from '../data/datasources/openAIQuotaSnapshots'
import { useOpenAIQuotaSnapshotRefresh } from '../presentation/composables/useOpenAIQuotaSnapshotRefresh'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/core/networks/client', () => ({ apiClient: { post } }))

const account = (id: number) => ({
  id, platform: 'openai', type: 'oauth', status: 'active', extra: {}
} as Account)

const sample = (id: number, stamp: string) => ({
  id, extra: { codex_usage_updated_at: stamp, codex_5h_used_percent: 42 }
})

function setup(accounts: Account[], quotaFilter = '') {
  const admin = ref(1)
  const changed = vi.fn()
  let refresh!: ReturnType<typeof useOpenAIQuotaSnapshotRefresh>
  const wrapper = mount(defineComponent({
    setup() {
      refresh = useOpenAIQuotaSnapshotRefresh({
        getAccounts: () => accounts,
        getAdminID: () => admin.value,
        onListChanged: changed,
        isLoading: () => false,
        isModalOpen: () => false,
        getQuotaFilter: () => quotaFilter
      })
      return () => null
    }
  }))
  return { refresh, admin, changed, wrapper }
}

function deferBatch() {
  let resolve!: (reply: { data: OpenAIQuotaSnapshotRow[] }) => void
  post.mockImplementationOnce(() => new Promise(done => { resolve = done }))
  return (data: OpenAIQuotaSnapshotRow[]) => resolve({ data })
}

describe('OpenAI quota snapshot refresh', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    post.mockReset().mockResolvedValue({ data: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('splits large pages, deduplicates in-flight reads and stops when unmounted', async () => {
    const rows = Array.from({ length: 401 }, (_, i) => account(i + 1))
    const { refresh, wrapper } = setup(rows)
    await Promise.all([refresh.refreshNow(), refresh.refreshNow()])
    expect(post.mock.calls.map(([, body]) => body.account_ids.length)).toEqual([200, 200, 1])
    expect(post.mock.calls[2][1]).toEqual({ account_ids: [401] })
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(30_000)
    expect(post).toHaveBeenCalledTimes(3)
  })

  it('applies backend pause transitions, clears removed fields and keeps unrelated settings', async () => {
    const row = account(1)
    row.extra = { note: 'keep', codex_5h_reset_at: 'old' }
    const { refresh, wrapper, changed } = setup([row])
    const pause = { windows: ['5h'], until: '2099-01-01T00:00:00Z' }
    post.mockResolvedValue({ data: [{ id: 1, extra: { codex_5h_reset_at: null }, quota_pause: pause }] })
    await refresh.refreshNow()
    await refresh.refreshNow()
    expect(row.extra).toEqual({ note: 'keep' })
    expect(row.quota_pause).toEqual(pause)
    expect(changed).toHaveBeenCalledTimes(1)
    post.mockResolvedValue({ data: [sample(1, 'new')] })
    await vi.advanceTimersByTimeAsync(30_000)
    expect(row.quota_pause).toBeUndefined()
    expect(changed).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('refreshes the list once when a quota filter changes from exhausted to available', async () => {
    const row = account(1)
    row.schedulable = false
    row.extra = {
      codex_5h_used_percent: 100,
      codex_5h_reset_at: '2099-01-01T00:00:00Z'
    }
    const { refresh, wrapper, changed } = setup([row], '5h_exhausted')
    post.mockResolvedValue({
      data: [{
        id: 1,
        extra: {
          codex_5h_used_percent: 5,
          codex_5h_reset_at: null,
          codex_5h_reset_after_seconds: null
        }
      }]
    })

    await refresh.refreshNow()
    expect(changed).toHaveBeenCalledOnce()
    await refresh.refreshNow()
    expect(changed).toHaveBeenCalledOnce()
    expect(row.schedulable).toBe(false)
    wrapper.unmount()
  })

  it('rechecks a filtered row once when its window expires without a new sample', async () => {
    const row = account(1)
    row.schedulable = false
    row.extra = { codex_7d_used_percent: 100, codex_7d_reset_at: new Date(Date.now() + 10_000).toISOString() }
    const { refresh, wrapper, changed } = setup([row], '7d_exhausted')
    post.mockResolvedValue({ data: [{ id: row.id, extra: row.extra }] })
    await refresh.refreshNow()
    expect(changed).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(changed).toHaveBeenCalledOnce()
    wrapper.unmount()
  })

  it('does not apply replies after replacing a row, changing identity or switching admin', async () => {
    const rows = [account(1), account(2)]
    const { refresh, admin, wrapper } = setup(rows)
    const reply = deferBatch()
    const pending = refresh.refreshNow()
    rows[0] = account(1)
    rows[1].proxy_id = 9
    reply([sample(1, 'old'), sample(2, 'old')])
    await pending
    expect(rows.map(row => row.extra)).toEqual([{}, {}])
    const later = deferBatch()
    const oldSession = refresh.refreshNow()
    admin.value++
    expect(post.mock.calls[1][2].signal.aborted).toBe(true)
    later([sample(1, 'old')])
    await oldSession
    expect(rows[0].extra).toEqual({})
    wrapper.unmount()
  })

  it('aborts on hide, refreshes on return and ignores the abandoned timer', async () => {
    const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    const row = account(1)
    const { refresh, wrapper } = setup([row])
    const reply = deferBatch()
    const pending = refresh.refreshNow()
    hidden.mockReturnValue(true)
    document.dispatchEvent(new Event('visibilitychange'))
    expect(post.mock.calls[0][2].signal.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(60_000)
    expect(post).toHaveBeenCalledTimes(1)
    hidden.mockReturnValue(false)
    post.mockResolvedValue({ data: [sample(1, 'new')] })
    document.dispatchEvent(new Event('visibilitychange'))
    reply([sample(1, 'old')])
    await pending
    await vi.advanceTimersByTimeAsync(30_000)
    expect(row.extra?.codex_usage_updated_at).toBe('new')
    expect(post).toHaveBeenCalledTimes(3)
    wrapper.unmount()
  })

  it('waits for a new upstream observation after reauthorization, not local cost stats', async () => {
    const row = account(1)
    row.extra = sample(1, 'before').extra
    const { refresh, wrapper } = setup([row, account(2)])
    refresh.afterGrant(row)
    post.mockResolvedValueOnce({ data: [{ ...sample(1, 'before'), five_hour: { window_stats: { requests: 1 } } }] })
    post.mockResolvedValue({ data: [sample(1, 'after')] })
    await vi.advanceTimersByTimeAsync(10_000)
    expect(post).toHaveBeenCalledTimes(2)
    expect(post.mock.calls[0][1].account_ids).toEqual([1, 2])
    expect(post.mock.calls[1][1].account_ids).toEqual([1])
    expect(row.extra?.codex_usage_updated_at).toBe('after')
    await vi.advanceTimersByTimeAsync(29_999)
    expect(post).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1)
    expect(post).toHaveBeenCalledTimes(3)
    wrapper.unmount()
  })

  it('reverts to 30s after two minutes without an upstream sample on a new account', async () => {
    const rows = [account(1)]
    const { refresh, wrapper } = setup(rows)
    refresh.afterGrant()
    rows.push(account(2))
    post.mockResolvedValue({ data: [{ id: 2, extra: {}, five_hour: { window_stats: { requests: 2 } } }] })
    await vi.advanceTimersByTimeAsync(120_000)
    expect(post).toHaveBeenCalledTimes(24)
    await vi.advanceTimersByTimeAsync(29_999)
    expect(post).toHaveBeenCalledTimes(24)
    await vi.advanceTimersByTimeAsync(1)
    expect(post).toHaveBeenCalledTimes(25)
    wrapper.unmount()
  })
})
