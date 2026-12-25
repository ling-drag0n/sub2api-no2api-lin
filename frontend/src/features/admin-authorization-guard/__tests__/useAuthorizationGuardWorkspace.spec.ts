import { effectScope, nextTick, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AuthorizationGuardSettings } from '../data/datasources/authorizationGuardQueries'

const { getSettings, listRegistrations, saveSettings, retryRegistration, inspectRegistration, cancelJob, importGuard } = vi.hoisted(() => ({
  getSettings: vi.fn(), listRegistrations: vi.fn(), saveSettings: vi.fn(),
  retryRegistration: vi.fn(), inspectRegistration: vi.fn(), cancelJob: vi.fn(), importGuard: vi.fn(),
}))
vi.mock('../data/datasources/authorizationGuardQueries', () => ({
  getAuthorizationGuardSettings: getSettings,
  listAuthorizationGuardRegistrations: listRegistrations,
  updateAuthorizationGuardSettings: saveSettings,
  retryAuthorizationGuardRegistration: retryRegistration,
  inspectAuthorizationGuardRegistration: inspectRegistration,
  cancelAuthorizationGuardJob: cancelJob,
  updateAuthorizationGuardRegistration: vi.fn(),
}))
vi.mock('../authorizationGuardImport', () => ({ importAuthorizationGuard: importGuard }))

import { useAuthorizationGuardWorkspace } from '../presentation/composables/useAuthorizationGuardWorkspace'

const settings: AuthorizationGuardSettings = {
  version: 1, enabled: true, endpoint_url: 'https://auth.example.com/api/relogin',
  allow_private: false, auto_recover: true, inspection_enabled: false, interval_minutes: 30,
  concurrency: 2, max_attempts: 3, has_key: true, encryption_ready: true,
}
let scope: ReturnType<typeof effectScope>
function workspace() {
  scope = effectScope()
  return scope.run(() => useAuthorizationGuardWorkspace(ref(false)))!
}

describe('useAuthorizationGuardWorkspace', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    getSettings.mockResolvedValue(settings)
    listRegistrations.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
  })
  afterEach(() => {
    scope?.stop()
    vi.useRealTimers()
  })

  it('clears failed save state on success and preserves the URL-change key requirement', async () => {
    const state = workspace()
    saveSettings.mockRejectedValueOnce({ reason: 'service_key_required' })
    await expect(state.saveSettings(settings)).resolves.toBeNull()
    expect(state.settingsError.value).toBe('service_key_required')
    saveSettings.mockResolvedValueOnce(settings)
    await state.saveSettings(settings)
    expect(state.settingsError.value).toBe('')
    expect(state.settings.value).toEqual(settings)
  })

  it('does not let an older settings request overwrite a saved result', async () => {
    let resolveLoad!: (value: AuthorizationGuardSettings) => void
    getSettings.mockImplementationOnce(() => new Promise<AuthorizationGuardSettings>(resolve => {
      resolveLoad = resolve
    }))
    const state = workspace()
    const loading = state.loadSettings()
    const saved = { ...settings, version: 2, endpoint_url: 'https://new.example.com/relogin' }
    saveSettings.mockResolvedValueOnce(saved)

    await expect(state.saveSettings(saved)).resolves.toEqual(saved)
    resolveLoad({ ...settings, endpoint_url: 'https://old.example.com/relogin' })
    await loading

    expect(state.settings.value).toEqual(saved)
  })

  it('does not start a settings request while save is in progress', async () => {
    let resolveSave!: (value: AuthorizationGuardSettings) => void
    saveSettings.mockImplementationOnce(() => new Promise<AuthorizationGuardSettings>(resolve => {
      resolveSave = resolve
    }))
    const state = workspace()
    const saved = { ...settings, version: 2, endpoint_url: 'https://new.example.com/relogin' }
    const saving = state.saveSettings(saved)

    await state.loadSettings()
    expect(getSettings).not.toHaveBeenCalled()

    resolveSave(saved)
    await saving

    expect(state.settings.value).toEqual(saved)
  })

  it('ignores a settings response after the composable scope is disposed', async () => {
    let resolveLoad!: (value: AuthorizationGuardSettings) => void
    getSettings.mockImplementationOnce(() => new Promise<AuthorizationGuardSettings>(resolve => {
      resolveLoad = resolve
    }))
    const state = workspace()
    const loading = state.loadSettings()

    scope.stop()
    resolveLoad(settings)
    await loading

    expect(state.settings.value).toBeNull()
    expect(state.settingsError.value).toBe('')
  })

  it('returns operation errors to the page instead of rejecting event handlers', async () => {
    const state = workspace()
    const registration = { id: 'reg-1' } as Parameters<typeof state.retry>[0]
    retryRegistration.mockRejectedValueOnce(new Error('SECRET'))
    await expect(state.retry(registration)).resolves.toBeNull()
    expect(state.operationError.value).toBe('operationFailed')
    inspectRegistration.mockResolvedValueOnce({ accepted: true })
    await state.inspect(registration)
    expect(state.operationError.value).toBe('')
    expect(listRegistrations).toHaveBeenCalledTimes(1)
  })

  it('prevents duplicate cancel requests while keeping the job loading state local', async () => {
    const state = workspace()
    const job = {
      id: 'job-1', status: 'cancelled', stage: 'authorize', reason: 'external_cancel_pending',
      can_cancel: true, resumed: false,
    } as Parameters<typeof state.cancel>[0]
    let resolveCancel!: (value: typeof job) => void
    cancelJob.mockImplementationOnce(() => new Promise(resolve => { resolveCancel = resolve }))

    const first = state.cancel(job)
    const second = state.cancel(job)
    expect(cancelJob).toHaveBeenCalledTimes(1)
    expect(state.isCancelling('job-1')).toBe(true)
    await expect(second).resolves.toBeNull()

    resolveCancel({ ...job, can_cancel: false, reason: 'cancelled' })
    await first
    expect(state.isCancelling('job-1')).toBe(false)
  })

  it('polls idle registrations every 15 seconds so backend-created jobs become visible', async () => {
    vi.useFakeTimers()
    listRegistrations
      .mockResolvedValueOnce({ items: [], total: 0, page: 1, page_size: 20 })
      .mockResolvedValueOnce({
        items: [{ id: 'reg-1', last_job: { id: 'job-1', status: 'running' } }],
        total: 1, page: 1, page_size: 20,
      })
    const state = workspace()
    await state.loadRegistrations()
    expect(listRegistrations).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(14_999)
    expect(listRegistrations).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1)
    await nextTick()
    expect(listRegistrations).toHaveBeenCalledTimes(2)
    expect(state.hasActiveJobs.value).toBe(true)
  })

  it('uses the 2-second interval for active jobs and returns to 15 seconds after completion', async () => {
    vi.useFakeTimers()
    listRegistrations
      .mockResolvedValueOnce({
        items: [{ id: 'reg-1', last_job: { id: 'job-1', status: 'running' } }],
        total: 1, page: 1, page_size: 20,
      })
      .mockResolvedValueOnce({
        items: [{ id: 'reg-1', last_job: { id: 'job-1', status: 'succeeded' } }],
        total: 1, page: 1, page_size: 20,
      })
      .mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    const state = workspace()
    await state.loadRegistrations()
    await vi.advanceTimersByTimeAsync(1_999)
    expect(listRegistrations).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1)
    await nextTick()
    expect(listRegistrations).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(14_999)
    expect(listRegistrations).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1)
    expect(listRegistrations).toHaveBeenCalledTimes(3)
  })

  it('stops polling after the composable scope is disposed', async () => {
    vi.useFakeTimers()
    const state = workspace()
    await state.loadRegistrations()
    scope.stop()
    await vi.advanceTimersByTimeAsync(15_000)
    expect(listRegistrations).toHaveBeenCalledTimes(1)
  })

  it('preserves rows and page when a background refresh fails, then updates in place', async () => {
    vi.useFakeTimers()
    const items = [{ id: 'reg-1', last_job: { id: 'job-1', status: 'running' } }]
    listRegistrations.mockResolvedValueOnce({ items, total: 45, page: 2, page_size: 20 })
    const state = workspace()
    state.query.value = { search: 'alice' }
    await state.loadRegistrations(2)
    listRegistrations.mockRejectedValueOnce(new Error('temporary disconnect'))
    await vi.advanceTimersByTimeAsync(2_000)
    expect(state.registrations.value).toEqual(items)
    expect(state.total.value).toBe(45)
    expect(state.page.value).toBe(2)
    expect(state.error.value).toBe('')
    expect(state.loading.value).toBe(false)
    const next = [{ id: 'reg-1', last_job: { id: 'job-1', status: 'succeeded' } }]
    listRegistrations.mockResolvedValueOnce({ items: next, total: 45, page: 2, page_size: 20 })
    await vi.advanceTimersByTimeAsync(2_000)
    expect(state.registrations.value).toEqual(next)
    expect(listRegistrations).toHaveBeenLastCalledWith(
      { search: 'alice', page: 2, page_size: 20 }, expect.any(AbortSignal),
    )
  })

  it('does not overlap background reads or let a late poll undo a user query', async () => {
    vi.useFakeTimers()
    listRegistrations.mockResolvedValueOnce({
      items: [{ id: 'reg-1', last_job: { id: 'job-1', status: 'running' } }],
      total: 1, page: 1, page_size: 20,
    })
    const state = workspace()
    await state.loadRegistrations()
    let finishPoll!: (value: unknown) => void
    listRegistrations.mockImplementationOnce(() => new Promise(resolve => { finishPoll = resolve }))
    await vi.advanceTimersByTimeAsync(2_000)
    expect(state.loading.value).toBe(false)
    await vi.advanceTimersByTimeAsync(6_000)
    expect(listRegistrations).toHaveBeenCalledTimes(2)
    const signal = listRegistrations.mock.calls[1][1] as AbortSignal
    state.query.value = { search: 'new query' }
    listRegistrations.mockResolvedValueOnce({
      items: [{ id: 'reg-2' }], total: 1, page: 1, page_size: 20,
    })
    await state.loadRegistrations(1)
    expect(signal.aborted).toBe(true)
    finishPoll({ items: [{ id: 'reg-1' }], total: 1, page: 1, page_size: 20 })
    await vi.advanceTimersByTimeAsync(0)
    expect(state.registrations.value.map(item => item.id)).toEqual(['reg-2'])
  })

  it('shows accepted imports on the default first page instead of the previous filter', async () => {
    const state = workspace()
    state.query.value = { search: 'old', job_status: 'succeeded', sort_by: 'email', sort_order: 'asc' }
    state.page.value = 4
    importGuard.mockResolvedValueOnce({
      items: [{ index: 0, registration: { id: 'reg-new' }, job: { id: 'job-new' } }],
    })
    await state.importBatch({ client_request_id: 'new-import', entries: [], options: {} })
    expect(state.query.value).toEqual({})
    expect(listRegistrations).toHaveBeenLastCalledWith(
      { page: 1, page_size: 20 }, expect.any(AbortSignal),
    )
    expect(state.lastImport.value).toEqual({ success: 1, failed: 0 })
  })

  it('retains the query when every import entry is rejected', async () => {
    const state = workspace()
    state.query.value = { job_status: 'action_required' }
    importGuard.mockResolvedValueOnce({ items: [{ index: 0, reason: 'invalid_login' }] })
    await state.importBatch({ client_request_id: 'rejected-import', entries: [], options: {} })
    expect(state.query.value).toEqual({ job_status: 'action_required' })
  })
})
