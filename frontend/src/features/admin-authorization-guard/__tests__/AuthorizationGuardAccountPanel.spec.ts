import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type {
  AuthorizationGuardJob,
  AuthorizationGuardRegistration,
} from '../data/datasources/authorizationGuardQueries'
import type { AuthorizationGuardAccount } from '../authorizationGuardAccountSupport'

const mocks = vi.hoisted(() => ({
  listRegistrations: vi.fn(),
  importAuthorizationGuard: vi.fn(),
  retryRegistration: vi.fn(),
  cancelJob: vi.fn(),
}))

vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({
    t: (key: string) => ({
      'common.loading': 'Loading',
      'common.retry': 'Retry',
      'admin.authorizationGuard.accountNotRegistered': 'Not registered',
      'admin.authorizationGuard.accountReady': 'Ready',
      'admin.authorizationGuard.accountOperationFailed': 'Operation failed',
      'admin.authorizationGuard.registrationDisabled': 'Disabled',
      'admin.authorizationGuard.accountCredentialsHint': 'Credentials hint',
      'admin.authorizationGuard.email': 'Email',
      'admin.authorizationGuard.password': 'Password',
      'admin.authorizationGuard.totpSecret': 'TOTP secret',
      'admin.authorizationGuard.totpSecretHint': 'TOTP hint',
      'admin.authorizationGuard.startImport': 'Start authorization',
      'admin.authorizationGuard.importing': 'Authorizing',
      'admin.authorizationGuard.accountAuthorize': 'Authorize now',
      'admin.authorizationGuard.cancelTask': 'Cancel authorization',
      'admin.authorizationGuard.cancelPending': 'Request cancellation again',
      'admin.authorizationGuard.cancelling': 'Cancelling',
      'admin.authorizationGuard.syncing': 'Syncing',
      'admin.authorizationGuard.title': 'Authorization guard',
      'admin.authorizationGuard.jobStatus.queued': 'Queued',
      'admin.authorizationGuard.jobStatus.running': 'Running',
      'admin.authorizationGuard.jobStatus.succeeded': 'Succeeded',
      'admin.authorizationGuard.jobStatus.action_required': 'Action required',
      'admin.authorizationGuard.jobStatus.cancelled': 'Cancelled',
      'admin.authorizationGuard.accountGuardStatus': 'Authorization guard status',
      'admin.authorizationGuard.reasonCodes.token_revoked': 'Token revoked',
      'admin.authorizationGuard.reasonCodes.authorization_failed': 'Authorization failed',
      'admin.authorizationGuard.reasonCodes.email_otp_required': 'Email OTP required',
      'admin.authorizationGuard.reasonCodes.external_cancel_pending': 'External cancellation pending',
    }[key] || key),
  }),
}))

vi.mock('../data/datasources/authorizationGuardQueries', async importOriginal => ({
  ...await importOriginal<typeof import('../data/datasources/authorizationGuardQueries')>(),
  listAuthorizationGuardRegistrations: mocks.listRegistrations,
  importAuthorizationGuard: mocks.importAuthorizationGuard,
  retryAuthorizationGuardRegistration: mocks.retryRegistration,
  cancelAuthorizationGuardJob: mocks.cancelJob,
}))

import AuthorizationGuardAccountPanel from '../presentation/widgets/AuthorizationGuardAccountPanel.vue'

const account: AuthorizationGuardAccount = {
  id: 17,
  name: 'Fixture account',
  platform: 'openai',
  type: 'oauth',
  parent_account_id: null,
  credentials: {
    email: 'fixture@example.test',
    chatgpt_account_id: 'workspace-fixture',
    proxy_id: 9,
    concurrency: 4,
  },
}

const secondAccount: AuthorizationGuardAccount = {
  ...account,
  id: 18,
  name: 'Second account',
  credentials: { ...account.credentials, email: 'second@example.test', chatgpt_account_id: 'workspace-second' },
}

function job(overrides: Partial<AuthorizationGuardJob> = {}): AuthorizationGuardJob {
  return {
    id: 'job-1',
    registration_id: 'registration-1',
    account_id: account.id,
    kind: 'authorize',
    trigger: 'manual',
    status: 'action_required',
    stage: 'authorize',
    reason: 'authorization_failed',
    attempt: 1,
    next_run_at: '2026-12-23T00:00:00Z',
    resumed: false,
    can_cancel: false,
    created_at: '2026-12-23T00:00:00Z',
    updated_at: '2026-12-23T00:00:00Z',
    ...overrides,
  }
}

function registration(overrides: Partial<AuthorizationGuardRegistration> = {}): AuthorizationGuardRegistration {
  return {
    id: 'registration-1',
    account_id: account.id,
    email: 'fixture@example.test',
    name: account.name,
    enabled: true,
    auto_recover: true,
    revision: 1,
    expected_workspace_id: 'workspace-fixture',
    last_job: null,
    created_at: '2026-12-23T00:00:00Z',
    updated_at: '2026-12-23T00:00:00Z',
    ...overrides,
  }
}

function response(items: AuthorizationGuardRegistration[]) {
  return { items, total: items.length, page: 1, page_size: 100 }
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}

function mountPanel(value: AuthorizationGuardAccount = account) {
  return mount(AuthorizationGuardAccountPanel, { props: { account: value } })
}

async function mountLoaded(value: AuthorizationGuardAccount = account) {
  const wrapper = mountPanel(value)
  await flushPromises()
  return wrapper
}

afterEach(() => {
  vi.useRealTimers()
})

describe('AuthorizationGuardAccountPanel', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    mocks.listRegistrations.mockResolvedValue(response([]))
  })

  it('shows the current revocation until a new authorization starts', async () => {
    mocks.listRegistrations.mockResolvedValue(response([registration({
      last_reason: 'token_revoked',
      last_job: job({ status: 'succeeded', stage: 'done', reason: 'completed' }),
    })]))
    const wrapper = await mountLoaded()
    expect(wrapper.text()).toContain('Authorization guard status')
    expect(wrapper.text()).toContain('Token revoked')
    expect(wrapper.text()).not.toContain('Succeeded')

    mocks.retryRegistration.mockResolvedValue(job({ status: 'queued', reason: undefined }))
    await wrapper.get('[data-testid="guard-account-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('Queued')
    expect(wrapper.text()).not.toContain('Token revoked')
    wrapper.unmount()
  })

  it('retries an existing registration without importing or changing account settings', async () => {
    const existing = registration({ last_job: job({ status: 'action_required', can_cancel: false }) })
    mocks.listRegistrations.mockResolvedValue(response([existing]))
    const nextJob = job({ status: 'queued', can_cancel: true })
    mocks.retryRegistration.mockResolvedValue(nextJob)
    const originalCredentials = JSON.parse(JSON.stringify(account.credentials))

    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-retry"]').trigger('click')
    await flushPromises()

    expect(mocks.retryRegistration).toHaveBeenCalledWith(existing.id)
    expect(mocks.importAuthorizationGuard).not.toHaveBeenCalled()
    expect(account.credentials).toEqual(originalCredentials)
    expect(wrapper.emitted('changed')).toHaveLength(1)
    wrapper.unmount()
  })

  it('binds an unregistered import to the account and its existing workspace', async () => {
    mocks.importAuthorizationGuard.mockResolvedValue({
      items: [{
        index: 0,
        registration: registration(),
        job: job({ status: 'queued', can_cancel: true }),
      }],
    })
    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-email"]').setValue('User@Example.Test')
    await wrapper.get('[data-testid="guard-account-password"]').setValue('fixture-password')
    await wrapper.get('[data-testid="guard-account-totp"]').setValue('JBSWY3DPEHPK3PXP')
    await wrapper.get('[data-testid="guard-account-submit"]').trigger('click')
    await flushPromises()

    const [request] = mocks.importAuthorizationGuard.mock.calls[0]!
    expect(request.entries[0]).toMatchObject({
      email: 'user@example.test',
      password: 'fixture-password',
      totp_secret: 'JBSWY3DPEHPK3PXP',
      account_id: account.id,
      expected_workspace_id: 'workspace-fixture',
      name: account.name,
    })
    expect(request.client_request_id).toEqual(expect.any(String))
    wrapper.unmount()
  })

  it('submits password plus inbox without requiring a TOTP secret', async () => {
    mocks.importAuthorizationGuard.mockResolvedValue({
      items: [{ index: 0, registration: registration(), job: job({ status: 'queued', can_cancel: true }) }],
    })
    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-password"]').setValue('fixture-password')
    await wrapper.get('[data-testid="guard-account-inbox-url"]').setValue('https://mail.example.test/inbox')
    await wrapper.get('[data-testid="guard-account-submit"]').trigger('click')
    await flushPromises()

    const [request] = mocks.importAuthorizationGuard.mock.calls[0]!
    expect(request.entries[0]).toMatchObject({
      password: 'fixture-password',
      totp_secret: '',
      inbox_url: 'https://mail.example.test/inbox',
      account_id: account.id,
    })
    expect(request.entries[0]).not.toHaveProperty('oauth_profile')
    wrapper.unmount()
  })

  it('submits email OTP with an inbox and no password', async () => {
    mocks.importAuthorizationGuard.mockResolvedValue({
      items: [{ index: 0, registration: registration(), job: job({ status: 'queued', can_cancel: true }) }],
    })
    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-inbox-url"]').setValue('https://mail.example.test/inbox')
    await wrapper.get('[data-testid="guard-account-submit"]').trigger('click')
    await flushPromises()

    const [request] = mocks.importAuthorizationGuard.mock.calls[0]!
    expect(request.entries[0]).toMatchObject({
      email: 'fixture@example.test',
      password: '',
      totp_secret: '',
      inbox_url: 'https://mail.example.test/inbox',
      account_id: account.id,
    })
    expect(request.entries[0]).not.toHaveProperty('oauth_profile')
    wrapper.unmount()
  })

  it('emits changed for a queued import but not completed', async () => {
    mocks.importAuthorizationGuard.mockResolvedValue({
      items: [{ index: 0, registration: registration(), job: job({ status: 'queued', can_cancel: true }) }],
    })
    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-password"]').setValue('fixture-password')
    await wrapper.get('[data-testid="guard-account-totp"]').setValue('JBSWY3DPEHPK3PXP')
    await wrapper.get('[data-testid="guard-account-submit"]').trigger('click')
    await flushPromises()

    expect(wrapper.emitted('changed')).toHaveLength(1)
    expect(wrapper.emitted('completed')).toBeUndefined()
    wrapper.unmount()
  })

  it('prioritizes cancellation for an action-required job with a cancel handle', async () => {
    const pending = job({ status: 'action_required', can_cancel: true, reason: 'email_otp_required' })
    mocks.listRegistrations.mockResolvedValue(response([registration({ last_job: pending })]))
    const wrapper = await mountLoaded()
    expect(wrapper.find('[data-testid="guard-account-cancel"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="guard-account-retry"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('Email OTP required')
    wrapper.unmount()
  })

  it('only offers another cancellation for an external cancellation pending job', async () => {
    const pending = job({ status: 'cancelled', reason: 'external_cancel_pending', can_cancel: true })
    mocks.listRegistrations.mockResolvedValue(response([registration({ last_job: pending })]))
    mocks.cancelJob.mockResolvedValue({ ...pending, can_cancel: false, reason: 'cancelled' })
    const wrapper = await mountLoaded()

    expect(wrapper.find('[data-testid="guard-account-cancel"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="guard-account-retry"]').exists()).toBe(false)
    await wrapper.get('[data-testid="guard-account-cancel"]').trigger('click')
    await flushPromises()
    expect(mocks.cancelJob).toHaveBeenCalledWith(pending.id)
    wrapper.unmount()
  })

  it('keeps a disabled registration actionable when an external cancellation is pending', async () => {
    const pending = job({ status: 'cancelled', reason: 'external_cancel_pending', can_cancel: true })
    mocks.listRegistrations.mockResolvedValue(response([registration({ enabled: false, last_job: pending })]))
    mocks.cancelJob.mockResolvedValue({ ...pending, can_cancel: false, reason: 'cancelled' })
    const wrapper = await mountLoaded()

    expect(wrapper.find('[data-testid="guard-account-cancel"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="guard-account-retry"]').exists()).toBe(false)
    await wrapper.get('[data-testid="guard-account-cancel"]').trigger('click')
    await flushPromises()
    expect(mocks.cancelJob).toHaveBeenCalledWith(pending.id)
    wrapper.unmount()
  })

  it('does not show cancel or retry while a job is synchronizing', async () => {
    const syncing = job({ status: 'running', stage: 'sync', can_cancel: true })
    mocks.listRegistrations.mockResolvedValue(response([registration({ last_job: syncing })]))
    const wrapper = await mountLoaded()

    expect(wrapper.text()).toContain('Syncing')
    expect(wrapper.find('[data-testid="guard-account-cancel"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="guard-account-retry"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('does not treat a registration query failure as an unregistered account', async () => {
    mocks.listRegistrations.mockRejectedValueOnce(new Error('fixture query failure'))
    const wrapper = await mountLoaded()

    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="guard-account-reload"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="guard-account-email"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('emits completed exactly once when an observed active job succeeds', async () => {
    vi.useFakeTimers()
    const active = job({ status: 'running', stage: 'authorize', can_cancel: true })
    const done = job({ status: 'succeeded', stage: 'done', can_cancel: false, reason: 'completed' })
    mocks.listRegistrations
      .mockResolvedValueOnce(response([registration({ last_job: active })]))
      .mockResolvedValueOnce(response([registration({ last_job: done })]))
    const wrapper = mountPanel()
    await flushPromises()

    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(wrapper.emitted('changed')).toHaveLength(1)
    expect(wrapper.emitted('completed')).toHaveLength(1)

    await vi.advanceTimersByTimeAsync(4000)
    await flushPromises()
    expect(wrapper.emitted('completed')).toHaveLength(1)
    expect(mocks.listRegistrations).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('does not emit completed for a historical succeeded job loaded initially', async () => {
    mocks.listRegistrations.mockResolvedValue(response([
      registration({ last_job: job({ status: 'succeeded', stage: 'done', reason: 'completed' }) }),
    ]))
    const wrapper = await mountLoaded()

    expect(wrapper.emitted('changed')).toBeUndefined()
    expect(wrapper.emitted('completed')).toBeUndefined()
    wrapper.unmount()
  })

  it('clears a transient polling error after the next successful read', async () => {
    vi.useFakeTimers()
    const active = response([registration({ last_job: job({ status: 'running', can_cancel: true }) })])
    mocks.listRegistrations
      .mockResolvedValueOnce(active)
      .mockRejectedValueOnce(new Error('temporary fixture failure'))
      .mockResolvedValue(active)
    const wrapper = await mountLoaded()
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('ignores a late submit result after switching to another account', async () => {
    const pending = deferred<{ items: Array<{ index: number; registration: AuthorizationGuardRegistration; job: AuthorizationGuardJob }> }>()
    mocks.importAuthorizationGuard.mockReturnValueOnce(pending.promise)
    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-password"]').setValue('fixture-password')
    await wrapper.get('[data-testid="guard-account-totp"]').setValue('JBSWY3DPEHPK3PXP')
    await wrapper.get('[data-testid="guard-account-submit"]').trigger('click')

    await wrapper.setProps({ account: secondAccount })
    await flushPromises()
    pending.resolve({ items: [{ index: 0, registration: registration(), job: job({ status: 'queued' }) }] })
    await flushPromises()

    expect(wrapper.emitted('changed')).toBeUndefined()
    expect(wrapper.emitted('completed')).toBeUndefined()
    expect(wrapper.find('[data-testid="guard-account-email"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="guard-account-email"]').element).toHaveProperty('value', 'second@example.test')
    wrapper.unmount()
  })

  it('ignores a late retry result after switching to another account', async () => {
    const existing = registration({ last_job: job({ status: 'action_required', can_cancel: false }) })
    mocks.listRegistrations.mockResolvedValueOnce(response([existing])).mockResolvedValue(response([]))
    const pending = deferred<AuthorizationGuardJob>()
    mocks.retryRegistration.mockReturnValueOnce(pending.promise)
    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-retry"]').trigger('click')

    await wrapper.setProps({ account: secondAccount })
    await flushPromises()
    pending.resolve(job({ status: 'queued' }))
    await flushPromises()

    expect(wrapper.emitted('changed')).toBeUndefined()
    expect(wrapper.find('[data-testid="guard-account-email"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('ignores a late cancel result after the panel is unmounted', async () => {
    const pendingJob = job({ status: 'running', stage: 'authorize', can_cancel: true })
    mocks.listRegistrations.mockResolvedValue(response([registration({ last_job: pendingJob })]))
    const pending = deferred<AuthorizationGuardJob>()
    mocks.cancelJob.mockReturnValueOnce(pending.promise)
    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-cancel"]').trigger('click')
    wrapper.unmount()
    pending.resolve({ ...pendingJob, status: 'cancelled', can_cancel: false })
    await flushPromises()

    expect(wrapper.emitted('changed')).toBeUndefined()
    expect(wrapper.emitted('completed')).toBeUndefined()
  })

  it('reuses a client request ID for an unknown failure, then resets it after input changes', async () => {
    mocks.importAuthorizationGuard
      .mockRejectedValueOnce(new Error('fixture timeout'))
      .mockRejectedValueOnce(new Error('fixture timeout'))
      .mockResolvedValueOnce({ items: [{ index: 0, registration: registration(), job: job({ status: 'queued' }) }] })
    const wrapper = await mountLoaded()
    await wrapper.get('[data-testid="guard-account-password"]').setValue('fixture-password')
    await wrapper.get('[data-testid="guard-account-totp"]').setValue('JBSWY3DPEHPK3PXP')

    await wrapper.get('[data-testid="guard-account-submit"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="guard-account-submit"]').trigger('click')
    await flushPromises()
    const firstID = mocks.importAuthorizationGuard.mock.calls[0]![0].client_request_id
    const secondID = mocks.importAuthorizationGuard.mock.calls[1]![0].client_request_id
    expect(secondID).toBe(firstID)

    await wrapper.get('[data-testid="guard-account-password"]').setValue('changed-password')
    await wrapper.get('[data-testid="guard-account-submit"]').trigger('click')
    await flushPromises()
    const thirdID = mocks.importAuthorizationGuard.mock.calls[2]![0].client_request_id
    expect(thirdID).not.toBe(firstID)
    wrapper.unmount()
  })

})
