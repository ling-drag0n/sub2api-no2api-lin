import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { getSettings, getRegistrations, importBatch, cancelJob, updateRegistrationMock } = vi.hoisted(() => ({
  getSettings: vi.fn(),
  getRegistrations: vi.fn(),
  importBatch: vi.fn(),
  cancelJob: vi.fn(),
  updateRegistrationMock: vi.fn(),
}))

vi.mock('@/common/widgets/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/core/utils/format', () => ({ formatDateTimeToMinute: (value: string) => value }))
vi.mock('@/core/networks/client', () => ({ apiClient: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({
    t: (key: string) => ({
      'admin.authorizationGuard.reasonCodes.inspection_failed': 'Inspection failed',
      'admin.authorizationGuard.reasonCodes.refresh_failed': 'Refresh failed',
      'admin.authorizationGuard.reasonCodes.account_disabled': 'Account disabled',
      'admin.authorizationGuard.reasonCodes.email_otp_required': 'Email verification code required',
      'admin.authorizationGuard.reasonCodes.external_cancel_pending': 'Cancellation awaiting external confirmation',
      'admin.authorizationGuard.reasonCodes.manual_pause_preserved': 'Original pause preserved',
      'admin.authorizationGuard.credentialsUpdatedResumed': 'Credentials updated and scheduling resumed',
      'admin.authorizationGuard.credentialsUpdatedPaused': 'Credentials updated; original pause preserved',
      'admin.authorizationGuard.credentialsUpdated': 'Credentials updated',
      'admin.authorizationGuard.jobStatus.succeeded': 'Completed',
    }[key] || key),
  }),
}))
vi.mock('../data/datasources/authorizationGuardQueries', async importOriginal => ({
  ...await importOriginal<typeof import('../data/datasources/authorizationGuardQueries')>(),
  getAuthorizationGuardSettings: getSettings,
  listAuthorizationGuardRegistrations: getRegistrations,
  cancelAuthorizationGuardJob: cancelJob,
  updateAuthorizationGuardRegistration: updateRegistrationMock,
}))
vi.mock('../authorizationGuardImport', async importOriginal => ({
  ...await importOriginal<typeof import('../authorizationGuardImport')>(),
  importAuthorizationGuard: importBatch,
}))

import AuthorizationGuardPage from '../presentation/pages/AuthorizationGuardPage.vue'

const settings = {
  version: 1, enabled: true, endpoint_url: 'https://auth.example.com/api/relogin',
  allow_private: false, auto_recover: true, inspection_enabled: false, interval_minutes: 30,
  concurrency: 2, max_attempts: 3, has_key: true, encryption_ready: true,
}

function mountPage() {
  return mount(AuthorizationGuardPage, {
    global: {
      stubs: {
        AppLayout: { template: '<main><slot /></main>' },
        Icon: true,
        BaseDialog: { props: ['show'], template: '<section v-if="show"><slot /></section>' },
        Pagination: true,
      },
    },
  })
}

describe('AuthorizationGuardPage', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    getSettings.mockResolvedValue(settings)
    getRegistrations.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
  })

  it('only renders external authorization settings, import and registrations', async () => {
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.find('[data-testid="diagnostics-panel"]').exists()).toBe(false)
    expect(wrapper.findComponent({ name: 'AuthorizationGuardImportPanel' }).exists()).toBe(true)
    expect(wrapper.text()).toContain('admin.authorizationGuard.registrationsTitle')
    wrapper.unmount()
  })

  it('uses fixed locale keys for settings and registration load failures', async () => {
    getSettings.mockRejectedValueOnce(new Error('private settings error'))
    getRegistrations.mockRejectedValueOnce(new Error('private list error'))
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.text()).toContain('admin.authorizationGuard.loadSettingsFailed')
    expect(wrapper.text()).toContain('admin.authorizationGuard.loadRegistrationsFailed')
    expect(wrapper.text()).not.toContain('private settings error')
    expect(wrapper.text()).not.toContain('private list error')
    wrapper.unmount()
  })

  it('submits an external import request and refreshes registrations', async () => {
    const wrapper = mountPage()
    await flushPromises()
    importBatch.mockResolvedValue({ items: [{ index: 0, registration: { id: 'r1' }, job: { id: 'j1' } }] })
    const panel = wrapper.findComponent({ name: 'AuthorizationGuardImportPanel' })
    await panel.find('textarea').setValue('user@example.com\tpassword\tJBSWY3DPEHPK3PXP')
    await panel.find('button').trigger('click')
    await flushPromises()
    expect(importBatch).toHaveBeenCalledTimes(1)
    expect(getRegistrations).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('keeps only failed entries after a partial response', async () => {
    const wrapper = mountPage()
    await flushPromises()
    importBatch.mockResolvedValue({
      items: [
        { index: 0, registration: { id: 'r1' }, job: { id: 'j1' } },
        { index: 1, reason: 'invalid_credentials' },
      ],
    })
    const panel = wrapper.findComponent({ name: 'AuthorizationGuardImportPanel' })
    await panel.get('textarea').setValue(
      'accepted@example.com\tpassword\tJBSWY3DPEHPK3PXP\nfailed@example.com\t password \tJBSWY3DPEHPK3PXP',
    )
    await panel.get('button').trigger('click')
    await flushPromises()
    expect(JSON.parse(panel.get<HTMLTextAreaElement>('textarea').element.value)).toEqual({
      email: 'failed@example.com',
      password: ' password ',
      totp_secret: 'JBSWY3DPEHPK3PXP',
    })

    await panel.get('textarea').setValue('failed@example.com\tcorrected\tJBSWY3DPEHPK3PXP')
    await panel.get('button').trigger('click')
    await flushPromises()
    const [first, second] = importBatch.mock.calls.map(([request]) => request)
    expect(second.entries).toHaveLength(1)
    expect(second.entries[0].email).toBe('failed@example.com')
    expect(second.client_request_id).not.toBe(first.client_request_id)
    wrapper.unmount()
  })

  it('sends a non-empty inbox URL on edit and omits it when left blank', async () => {
    const registration = {
      id: 'r1', email: 'user@example.com', name: 'User', enabled: true, auto_recover: true,
      revision: 3, last_job: null,
    }
    getRegistrations.mockResolvedValue({ items: [registration], total: 1, page: 1, page_size: 20 })
    updateRegistrationMock.mockResolvedValue(registration)
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.get('[data-testid="edit-registration"]').trigger('click')
    await wrapper.get('[data-testid="edit-inbox-url"]').setValue('https://mail.example.test/inbox')
    await wrapper.get('[data-testid="save-edit"]').trigger('click')
    await flushPromises()
    expect(updateRegistrationMock).toHaveBeenLastCalledWith(
      'r1',
      expect.objectContaining({ revision: 3, inbox_url: 'https://mail.example.test/inbox' }),
    )

    await wrapper.get('[data-testid="edit-registration"]').trigger('click')
    await wrapper.get('[data-testid="edit-inbox-url"]').setValue('   ')
    await wrapper.get('[data-testid="save-edit"]').trigger('click')
    await flushPromises()
    const [, emptyURLRequest] = updateRegistrationMock.mock.calls.at(-1)!
    expect('inbox_url' in emptyURLRequest).toBe(false)
    wrapper.unmount()
  })

  it('preserves the request ID when a network failure leaves the result unknown', async () => {
    const wrapper = mountPage()
    await flushPromises()
    importBatch.mockRejectedValueOnce(new Error('fixture connection interrupted'))
      .mockResolvedValueOnce({ items: [{ index: 0, registration: { id: 'r1' }, job: { id: 'j1' } }] })
    const panel = wrapper.findComponent({ name: 'AuthorizationGuardImportPanel' })
    await panel.get('textarea').setValue('user@example.com\tpassword\tJBSWY3DPEHPK3PXP')
    await panel.get('button').trigger('click')
    await flushPromises()
    expect(panel.get<HTMLTextAreaElement>('textarea').element.value).not.toBe('')
    expect(wrapper.text()).toContain('admin.authorizationGuard.importFailed')
    await panel.get('button').trigger('click')
    await flushPromises()
    expect(importBatch.mock.calls[1][0].client_request_id).toBe(importBatch.mock.calls[0][0].client_request_id)
    wrapper.unmount()
  })

  it('shows the latest inspection result when there is no authorization job', async () => {
    getRegistrations.mockResolvedValueOnce({
      items: [{
        id: 'r1',
        email: 'user@example.com',
        name: 'User',
        enabled: true,
        auto_recover: true,
        revision: 1,
        last_reason: 'inspection_failed',
        last_checked_at: '2026-12-21T12:00:00Z',
        last_job: null,
      }],
      total: 1,
      page: 1,
      page_size: 20,
    })
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.get('tbody .last-check').text()).toContain('2026-12-21T12:00:00Z')
    expect(wrapper.get('tbody .last-check').text()).toContain('Inspection failed')
    wrapper.unmount()
  })

  it('shows the latest inspection beside a completed historical job', async () => {
    getRegistrations.mockResolvedValueOnce({
      items: [{
        id: 'r1',
        email: 'user@example.com',
        name: 'User',
        enabled: true,
        auto_recover: true,
        revision: 1,
        last_reason: 'inspection_failed',
        last_checked_at: '2026-12-21T12:00:00Z',
        last_job: { id: 'j1', status: 'succeeded', reason: 'completed' },
      }],
      total: 1,
      page: 1,
      page_size: 20,
    })
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.get('tbody .job').text()).toContain('Completed')
    expect(wrapper.get('tbody .last-check').text()).toContain('2026-12-21T12:00:00Z')
    expect(wrapper.get('tbody .last-check').text()).toContain('Inspection failed')
    wrapper.unmount()
  })

  it('keeps the original action-required job reason while showing the latest inspection', async () => {
    getRegistrations.mockResolvedValueOnce({
      items: [{
        id: 'r1',
        email: 'user@example.com',
        name: 'User',
        enabled: true,
        auto_recover: true,
        revision: 1,
        last_reason: 'account_disabled',
        last_checked_at: '2026-12-21T12:00:00Z',
        last_job: { id: 'j1', status: 'action_required', reason: 'refresh_failed' },
      }],
      total: 1,
      page: 1,
      page_size: 20,
    })
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.text()).toContain('Refresh failed')
    expect(wrapper.text()).toContain('Account disabled')
    wrapper.unmount()
  })

  it('shows a disabled registration without retry or inspection actions', async () => {
    getRegistrations.mockResolvedValueOnce({
      items: [{
        id: 'r1',
        email: 'user@example.com',
        name: 'User',
        enabled: false,
        auto_recover: true,
        revision: 1,
        last_job: null,
      }],
      total: 1,
      page: 1,
      page_size: 20,
    })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.get('tbody .recovery').text()).toContain('admin.authorizationGuard.registrationDisabled')
    expect(wrapper.text()).not.toContain('admin.authorizationGuard.retry')
    expect(wrapper.text()).not.toContain('admin.authorizationGuard.inspect')
    expect(wrapper.find('[data-testid="edit-registration"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('does not offer cancellation while the job is synchronizing', async () => {
    getRegistrations.mockResolvedValueOnce({
      items: [{
        id: 'r1',
        email: 'user@example.com',
        name: 'User',
        enabled: true,
        auto_recover: true,
        revision: 1,
        last_job: { id: 'j1', status: 'running', stage: 'sync' },
      }],
      total: 1,
      page: 1,
      page_size: 20,
    })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('admin.authorizationGuard.syncing')
    expect(wrapper.text()).not.toContain('common.cancel')
    wrapper.unmount()
  })

  it('shows the concrete challenge reason and cancels the pending challenge', async () => {
    const job = {
      id: 'j1', status: 'action_required', stage: 'authorize', reason: 'email_otp_required',
      can_cancel: true, resumed: false,
    }
    const pending = { ...job, status: 'cancelled', reason: 'external_cancel_pending' }
    const registration = { id: 'r1', email: 'user@example.com', name: 'User', enabled: true, auto_recover: true, last_job: job }
    getRegistrations.mockResolvedValueOnce({ items: [registration], total: 1, page: 1, page_size: 20 })
      .mockResolvedValueOnce({ items: [{ ...registration, last_job: pending }], total: 1, page: 1, page_size: 20 })
    cancelJob.mockResolvedValue(pending)

    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.text()).toContain('Email verification code required')
    expect(wrapper.find('[data-testid="cancel-job"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('admin.authorizationGuard.retry')

    await wrapper.find('[data-testid="cancel-job"]').trigger('click')
    await flushPromises()
    expect(cancelJob).toHaveBeenCalledWith('j1')
    expect(wrapper.text()).toContain('Cancellation awaiting external confirmation')
    wrapper.unmount()
  })

  it('keeps a cancel button for an external cancellation pending job', async () => {
    const job = {
      id: 'j1', status: 'cancelled', stage: 'authorize', reason: 'external_cancel_pending',
      can_cancel: true, resumed: false,
    }
    getRegistrations.mockResolvedValueOnce({
      items: [{ id: 'r1', email: 'user@example.com', name: 'User', enabled: true, auto_recover: true, last_job: job }],
      total: 1, page: 1, page_size: 20,
    })
    cancelJob.mockResolvedValue({ ...job, can_cancel: false, reason: 'cancelled' })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.find('[data-testid="cancel-job"]').exists()).toBe(true)
    await wrapper.find('[data-testid="cancel-job"]').trigger('click')
    await flushPromises()
    expect(cancelJob).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('allows disabled registrations to clean up a pending remote cancellation only', async () => {
    const job = {
      id: 'j1', status: 'cancelled', stage: 'authorize', reason: 'external_cancel_pending',
      can_cancel: true, resumed: false,
    }
    getRegistrations.mockResolvedValueOnce({
      items: [{ id: 'r1', email: 'user@example.com', name: 'User', enabled: false, auto_recover: true, last_job: job }],
      total: 1, page: 1, page_size: 20,
    })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.find('[data-testid="cancel-job"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('admin.authorizationGuard.retry')
    expect(wrapper.text()).not.toContain('admin.authorizationGuard.inspect')
    wrapper.unmount()
  })

  it('refreshes after a failed cancel so a still-cancellable row remains actionable', async () => {
    const job = {
      id: 'j1', status: 'running', stage: 'authorize', reason: 'authorization_failed',
      can_cancel: true, resumed: false,
    }
    const registration = { id: 'r1', email: 'user@example.com', name: 'User', enabled: true, auto_recover: true, last_job: job }
    getRegistrations.mockResolvedValueOnce({ items: [registration], total: 1, page: 1, page_size: 20 })
      .mockResolvedValueOnce({ items: [registration], total: 1, page: 1, page_size: 20 })
    cancelJob.mockRejectedValueOnce(new Error('request interrupted'))
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.find('[data-testid="cancel-job"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('admin.authorizationGuard.operationFailed')
    expect(wrapper.find('[data-testid="cancel-job"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('keeps retry and inspection for an action-required result without a cancel handle', async () => {
    getRegistrations.mockResolvedValueOnce({
      items: [{
        id: 'r1', email: 'user@example.com', name: 'User', enabled: true, auto_recover: true,
        last_job: {
          id: 'j1', status: 'action_required', stage: 'authorize', reason: 'additional_verification',
          can_cancel: false, resumed: false,
        },
      }],
      total: 1, page: 1, page_size: 20,
    })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('admin.authorizationGuard.retry')
    expect(wrapper.text()).toContain('admin.authorizationGuard.inspect')
    expect(wrapper.find('[data-testid="cancel-job"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('distinguishes resumed and original-paused successful jobs', async () => {
    getRegistrations.mockResolvedValueOnce({
      items: [{
        id: 'r1', email: 'user@example.com', name: 'User', enabled: true, auto_recover: true,
        last_job: { id: 'j1', status: 'succeeded', stage: 'done', reason: 'completed', resumed: true, can_cancel: false },
      }],
      total: 1, page: 1, page_size: 20,
    })
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.text()).toContain('Credentials updated and scheduling resumed')
    wrapper.unmount()
  })

  it('debounces registration search, combines filters and toggles email sorting', async () => {
    vi.useFakeTimers()
    getRegistrations.mockReset()
    getRegistrations.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    const wrapper = mountPage()
    try {
      await flushPromises()
      const search = wrapper.get<HTMLInputElement>('.result-table input[type="search"]')
      await search.setValue('alice')
      expect(getRegistrations).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(300)
      await flushPromises()
      expect(getRegistrations).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, search: 'alice' }),
        expect.any(AbortSignal),
      )
      await wrapper.get('.result-table select[name="job_status"]').setValue('action_required')
      await wrapper.get('.result-table select[name="binding"]').setValue('bound')
      await wrapper.get('.result-table select[name="recovery"]').setValue('on')
      await wrapper.get('.result-table thead button[data-sort="email"]').trigger('click')
      await flushPromises()
      expect(getRegistrations).toHaveBeenLastCalledWith(
        expect.objectContaining({
          page: 1, search: 'alice', job_status: 'action_required',
          binding: 'bound', recovery: 'on', sort_by: 'email', sort_order: 'asc',
        }),
        expect.any(AbortSignal),
      )
      await wrapper.get('.result-table thead button[data-sort="email"]').trigger('click')
      await flushPromises()
      expect(getRegistrations).toHaveBeenLastCalledWith(
        expect.objectContaining({ sort_by: 'email', sort_order: 'desc' }),
        expect.any(AbortSignal),
      )
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('supports Enter search, resets query and keeps polling on the active query', async () => {
    vi.useFakeTimers()
    getRegistrations.mockImplementation(async ({ page, page_size }) => ({
      items: [{ id: '1', email: 'sample@example.com', name: 'Sample', enabled: true }],
      total: 85, page, page_size,
    }))
    const wrapper = mountPage()
    try {
      await flushPromises()
      const search = wrapper.get<HTMLInputElement>('.result-table input[type="search"]')
      await search.setValue('queued')
      await search.trigger('keydown.enter')
      await flushPromises()
      expect(getRegistrations).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, search: 'queued' }),
        expect.any(AbortSignal),
      )
      wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 3)
      await flushPromises()
      expect(getRegistrations).toHaveBeenLastCalledWith({ page: 3, page_size: 20, search: 'queued' }, expect.any(AbortSignal))
      await vi.advanceTimersByTimeAsync(15_000)
      expect(getRegistrations).toHaveBeenCalledTimes(4)
      expect(getRegistrations).toHaveBeenLastCalledWith({ page: 3, page_size: 20, search: 'queued' }, expect.any(AbortSignal))
      wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:pageSize', 50)
      await flushPromises()
      expect(getRegistrations).toHaveBeenLastCalledWith({ page: 1, page_size: 50, search: 'queued' }, expect.any(AbortSignal))
      await wrapper.get('.result-table button[data-test="reset-query"]').trigger('click')
      await flushPromises()
      expect(getRegistrations).toHaveBeenLastCalledWith({ page: 1, page_size: 50 }, expect.any(AbortSignal))
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('defaults to fixed registration order and keeps manual sorting available on narrow screens', async () => {
    const wrapper = mountPage()
    try {
      await flushPromises()
      const field = wrapper.get<HTMLSelectElement>('.mobile-sort select')
      expect(field.element.value).toBe('created_at')
      await field.setValue('last_checked_at')
      await wrapper.get('.mobile-sort button').trigger('click')
      await flushPromises()
      expect(getRegistrations).toHaveBeenLastCalledWith(
        { page: 1, page_size: 20, sort_by: 'last_checked_at', sort_order: 'desc' },
        expect.any(AbortSignal),
      )
      expect(wrapper.get('th[aria-sort="descending"] button').attributes('data-sort')).toBe('last_checked_at')
      await wrapper.get('[data-test="reset-query"]').trigger('click')
      expect(field.element.value).toBe('created_at')
      expect(wrapper.get('th[aria-sort="descending"] button').attributes('data-sort')).toBe('created_at')
    } finally {
      wrapper.unmount()
    }
  })
})
