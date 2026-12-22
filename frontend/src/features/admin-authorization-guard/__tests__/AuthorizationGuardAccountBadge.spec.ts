import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { AuthorizationGuardJob, AuthorizationGuardRegistration } from '../data/datasources/authorizationGuardQueries'

vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({
    t: (key: string) => ({
      'admin.authorizationGuard.accountGuardStatus': 'Guard',
      'admin.authorizationGuard.accountNotRegistered': 'Not registered',
      'admin.authorizationGuard.registrationDisabled': 'Disabled',
      'admin.authorizationGuard.accountReady': 'Ready',
      'admin.authorizationGuard.jobStatus.cancelled': 'Cancelled',
      'admin.authorizationGuard.jobStatus.running': 'Running',
      'admin.authorizationGuard.reasonCodes.external_cancel_pending': 'External cancellation pending',
      'admin.authorizationGuard.reasonCodes.refresh_failed': 'Refresh failed',
      'admin.authorizationGuard.reasonCodes.authorization_failed': 'Authorization failed',
    }[key] || key),
  }),
}))

import AuthorizationGuardAccountBadge from '../presentation/widgets/AuthorizationGuardAccountBadge.vue'

function job(overrides: Partial<AuthorizationGuardJob> = {}): AuthorizationGuardJob {
  return {
    id: 'job-1',
    registration_id: 'registration-1',
    account_id: 17,
    kind: 'authorize',
    trigger: 'manual',
    status: 'running',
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
    account_id: 17,
    email: 'fixture@example.test',
    name: 'Fixture account',
    enabled: true,
    auto_recover: true,
    revision: 1,
    last_job: null,
    created_at: '2026-12-23T00:00:00Z',
    updated_at: '2026-12-23T00:00:00Z',
    ...overrides,
  }
}

describe('AuthorizationGuardAccountBadge', () => {
  beforeEach(() => vi.clearAllMocks())

  it('shows an unregistered guard status and emits authorize on click', async () => {
    const wrapper = mount(AuthorizationGuardAccountBadge)
    expect(wrapper.text()).toContain('Guard · Not registered')
    await wrapper.get('[data-testid="guard-account-badge"]').trigger('click')
    expect(wrapper.emitted('authorize')).toHaveLength(1)
  })

  it('shows a concrete last reason instead of a generic status', () => {
    const wrapper = mount(AuthorizationGuardAccountBadge, {
      props: { registration: registration({ last_reason: 'refresh_failed' }) },
    })
    expect(wrapper.text()).toContain('Guard · Refresh failed')
  })

  it('keeps a disabled registration with a pending cancellation clickable', async () => {
    const wrapper = mount(AuthorizationGuardAccountBadge, {
      props: {
        registration: registration({
          enabled: false,
          last_job: job({ status: 'cancelled', reason: 'external_cancel_pending', can_cancel: true }),
        }),
      },
    })
    expect(wrapper.text()).toContain('Guard · External cancellation pending')
    await wrapper.get('[data-testid="guard-account-badge"]').trigger('click')
    expect(wrapper.emitted('authorize')).toHaveLength(1)
  })

  it('shows a disabled registration when it has no pending cancellation', () => {
    const wrapper = mount(AuthorizationGuardAccountBadge, {
      props: { registration: registration({ enabled: false }) },
    })
    expect(wrapper.text()).toContain('Guard · Disabled')
    expect(wrapper.get('[data-testid="guard-account-badge"]').element.tagName).toBe('BUTTON')
  })

  it('shows the latest job status when no concrete reason is available', () => {
    const wrapper = mount(AuthorizationGuardAccountBadge, {
      props: { registration: registration({ last_job: job({ status: 'running', reason: undefined }) }) },
    })
    expect(wrapper.text()).toContain('Guard · Running')
  })
})
