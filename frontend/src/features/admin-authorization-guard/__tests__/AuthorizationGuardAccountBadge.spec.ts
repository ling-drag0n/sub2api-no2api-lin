import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/core/i18n/locales/en/admin/authorizationGuard'
import zh from '@/core/i18n/locales/zh/admin/authorizationGuard'
import type { AuthorizationGuardJob, AuthorizationGuardRegistration } from '../data/datasources/authorizationGuardQueries'
import AuthorizationGuardAccountBadge from '../presentation/widgets/AuthorizationGuardAccountBadge.vue'

enableAutoUnmount(afterEach)

function render(registration?: AuthorizationGuardRegistration, locale = 'zh') {
  const i18n = createI18n({
    legacy: false,
    locale,
    messages: {
      zh: { admin: { authorizationGuard: zh } },
      en: { admin: { authorizationGuard: en } },
    },
  })
  return mount(AuthorizationGuardAccountBadge, {
    props: { registration },
    global: { plugins: [i18n] },
  })
}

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
  it.each([
    ['zh', '未登记', '授权守护状态 · 未登记授权守护'],
    ['en', 'Not registered', 'Authorization guard status · Authorization guard not registered'],
  ])('keeps the negative visible and the full meaning accessible in %s', async (locale, short, full) => {
    const wrapper = render(undefined, locale)
    const button = wrapper.get('[data-testid="guard-account-badge"]')
    expect(button.text()).toBe(short)
    expect(button.get('svg').attributes('aria-hidden')).toBe('true')
    expect(button.attributes('aria-label')).toBe(full)
    expect(button.attributes('title')).toBe(full)
    expect(button.attributes('aria-haspopup')).toBe('dialog')
    await button.trigger('click')
    expect(wrapper.emitted('authorize')).toHaveLength(1)
  })

  it('uses the short ready label, not a completed job', () => {
    const wrapper = render(registration())
    expect(wrapper.text()).toBe('已登记')
    expect(wrapper.attributes('title')).toContain('已登记，可授权')
  })

  it.each(['token_revoked', 'account_disabled', 'siwc_usage_limit', 'verification_unavailable'] as const)(
    'shows %s instead of an earlier successful job',
    last_reason => {
      const wrapper = render(registration({
        last_reason,
        last_job: job({ status: 'succeeded', stage: 'done', reason: 'completed' }),
      }))
      expect(wrapper.text()).toBe(zh.reasonCodes[last_reason])
      expect(wrapper.attributes('title')).toContain(zh.reasonCodes[last_reason])
    },
  )

  it('shows a newer successful check after reauthorization from the account page', () => {
    const wrapper = render(registration({
      last_reason: 'no_issue',
      last_checked_at: '2026-12-23T00:01:00Z',
      last_job: job({ kind: 'automatic', status: 'action_required', stage: 'done', reason: 'token_revoked' }),
    }))
    expect(wrapper.text()).toBe(zh.reasonCodes.no_issue)
  })

  it('keeps a new recovery attempt visible while the previous inspection still reports revocation', () => {
    const wrapper = render(registration({
      last_reason: 'token_revoked',
      last_job: job({ status: 'running', reason: undefined }),
    }))
    expect(wrapper.text()).toBe(zh.jobStatus.running)
  })

  it('shows a concrete reason before a generic status and preserves long details', () => {
    const wrapper = render(registration({
      last_reason: 'refresh_failed',
      last_job: job({ status: 'action_required', reason: 'service_key_invalid' }),
    }), 'en')
    expect(wrapper.text()).toBe(en.reasonCodes.service_key_invalid)
    expect(wrapper.attributes('aria-label')).toContain(en.reasonCodes.service_key_invalid)
    expect(wrapper.attributes('title')).toBe(wrapper.attributes('aria-label'))
  })

  it('keeps a disabled registration with a pending cancellation clickable', async () => {
    const wrapper = render(registration({
      enabled: false,
      last_job: job({ status: 'cancelled', reason: 'external_cancel_pending', can_cancel: true }),
    }))
    expect(wrapper.text()).toBe('取消待外部确认')
    await wrapper.get('[data-testid="guard-account-badge"]').trigger('click')
    expect(wrapper.emitted('authorize')).toHaveLength(1)
  })

  it('shows a disabled registration when it has no pending cancellation', () => {
    const wrapper = render(registration({ enabled: false, last_reason: 'refresh_failed' }))
    expect(wrapper.text()).toBe('已禁用')
    expect(wrapper.attributes('title')).toContain('登记已禁用')
    expect(wrapper.get('[data-testid="guard-account-badge"]').element.tagName).toBe('BUTTON')
  })

  it.each([undefined, 'running', 'future_reason'])('uses the latest job for a non-specific reason: %s', reason => {
    const wrapper = render(registration({ last_job: job({ status: 'running', reason }) }))
    expect(wrapper.text()).toBe('执行中')
  })

  it('does not label an unknown job as ready or show untranslated server values', () => {
    const lastJob = job({ status: 'future_status' as AuthorizationGuardJob['status'], reason: 'future_reason' })
    const wrapper = render(registration({ last_job: lastJob }))
    expect(wrapper.text()).toBe(zh.jobStatus.unknown)
    expect(wrapper.attributes('title')).not.toContain('future_')
  })

  it.each([
    ['zh', 'refresh_failed', zh.reasonCodes.refresh_failed],
    ['zh', 'future_reason', zh.jobStatus.unknown],
    ['en', 'future_reason', en.jobStatus.unknown],
    ['en', 'constructor', en.jobStatus.unknown],
  ])('shows only known reasons in %s, otherwise unknown: %s', (locale, last_reason, label) => {
    const wrapper = render(registration({ last_reason }), locale)
    expect(wrapper.text()).toBe(label)
    expect(wrapper.attributes('title')).toContain(label)
  })
})
