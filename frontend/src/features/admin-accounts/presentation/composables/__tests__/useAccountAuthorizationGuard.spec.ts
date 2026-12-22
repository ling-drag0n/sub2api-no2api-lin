import { flushPromises } from '@vue/test-utils'
import { effectScope, nextTick, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
}))

vi.mock('@/features/admin-authorization-guard/authorizationGuardAccounts', () => ({
  isAuthorizationGuardAccount: (account: { platform?: string; type?: string }) =>
    account.platform === 'openai' && account.type === 'oauth',
  listAuthorizationGuardAccounts: mocks.list,
}))

import { useAccountAuthorizationGuard } from '../useAccountAuthorizationGuard'

const openAI = (id: number): Account => ({
  id,
  name: `Account ${id}`,
  platform: 'openai',
  type: 'oauth',
  proxy_id: null,
} as Account)

const gemini = (id: number): Account => ({
  id,
  name: `Gemini ${id}`,
  platform: 'gemini',
  type: 'oauth',
  proxy_id: null,
} as Account)

function registration(accountId: number, status: string = 'succeeded') {
  return {
    id: `registration-${accountId}`,
    account_id: accountId,
    email: `${accountId}@fixture.test`,
    name: `Account ${accountId}`,
    enabled: true,
    auto_recover: true,
    revision: 1,
    last_job: {
      id: `job-${accountId}`,
      registration_id: `registration-${accountId}`,
      account_id: accountId,
      kind: 'authorize',
      trigger: 'manual',
      status,
      stage: status === 'succeeded' ? 'done' : 'authorize',
      attempt: 1,
      next_run_at: '',
      resumed: false,
      can_cancel: status === 'queued',
      created_at: '',
      updated_at: '',
    },
  }
}

describe('useAccountAuthorizationGuard', () => {
  let scope: ReturnType<typeof effectScope>

  beforeEach(() => {
    vi.useFakeTimers()
    vi.resetAllMocks()
    Object.defineProperty(document, 'hidden', { value: false, configurable: true })
  })

  afterEach(() => {
    scope?.stop()
    vi.useRealTimers()
  })

  function setup(initialAccounts: Account[] = [openAI(1), openAI(2), gemini(99)]) {
    const accounts = ref(initialAccounts)
    const adminID = ref<number | null>(7)
    const dialogOpen = ref(false)
    let guard!: ReturnType<typeof useAccountAuthorizationGuard>
    scope = effectScope()
    scope.run(() => {
      guard = useAccountAuthorizationGuard({
        getAccounts: () => accounts.value,
        getAdminID: () => adminID.value,
        isDialogOpen: () => dialogOpen.value,
      })
    })
    return { accounts, adminID, dialogOpen, guard }
  }

  it('loads the current page in one batch and indexes registrations by account id', async () => {
    mocks.list.mockResolvedValueOnce([registration(2), registration(1)])
    const { guard } = setup()
    await flushPromises()
    expect(mocks.list).toHaveBeenCalledTimes(1)
    expect(mocks.list.mock.calls[0][0]).toEqual([1, 2])
    expect(mocks.list.mock.calls[0][1]).toBeInstanceOf(AbortSignal)
    expect(guard.registrations.value.get(1)?.id).toBe('registration-1')
    expect(guard.registrations.value.get(2)?.id).toBe('registration-2')
    expect(guard.registrations.value.has(99)).toBe(false)
  })

  it('polls active jobs every two seconds', async () => {
    mocks.list
      .mockResolvedValueOnce([registration(1, 'running')])
      .mockResolvedValueOnce([registration(1, 'succeeded')])
    const { guard } = setup([openAI(1)])
    await flushPromises()
    expect(mocks.list).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1_999)
    expect(mocks.list).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1)
    await flushPromises()
    expect(mocks.list).toHaveBeenCalledTimes(2)
    expect(guard.registrations.value.get(1)?.last_job?.status).toBe('succeeded')
  })

  it('keeps polling suspended while the reauthorization dialog is open', async () => {
    mocks.list
      .mockResolvedValueOnce([registration(1, 'running')])
      .mockResolvedValueOnce([registration(1, 'succeeded')])
    const { dialogOpen } = setup([openAI(1)])
    await flushPromises()
    dialogOpen.value = true
    await vi.advanceTimersByTimeAsync(2_000)
    expect(mocks.list).toHaveBeenCalledTimes(1)
    dialogOpen.value = false
    await vi.advanceTimersByTimeAsync(2_000)
    await flushPromises()
    expect(mocks.list).toHaveBeenCalledTimes(2)
  })

  it('clears the old map immediately when the administrator changes', async () => {
    mocks.list
      .mockResolvedValueOnce([registration(1)])
      .mockReturnValueOnce(new Promise<unknown[]>(() => {}))
    const { adminID, guard } = setup([openAI(1)])
    await flushPromises()
    expect(guard.registrations.value.has(1)).toBe(true)
    adminID.value = 8
    await nextTick()
    expect(guard.registrations.value.size).toBe(0)
    await flushPromises()
    expect(mocks.list).toHaveBeenCalledTimes(2)
  })

  it('aborts an obsolete batch request and ignores its late response', async () => {
    let resolveOld!: (rows: unknown[]) => void
    const oldPromise = new Promise<unknown[]>(resolve => { resolveOld = resolve })
    mocks.list
      .mockReturnValueOnce(oldPromise)
      .mockResolvedValueOnce([registration(2)])
    const { accounts, guard } = setup([openAI(1)])
    await flushPromises()
    const oldSignal = mocks.list.mock.calls[0][1] as AbortSignal
    accounts.value = [openAI(2)]
    await nextTick()
    await flushPromises()
    expect(oldSignal.aborted).toBe(true)
    expect(guard.registrations.value.has(2)).toBe(true)
    resolveOld([registration(1)])
    await flushPromises()
    expect(guard.registrations.value.has(1)).toBe(false)
    expect(guard.registrations.value.has(2)).toBe(true)
  })

  it('does not update state after the composable scope is disposed', async () => {
    let resolve!: (rows: unknown[]) => void
    mocks.list.mockReturnValueOnce(new Promise<unknown[]>(done => { resolve = done }))
    const { guard } = setup([openAI(1)])
    scope.stop()
    resolve([registration(1)])
    await flushPromises()
    expect(guard.registrations.value.size).toBe(0)
  })
})
