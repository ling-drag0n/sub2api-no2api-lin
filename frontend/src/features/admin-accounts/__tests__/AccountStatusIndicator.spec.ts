import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import AccountStatusIndicator from '@/features/admin-accounts/presentation/widgets/AccountStatusIndicator.vue'
import type { Account } from '@/types'

enableAutoUnmount(afterEach)
afterEach(() => { vi.useRealTimers() })

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: { code?: string; time?: string }) =>
        [key, params?.code, params?.time].filter(Boolean).join(' ')
    })
  }
})

vi.mock('@/core/utils/format', async () => {
  const actual = await vi.importActual<typeof import('@/core/utils/format')>('@/core/utils/format')
  return {
    ...actual,
    formatCountdown: () => '1h'
  }
})

function makeAccount(overrides: Partial<Account>): Account {
  return {
    id: 1,
    name: 'account',
    platform: 'antigravity',
    type: 'oauth',
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    status: 'active',
    error_message: null,
    last_used_at: null,
    expires_at: null,
    auto_pause_on_expired: true,
    created_at: '2026-03-15T00:00:00Z',
    updated_at: '2026-03-15T00:00:00Z',
    schedulable: true,
    rate_limited_at: null,
    rate_limit_reset_at: null,
    overload_until: null,
    temp_unschedulable_until: null,
    temp_unschedulable_reason: null,
    session_window_start: null,
    session_window_end: null,
    session_window_status: null,
    ...overrides,
  }
}

describe('AccountStatusIndicator', () => {
  it.each([
    ['Token revoked (401): private-details', '401', 'tokenRevoked'],
    ['Workspace deactivated (402): private-details', '402', 'workspaceDeactivated'],
    ['Authentication failed (401): private-details', '401', 'authFailed'],
    ['Payment required (402): private-details', '402', 'paymentRequired'],
    ['HTTP status 401: token_expired', '401', 'tokenExpired'],
    ['OAuth 401: token_revoked', '401', 'tokenRevoked'],
  ])('uses only the current account error for %s and drops it on recovery', async (error, code, reason) => {
    const account = makeAccount({
      platform: 'openai', status: 'error', error_message: error,
      rate_limit_reset_at: '2099-03-15T01:00:00Z',
      extra: { account_quality_history: [{ answer_outcome: 'error', error: 'API returned 401: token_revoked' }] },
    })
    const wrapper = mount(AccountStatusIndicator, { props: { account }, global: { stubs: { Icon: true } } })
    expect(wrapper.get('.badge-danger').text()).toContain(code)
    expect(wrapper.text()).toContain(`admin.accounts.status.${reason}`)
    expect(wrapper.html()).not.toContain('private-details')
    expect(wrapper.text()).not.toContain('429')
    await wrapper.setProps({ account: { ...account, status: 'active', rate_limit_reset_at: null } })
    expect(wrapper.text()).toContain('admin.accounts.status.active')
    expect(wrapper.text()).not.toMatch(/401|402/)
  })

  it.each([
    ['API returned 402: deactivated_workspace', '402', 'workspaceDeactivated'],
    ['API returned 429: usage_limit_reached', '429', 'quotaExhausted'],
    ['API returned 429: rate_limit_exceeded', '429', 'rateLimited'],
    ['API returned 400: The model is not supported', '400', 'unsupportedModel'],
    ['API returned 401: insufficient_scope', '401', 'insufficientScope'],
    ['Chat Completions API (/v1/chat/completions) returned 401: token_expired', '401', 'tokenExpired'],
    ['API returned 401: ip_not_authorized', '401', 'ipDenied'],
    ['API returned 529: overloaded', '529', 'overloaded'],
    ['context deadline exceeded', '', 'requestTimeout'],
  ])('shows the current HTTP failure category without the upstream body: %s', (error, code, reason) => {
    const account = makeAccount({ status: 'error', error_message: `${error} private-details` })
    const wrapper = mount(AccountStatusIndicator, { props: { account } })
    expect(wrapper.get('.badge-danger').text()).toBe(code ? `admin.accounts.status.errorWithCode ${code}` : 'admin.accounts.status.error')
    expect(wrapper.text()).toContain(`admin.accounts.status.${reason}`)
    expect(wrapper.html()).not.toContain('private-details')
  })

  it('distinguishes accounts that cannot refresh from temporary authentication errors', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: { account: makeAccount({ status: 'error', error_message: 'Authentication failed (401): refresh_token missing' }) },
    })
    expect(wrapper.text()).toContain('admin.accounts.needsReauth')
    expect(wrapper.text()).not.toContain('refresh_token')
  })

  it.each([
    'account (401) failed',
    'account id 401 failed',
    'response body mentions account (401)',
  ])('does not treat an unprefixed account number as an HTTP status: %s', (error) => {
    const wrapper = mount(AccountStatusIndicator, {
      props: { account: makeAccount({ status: 'error', error_message: error }) },
    })
    expect(wrapper.get('.badge-danger').text()).toBe('admin.accounts.status.error')
    expect(wrapper.text()).not.toContain('401')
  })

  it('reads a legacy OAuth cooldown prefix but ignores OAuth codes quoted in unrelated text', async () => {
    const account = makeAccount({
      temp_unschedulable_until: '2099-03-15T01:00:00Z',
      temp_unschedulable_reason: 'OAuth 401: authentication failed',
    })
    const wrapper = mount(AccountStatusIndicator, { props: { account } })
    expect(wrapper.get('button').text()).toContain('401')
    await wrapper.setProps({ account: { ...account, temp_unschedulable_reason: 'failure text mentions OAuth 401' } })
    expect(wrapper.get('button').text()).not.toContain('401')
  })

  it('updates cooling accounts together, retains manual pauses and releases the shared clock', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-21T12:00:00Z'))
    const until = '2026-12-21T12:00:02Z'
    const account = makeAccount({
      temp_unschedulable_until: until, schedulable: false,
      temp_unschedulable_reason: JSON.stringify({ status_code: 401, error_message: 'private-details' }),
    })
    const before = vi.getTimerCount()
    const wrapper = mount(AccountStatusIndicator, { props: { account } })
    const timers = vi.getTimerCount()
    const limited = mount(AccountStatusIndicator, {
      props: { account: makeAccount({ rate_limit_reset_at: until }) }, global: { stubs: { Icon: true } },
    })
    const overloaded = mount(AccountStatusIndicator, {
      props: { account: makeAccount({ overload_until: until }) }, global: { stubs: { Icon: true } },
    })
    expect(vi.getTimerCount()).toBe(timers)
    expect(wrapper.get('time').attributes('datetime')).toBe(until)
    expect(wrapper.get('time').text()).toContain('admin.accounts.status.cooldownEndsAt')
    expect(wrapper.get('time').text()).toMatch(/\d{2}:\d{2}/)
    expect(wrapper.get('button').text()).toContain('401')
    expect(wrapper.html()).not.toContain('private-details')
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('show-temp-unsched')?.[0]).toEqual([account])
    expect(limited.text()).toContain('429')
    expect(overloaded.text()).toContain('529')
    expect(limited.text()).toContain('2s')
    expect(overloaded.text()).toContain('2s')
    await vi.advanceTimersByTimeAsync(1000)
    expect(limited.text()).toContain('1s')
    expect(overloaded.text()).toContain('1s')
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.find('button').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.accounts.status.paused')
    expect(wrapper.text()).not.toContain('401')
    expect(limited.text()).toContain('admin.accounts.status.active')
    expect(overloaded.text()).toContain('admin.accounts.status.active')
    wrapper.unmount()
    limited.unmount()
    overloaded.unmount()
    expect(vi.getTimerCount()).toBe(before)
  })

  it('ignores non-blocking 429 windows while keeping 401, 529, manual pauses and expiry visible', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-21T12:00:00Z'))
    const until = '2026-12-21T12:00:02Z'
    const account = makeAccount({
      platform: 'openai', rate_limit_reset_at: until, rate_limit_ignored: true,
      temp_unschedulable_until: until, temp_unschedulable_reason: '{"status_code":429}', temp_unschedulable_ignored: true,
    })
    const wrapper = mount(AccountStatusIndicator, { props: { account }, global: { stubs: { Icon: true } } })
    expect(wrapper.text()).toBe('admin.accounts.status.active')
    await wrapper.setProps({ account: { ...account, schedulable: false } })
    expect(wrapper.text()).toBe('admin.accounts.status.paused')
    await wrapper.setProps({ account: { ...account, overload_until: until } })
    expect(wrapper.text()).toContain('529')
    expect(wrapper.text()).not.toContain('429')
    await wrapper.setProps({ account: {
      ...account, temp_unschedulable_ignored: false, temp_unschedulable_reason: '{"status_code":401}',
    } })
    expect(wrapper.get('button').text()).toContain('401')
    expect(wrapper.text()).not.toContain('429')
    await vi.advanceTimersByTimeAsync(2000)
    expect(wrapper.text()).toBe('admin.accounts.status.active')
  })

  it('模型级 429 不阻断时，仍显示同账号独立生效的模型限制', () => {
    const window = { rate_limited_at: '2026-01-01T00:00:00Z', rate_limit_reset_at: '2099-01-01T00:00:00Z' }
    const account = makeAccount({
      platform: 'openai', ignored_model_rate_limits: ['gpt-5.4'],
      extra: { model_rate_limits: { 'gpt-5.4': window, 'gpt-5.3': window } },
    })
    const wrapper = mount(AccountStatusIndicator, { props: { account }, global: { stubs: { Icon: true } } })
    expect(wrapper.text()).not.toContain('gpt-5.4')
    expect(wrapper.text()).toContain('gpt-5.3')
    wrapper.unmount()
  })

  it('does not report stale cooldowns on inactive accounts', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: { account: makeAccount({ status: 'inactive', temp_unschedulable_until: '2099-03-15T01:00:00Z' }) },
    })
    expect(wrapper.text()).toBe('admin.accounts.status.inactive')
  })

  it('shows a dynamic quota pause until its latest reset', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-21T12:00:00Z'))
    const wrapper = mount(AccountStatusIndicator, {
      props: { account: makeAccount({ quota_pause: { windows: ['5h', '7d'], until: '2026-12-21T12:00:02Z' } }) },
    })
    expect(wrapper.text()).toContain('admin.accounts.status.quotaPaused')
    expect(wrapper.text()).toContain('admin.accounts.status.quotaPausedAutoResume 2s')
    await vi.advanceTimersByTimeAsync(2000)
    expect(wrapper.text()).not.toContain('admin.accounts.status.quotaPaused')
    wrapper.unmount()
  })

  it('keeps error, 429, temporary and manual pause ahead of quota pause', () => {
    const quotaPause = { windows: ['5h'] as ('5h' | '7d')[], until: '2099-03-15T01:00:00Z' }
    const error = mount(AccountStatusIndicator, { props: { account: makeAccount({ status: 'error', error_message: 'HTTP 500: private', quota_pause: quotaPause }) } })
    expect(error.text()).toContain('admin.accounts.status.errorWithCode 500')
    const rateLimited = mount(AccountStatusIndicator, { props: { account: makeAccount({ rate_limit_reset_at: quotaPause.until, quota_pause: quotaPause }) } })
    expect(rateLimited.text()).toContain('429')
    const temporary = mount(AccountStatusIndicator, { props: { account: makeAccount({ temp_unschedulable_until: quotaPause.until, quota_pause: quotaPause }) } })
    expect(temporary.text()).toContain('admin.accounts.status.tempUnschedulable')
    const manual = mount(AccountStatusIndicator, { props: { account: makeAccount({ schedulable: false, quota_pause: quotaPause }) } })
    expect(manual.text()).toContain('admin.accounts.status.paused')
  })

  it('keeps a temporary 401 clickable during overlapping limits, then falls back to the remaining limit', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-21T12:00:00Z'))
    const account = makeAccount({
      platform: 'openai',
      temp_unschedulable_until: '2026-12-21T12:00:02Z',
      temp_unschedulable_reason: '{"status_code":401}',
      rate_limit_reset_at: '2026-12-21T12:00:05Z',
      overload_until: '2026-12-21T12:00:04Z',
    })
    const wrapper = mount(AccountStatusIndicator, { props: { account }, global: { stubs: { Icon: true } } })
    expect(wrapper.get('button').text()).toContain('401')
    expect(wrapper.text()).toContain('429')
    expect(wrapper.text()).toContain('529')
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('show-temp-unsched')?.[0]).toEqual([account])
    await vi.advanceTimersByTimeAsync(2000)
    expect(wrapper.find('button').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.accounts.status.rateLimitedAutoResume')
    expect(wrapper.text()).toContain('3s')
  })

  it('keeps limit details out of the table and opens the matching tooltip on focus', async () => {
    const until = '2099-03-15T01:00:00Z'
    const wrapper = mount(AccountStatusIndicator, {
      props: { account: makeAccount({ rate_limit_reset_at: until, overload_until: until }) },
      global: { stubs: { Icon: true } },
    })
    expect(wrapper.text()).not.toContain('admin.accounts.status.overloadedUntil')
    const triggers = wrapper.findAll('[tabindex="0"]')
    const visibleTips = () => Array.from(document.body.querySelectorAll<HTMLElement>('[role="tooltip"]'))
      .filter(tip => tip.style.display !== 'none')
    expect(visibleTips()).toHaveLength(0)
    for (const [index, key] of ['rateLimitedUntil', 'overloadedUntil'].entries()) {
      await triggers[index].trigger('focusin')
      expect(visibleTips()).toHaveLength(1)
      expect(visibleTips()[0].textContent).toContain(`admin.accounts.status.${key}`)
      await triggers[index].trigger('focusout')
      expect(visibleTips()).toHaveLength(0)
    }
  })

  it('shows the persistent reason for an automatically paused account', async () => {
    const reason = 'Automatically paused after 3 consecutive OpenAI OAuth upstream 429/502 failures'
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          platform: 'openai',
          schedulable: false,
          scheduling_disabled_reason: reason,
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.text()).toContain('admin.accounts.status.paused')
    await wrapper.get('[tabindex="0"]').trigger('focusin')
    expect(document.body.querySelector('[role="tooltip"]')?.textContent).toContain(reason)
    expect(wrapper.find('.badge-gray').attributes('title')).toBe(reason)
  })

  it.each([
    ['claude-opus-5-6', 'COpus56'],
    ['claude-sonnet-5-6', 'CSon56']
  ])('shows the short badge for %s', (model, label) => {
    const limit = { rate_limited_at: '2026-12-21T00:00:00Z', rate_limit_reset_at: '2099-12-21T00:00:00Z' }
    const wrapper = mount(AccountStatusIndicator, {
      props: { account: makeAccount({ extra: { model_rate_limits: { [model]: limit } } }) },
      global: { stubs: { Icon: true } }
    })
    expect(wrapper.text()).toContain(label)
    wrapper.unmount()
  })

  it('Claude 5 模型限流时显示 Opus 和 Sonnet 的短别名', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          extra: {
            model_rate_limits: {
              'claude-opus-5': {
                rate_limited_at: '2026-07-28T00:00:00Z',
                rate_limit_reset_at: '2099-07-28T00:00:00Z'
              },
              'claude-sonnet-5': {
                rate_limited_at: '2026-07-28T00:00:00Z',
                rate_limit_reset_at: '2099-07-28T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.text()).toContain('COpus5')
    expect(wrapper.text()).toContain('CSon5')
    expect(wrapper.text()).not.toContain('claude-sonnet-5')
  })

  it('Grok 账号额度限流时显示自动恢复时间而非临时不可调度', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 5,
          name: 'grok-free-1',
          platform: 'grok',
          rate_limited_at: '2026-07-11T12:00:00Z',
          rate_limit_reset_at: '2099-07-11T13:00:00Z',
          temp_unschedulable_until: '2099-07-11T12:30:00Z',
          temp_unschedulable_reason: 'legacy grok rate limited'
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.find('.badge-warning').text()).toBe('admin.accounts.status.rateLimited')
    expect(wrapper.text()).toContain('admin.accounts.status.rateLimitedAutoResume')
    expect(wrapper.text()).not.toContain('admin.accounts.status.tempUnschedulable')
  })

  it('模型限流 + overages 启用 + 无 AICredits key → 显示 ⚡ (credits_active)', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 1,
          name: 'ag-1',
          extra: {
            allow_overages: true,
            model_rate_limits: {
              'claude-sonnet-4-5': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.text()).toContain('⚡')
    expect(wrapper.text()).toContain('CSon45')
  })

  it('模型限流 + overages 未启用 → 普通限流样式（无 ⚡）', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 2,
          name: 'ag-2',
          extra: {
            model_rate_limits: {
              'claude-sonnet-4-5': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.text()).toContain('CSon45')
    expect(wrapper.text()).not.toContain('⚡')
  })

  it('AICredits key 生效 → 显示积分已用尽 (credits_exhausted)', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 3,
          name: 'ag-3',
          extra: {
            allow_overages: true,
            model_rate_limits: {
              'AICredits': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.text()).toContain('admin.accounts.status.creditsExhausted')
  })

  it('模型限流 + overages 启用 + AICredits key 生效 → 普通限流样式（积分耗尽，无 ⚡）', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 4,
          name: 'ag-4',
          extra: {
            allow_overages: true,
            model_rate_limits: {
              'claude-sonnet-4-5': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              },
              'AICredits': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    // 模型限流 + 积分耗尽 → 不应显示 ⚡
    expect(wrapper.text()).toContain('CSon45')
    expect(wrapper.text()).not.toContain('⚡')
    // AICredits 积分耗尽状态应显示
    expect(wrapper.text()).toContain('admin.accounts.status.creditsExhausted')
  })
})
