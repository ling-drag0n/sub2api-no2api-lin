import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OpenAIQuotaResetCell from '@/features/admin-accounts/presentation/widgets/OpenAIQuotaResetCell.vue'
import type { Account } from '@/types'
import { bulkUpdate } from '../data/datasources/adminAccountActions'
import {
  refreshOpenAIQuota,
  resetOpenAIQuota
} from '@/features/admin-accounts/data/datasources/adminAccountsDatasource'
import { openOpenAIUsageSocket } from '../data/datasources/openAIUsageDatasource'

vi.mock('@/features/admin-accounts/data/datasources/adminAccountsDatasource', () => ({
  refreshOpenAIQuota: vi.fn(),
  resetOpenAIQuota: vi.fn(),
}))
vi.mock('../data/datasources/adminAccountActions', () => ({ bulkUpdate: vi.fn() }))
vi.mock('../data/datasources/openAIUsageDatasource', () => ({ openOpenAIUsageSocket: vi.fn() }))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) => {
        if (params?.cost != null) return `${key}:$${params.cost}`
        return params?.time ? `${key}:${params.time}` : params?.count ? `${key}:${params.count}` : key
      },
    }),
  }
})

function makeAccount(overrides: Partial<Account>): Account {
  return {
    id: 1,
    name: 'acc',
    platform: 'openai',
    type: 'oauth',
    proxy_id: null,
    concurrency: 3,
    priority: 50,
    status: 'active',
    error_message: null,
    last_used_at: null,
    expires_at: null,
    auto_pause_on_expired: false,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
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

const resetButton = (wrapper: ReturnType<typeof mount>) =>
  wrapper.get('[data-testid="openai-reset-button"]')

beforeEach(() => {
  vi.mocked(refreshOpenAIQuota).mockReset()
  vi.mocked(resetOpenAIQuota).mockReset()
  vi.mocked(bulkUpdate).mockReset()
})

const detailsToggle = '[data-testid="openai-usage-details-toggle"]'
const localStats = '[data-testid="openai-local-window-stats"]'
const estimatedCost = '[data-test="estimated-total-cost"]'
const autoToggle = '[data-testid="openai-auto-credit-toggle"]'
const confirmation = {
  props: ['show', 'message'],
  template: `<div v-if="show" role="dialog">{{ message }}
    <button data-test="confirm" @click="$emit('confirm')" />
    <button data-test="cancel" @click="$emit('cancel')" />
  </div>`,
}

describe('用量窗口与探针', () => {
  it('SIWC 额度首屏回填由页面批量协调器负责，额度格不再自行发起请求', async () => {
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({ credentials: { auth_mode: 'siwc' } }) },
    })
    await flushPromises()

    expect(refreshOpenAIQuota).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('SIWC 账号已有持久化额度快照时不重复主动查询', async () => {
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: {
        account: makeAccount({
          credentials: { auth_mode: 'siwc' },
          extra: {
            codex_rate_limit_snapshot: {
              fetched_at: Math.floor(Date.now() / 1000),
              rate_limits_by_limit_id: {
                codex: { primary: { used_percent: 17, window_duration_mins: 300 } },
              },
            },
          },
        }),
      },
    })
    await flushPromises()

    expect(refreshOpenAIQuota).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('17%')
    wrapper.unmount()
  })

  it('额度格独立挂载时不注册账号级 WS', () => {
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({}) } })
    expect(openOpenAIUsageSocket).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('只在握手阶段显示黄色，空闲隐藏，失败和超时保留重试提示', async () => {
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({}) } })
    const icon = '[data-testid="openai-live-status"]'
    expect(wrapper.find(icon).exists()).toBe(false)
    await wrapper.setProps({ liveTransport: 'connecting' })
    expect(wrapper.get(icon).classes()).toContain('text-amber-600')
    await wrapper.setProps({ liveTransport: 'polling' })
    expect(wrapper.find(icon).exists()).toBe(false)
    await wrapper.setProps({ liveTransport: 'websocket' })
    expect(wrapper.get(icon).classes()).toContain('text-emerald-600')
    await wrapper.setProps({ liveTransport: 'timeout' })
    expect(wrapper.get(icon).classes()).not.toContain('text-amber-600')
    expect(wrapper.get(icon).attributes('title')).toBe('admin.accounts.upstreamUsage.connectionTimeout')
    await wrapper.setProps({ liveTransport: 'failed' })
    expect(wrapper.get(icon).attributes('title')).toBe('admin.accounts.upstreamUsage.connectionFailed')
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.get('[data-testid="openai-usage-details"]').text()).toContain('admin.accounts.upstreamUsage.connectionFailed')
    expect(refreshOpenAIQuota).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('按 5h、7d 排序，保留额外窗口与本地费用估算，折叠不查询、不用卡', async () => {
    const account = makeAccount({ extra: {
      account_quality_history: [
        { question_preset: 'tibo', answer_outcome: 'passed', checked_at: '2026-01-01T00:00:00Z' },
      ],
      codex_rate_limit_snapshot: { fetched_at: 1800000000, rate_limits_by_limit_id: {
        codex: { primary: { used_percent: 80, window_duration_mins: 10080 }, secondary: { used_percent: 26, window_duration_mins: 300 } },
        codex_other: { primary: { used_percent: 55, window_duration_mins: 60 } },
        future: { raw_fields: { newLimit: 42 } }
      } },
      auto_reset_credit_enabled: true, auto_reset_credit_5h_disabled: true, auto_reset_credit_7d_threshold: 0.85
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account,
      localWindowStats: { seven_day: { requests: 13, tokens: 1000, cost: 4, user_cost: 2, standard_cost: 6 } }
    } })
    const expectBilling = () => {
      expect(wrapper.findAll(localStats)).toHaveLength(0)
      const weekly = wrapper.get('[data-testid="openai-rate-limit-codex-primary-0"]')
      expect(weekly.isVisible()).toBe(true)
      expect(weekly.text()).toContain('13 req')
      expect(weekly.text()).toContain('1.0K')
      expect(weekly.text()).toContain('A $4.00')
      expect(weekly.text()).toContain('U $2.00')
      expect(wrapper.findAll(estimatedCost)).toHaveLength(1)
      expect(weekly.get(estimatedCost).isVisible()).toBe(true)
      expect(weekly.get(estimatedCost).attributes('title')).toBe('admin.accounts.usageWindow.estimatedTotalCostTooltip')
    }
    expect(wrapper.findAll('[role="listbox"]')).toHaveLength(1)
    expect(wrapper.get('[data-testid="openai-rate-limit-buckets"]').text()).toMatch(/5h.*26%.*7d.*80%/)
    expect(wrapper.get(detailsToggle).attributes('aria-expanded')).toBe('false')
    expect(wrapper.text()).not.toContain('codex_other')
    expectBilling()
    await wrapper.get(detailsToggle).trigger('click')
    const details = wrapper.get('[data-testid="openai-usage-details"]')
    for (const text of ['codex_other 1h', 'newLimit: 42', '7d ≥ 85%', 'admin.accounts.answerProbe.passed']) {
      expect(details.text()).toContain(text)
    }
    expect(details.find(localStats).exists()).toBe(false)
    expect(details.find(estimatedCost).exists()).toBe(false)
    expectBilling()
    expect(wrapper.findAll('[role="listbox"]')).toHaveLength(1)
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.get(detailsToggle).attributes('aria-expanded')).toBe('false')
    expectBilling()
    await wrapper.get(detailsToggle).trigger('click')
    await wrapper.setProps({ account: makeAccount({ id: 99 }) })
    expect(wrapper.get(detailsToggle).attributes('aria-expanded')).toBe('false')
    expect(refreshOpenAIQuota).not.toHaveBeenCalled()
    expect(resetOpenAIQuota).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('无上游快照时保留两行本地数据，区分用户扣费未知和实际为零', () => {
    const stats = { requests: 10, tokens: 500, cost: 1, standard_cost: 2 }
    const wrapper = mount(OpenAIQuotaResetCell, { props: {
      account: makeAccount({ extra: {} }),
      localWindowStats: { five_hour: stats, seven_day: { ...stats, user_cost: 0 } },
    } })
    const local = wrapper.get(localStats)
    const fiveHour = local.get('[data-testid="openai-local-5h"]')
    const sevenDay = local.get('[data-testid="openai-local-7d"]')
    expect(fiveHour.text()).toContain('5h')
    expect(fiveHour.text()).toContain('10 req')
    expect(fiveHour.text()).toContain('500')
    expect(fiveHour.text()).toContain('A $1.00')
    expect(fiveHour.text()).not.toContain('U $')
    expect(sevenDay.text()).toContain('7d')
    expect(sevenDay.text()).toContain('U $0.00')
    expect(wrapper.find(estimatedCost).exists()).toBe(false)
    wrapper.unmount()
  })

  it.each([
    { reason: '没有 7d 桶', minutes: 300, used: 25, cost: 4 },
    { reason: '7d 利用率为零', minutes: 10080, used: 0, cost: 4 },
    { reason: '7d 账号费用为零', minutes: 10080, used: 80, cost: 0 },
  ])('$reason 时保留本地实计费用，不显示周预估', ({ minutes, used, cost }) => {
    const account = makeAccount({ extra: {
      codex_rate_limit_snapshot: { fetched_at: 1800000000, rate_limits_by_limit_id: {
        codex: { primary: { used_percent: used, window_duration_mins: minutes } },
      } },
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account,
      localWindowStats: { seven_day: { requests: 13, tokens: 1000, cost, user_cost: 2, standard_cost: 6 } },
    } })
    const weekly = wrapper.findAll('[data-testid^="openai-rate-limit-"]')
      .find(candidate => candidate.text().includes('7d'))
      ?? wrapper.get('[data-testid="openai-local-7d"]')
    expect(weekly.text()).toContain('7d')
    expect(weekly.text()).toContain(`A $${cost.toFixed(2)}`)
    expect(wrapper.find(estimatedCost).exists()).toBe(false)
    wrapper.unmount()
  })

  it('被动快照的未知卡数和查询后确认的 0 张卡有不同的提示', async () => {
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({ extra: {
      codex_5h_used_percent: 12, account_quality_history: [{ outcome: 'passed' }],
    } }) } })
    const count = () => wrapper.get('[data-testid="openai-reset-credit-count"]').text()
    expect(wrapper.find('[role="listbox"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.accounts.usageWindow.passiveSampled')
    expect(count()).toContain('—')
    expect(resetButton(wrapper).attributes('title')).toContain('resetTooltipNeedQuery')
    await wrapper.setProps({ externalQuotaResult: { fetched_at: 1, cache_persisted: true, rate_limit_reset_credits: { available_count: 0 } } })
    expect(count()).toContain('0')
    expect(resetButton(wrapper).attributes('title')).toContain('resetTooltipNoCredits')
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('首屏采用较新的推送，迟到的旧推送不能覆盖窗口和卡数', async () => {
    const quota = (fetched_at: number, used_percent: number, available_count: number) => ({
      fetched_at,
      rate_limits_by_limit_id: { codex: { primary: { used_percent, window_duration_mins: 300 } } },
      rate_limit_reset_credits: { available_count },
    })
    const account = makeAccount({ extra: { codex_rate_limit_snapshot: quota(1, 23, 1) } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account,
      externalQuotaResult: { ...quota(2, 42, 1), cache_persisted: true }, liveQuotaResult: quota(4, 77, 0),
    } })
    expect(wrapper.text()).toContain('77%')
    await wrapper.setProps({ liveQuotaResult: quota(3, 55, 1) })
    expect(wrapper.emitted('quota-changed')).toBeUndefined()
    expect(wrapper.text()).toContain('77%')
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('手动用卡必须确认，取消不消耗，最早的卡临期时折叠也有提示', async () => {
    const now = Date.now()
    const account = makeAccount({ schedulable: false, quality_auto_paused: true, extra: {
      codex_reset_credit_snapshot: { available_count: 1, credits: [{ expires_at: new Date(now + 3600000).toISOString() }] },
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account, now }, global: { stubs: { ConfirmDialog: confirmation } } })
    expect(wrapper.text()).toContain('admin.accounts.openaiQuotaReset.expiring')
    await resetButton(wrapper).trigger('click')
    await wrapper.get('[data-test="cancel"]').trigger('click')
    expect(resetOpenAIQuota).not.toHaveBeenCalled()
    vi.mocked(resetOpenAIQuota).mockResolvedValue({ code: 'ok', windows_reset: 1, cache_refreshed: true,
      quota: { fetched_at: 1, rate_limit_reset_credits: { available_count: 0 } }, account_state_recovered: false })
    await resetButton(wrapper).trigger('click')
    await wrapper.get('[data-test="confirm"]').trigger('click')
    await flushPromises()
    expect(resetOpenAIQuota).toHaveBeenCalledExactlyOnceWith(account.id)
    expect(wrapper.emitted('quota-changed')).toHaveLength(1)
    expect(wrapper.emitted('account-updated')).toBeUndefined()
    expect(bulkUpdate).not.toHaveBeenCalled()
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    // 行刷新会创建同值的新对象，不代表卡片真的补发了。
    await wrapper.setProps({ account: structuredClone(account) })
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('admin.accounts.openaiQuotaReset.resetSuccess')
    wrapper.unmount()
  })

  it('用卡后回读失败，即使账号响应仍带旧卡也继续禁用，直到重新查询', async () => {
    const account = makeAccount({ extra: { codex_reset_credit_snapshot: {
      available_count: 1, credits: [{ expires_at: new Date(Date.now() + 3600000).toISOString() }]
    } } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account }, global: { stubs: { ConfirmDialog: confirmation } } })
    vi.mocked(resetOpenAIQuota).mockResolvedValueOnce({
      code: 'ok', windows_reset: 1, cache_refreshed: false, account_state_recovered: true,
      account, warning_code: 'reset_credit_cache_refresh_failed',
    })
    await resetButton(wrapper).trigger('click')
    await wrapper.get('[data-test="confirm"]').trigger('click')
    await flushPromises()
    await wrapper.setProps({ account: structuredClone(account) })
    expect(wrapper.text()).toContain('admin.accounts.openaiQuotaReset.resetCacheRefreshFailed')
    expect(wrapper.get('[data-testid="openai-reset-credit-count"]').text()).toContain('—')
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    vi.mocked(refreshOpenAIQuota).mockResolvedValueOnce({
      fetched_at: 10, cache_persisted: true, rate_limit_reset_credits: { available_count: 0 },
    })
    await wrapper.get('[data-testid="openai-primary-query"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="openai-reset-credit-count"]').text()).toContain('0')
    expect(wrapper.text()).not.toContain('admin.accounts.openaiQuotaReset.resetCacheRefreshFailed')
    expect(wrapper.emitted('quota-changed')).toHaveLength(2)
    wrapper.unmount()
  })

  it('确认期间卡片到期，不提交重置', async () => {
    const now = Date.now()
    const account = makeAccount({ extra: { codex_reset_credit_snapshot: {
      available_count: 1, credits: [{ expires_at: new Date(now + 10000).toISOString() }]
    } } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account, now }, global: { stubs: { ConfirmDialog: confirmation } } })
    await resetButton(wrapper).trigger('click')
    const spy = vi.spyOn(Date, 'now').mockReturnValue(now + 10001)
    try {
      await wrapper.get('[data-test="confirm"]').trigger('click')
      expect(resetOpenAIQuota).not.toHaveBeenCalled()
      expect(wrapper.get('[role="alert"]').text()).toContain('admin.accounts.openaiQuotaReset.noCreditsAvailable')
      expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    } finally {
      spy.mockRestore()
      wrapper.unmount()
    }
  })

  it('自动用卡条件改变或换号时撤销待确认操作，关闭期间仍可查看原阈值', async () => {
    const account = makeAccount({ extra: { auto_reset_credit_7d_threshold: 0.85 } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account }, global: { stubs: { ConfirmDialog: confirmation } } })
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.get('[data-testid="openai-usage-details"]').text()).toContain('7d ≥ 85%')
    await wrapper.get(autoToggle).trigger('click')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    await wrapper.setProps({ account: makeAccount({ extra: { auto_reset_credit_7d_threshold: 0.75 } }) })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    await wrapper.get(autoToggle).trigger('click')
    await wrapper.setProps({ account: makeAccount({ id: 2, extra: { auto_reset_credit_7d_threshold: 0.75 } }) })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(bulkUpdate).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('快捷开关只提交当前账号总开关，保留 7d 阈值、停调及答题历史', async () => {
    const account = makeAccount({ schedulable: false, quality_auto_paused: true, extra: {
      account_quality_history: [{ answer_outcome: 'wrong' }],
      auto_reset_credit_5h_disabled: true, auto_reset_credit_7d_threshold: 0.85,
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account }, global: { stubs: { ConfirmDialog: confirmation } } })
    vi.mocked(bulkUpdate).mockResolvedValue({ success: 1, failed: 0, results: [{ account_id: 1, success: true }] })
    await wrapper.get(autoToggle).trigger('click')
    await wrapper.get('[data-test="cancel"]').trigger('click')
    expect(bulkUpdate).not.toHaveBeenCalled()
    await wrapper.get(autoToggle).trigger('click')
    await wrapper.get('[data-test="confirm"]').trigger('click')
    await flushPromises()
    expect(bulkUpdate).toHaveBeenCalledExactlyOnceWith([1], { extra: { auto_reset_credit_enabled: true } })
    const enabled = { ...account, extra: { ...account.extra, auto_reset_credit_enabled: true } }
    expect(wrapper.emitted('account-updated')).toEqual([[enabled]])
    await wrapper.setProps({ account: enabled })
    expect(wrapper.get(autoToggle).attributes('aria-checked')).toBe('true')
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.text()).toContain('admin.accounts.autoResetCredit.inactive')
    await wrapper.get(autoToggle).trigger('click')
    await flushPromises()
    expect(bulkUpdate).toHaveBeenLastCalledWith([1], { extra: { auto_reset_credit_enabled: false } })
    expect(resetOpenAIQuota).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('在途开关请求不重复提交，换账号后忽略迟到的成功结果', async () => {
    let resolve!: (value: Awaited<ReturnType<typeof bulkUpdate>>) => void
    vi.mocked(bulkUpdate).mockReturnValueOnce(new Promise(done => { resolve = done }))
    const account = makeAccount({ extra: { auto_reset_credit_enabled: true } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    await wrapper.get(autoToggle).trigger('click')
    expect(wrapper.get(autoToggle).attributes('disabled')).toBeDefined()
    await wrapper.get(autoToggle).trigger('click')
    expect(bulkUpdate).toHaveBeenCalledTimes(1)
    await wrapper.setProps({ account: makeAccount({ id: 2 }) })
    resolve({ success: 1, failed: 0, results: [{ account_id: 1, success: true }] })
    await flushPromises()
    expect(wrapper.emitted('account-updated')).toBeUndefined()
    expect(wrapper.get(autoToggle).attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })

  it('单账号更新失败不翻转开关，影子账号不展示开关', async () => {
    const account = makeAccount({ extra: { auto_reset_credit_enabled: true } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    vi.mocked(bulkUpdate).mockResolvedValueOnce({ success: 0, failed: 1, results: [{ account_id: 1, success: false }] })
    await wrapper.get(autoToggle).trigger('click')
    await flushPromises()
    expect(wrapper.get(autoToggle).attributes('aria-checked')).toBe('true')
    expect(wrapper.get('[role="alert"]').text()).toContain('admin.accounts.autoResetCredit.saveFailed')
    expect(wrapper.emitted('account-updated')).toBeUndefined()
    await wrapper.setProps({ account: makeAccount({ id: 2, parent_account_id: 1 }) })
    expect(wrapper.find(autoToggle).exists()).toBe(false)
    wrapper.unmount()
  })
})

describe('OpenAIQuotaResetCell — 外审 F6:影子禁用重置', () => {
  const spark = { parent_account_id: 100, quota_dimension: 'spark' }
  const bucket = (used_percent: number) => ({ primary: { used_percent, window_duration_mins: 300 } })
  const legacy = (used_percent: number) => ({
    allowed: true, limit_reached: false,
    primary_window: { used_percent, limit_window_seconds: 18000, reset_after_seconds: 600, reset_at: 1900000000 },
  })
  const mixed = { fetched_at: 1, rate_limits_by_limit_id: {
    codex: bucket(91), codex_bengalfox: { ...bucket(22), secondary: { used_percent: 33, window_duration_mins: 10080 } },
  } }
  const windows = '[data-testid="openai-rate-limit-buckets"]'

  it('同一份持久化快照按账号选择主窗口，母账号仍保留其他桶详情', async () => {
    const extra = { codex_rate_limit_snapshot: mixed }
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({ ...spark, extra }) } })
    expect(wrapper.get(windows).text()).toMatch(/5h.*22%.*7d.*33%/)
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.text()).not.toContain('91%')
    await wrapper.setProps({ account: makeAccount({ id: 100, extra }) })
    expect(wrapper.get(windows).text()).toContain('91%')
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.get('[data-testid="openai-extra-windows"]').text()).toContain('22%')
    wrapper.unmount()
  })

  it('影子手查优先显式 Spark 计量项，实时推送和批查都不借母账号额度', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValueOnce({
      ...mixed, cache_persisted: true, rate_limit: legacy(98),
      additional_rate_limits: [{ metered_feature: 'codex_bengalfox', limit_name: 'Spark', rate_limit: legacy(45) }],
    })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount(spark) } })
    await wrapper.get('[data-testid="openai-primary-query"]').trigger('click')
    await flushPromises()
    expect(wrapper.get(windows).text()).toMatch(/5h.*45%/)
    await wrapper.setProps({ liveQuotaResult: { ...mixed, fetched_at: 2 } })
    expect(wrapper.get(windows).text()).toContain('22%')
    await wrapper.setProps({ liveQuotaResult: { fetched_at: 3, rate_limit: legacy(99) } })
    expect(wrapper.find(windows).exists()).toBe(false)
    await wrapper.setProps({ externalQuotaResult: {
      fetched_at: 4, cache_persisted: true, rate_limits_by_limit_id: { codex: bucket(90), other: bucket(80) },
    } })
    expect(wrapper.find(windows).exists()).toBe(false)
    wrapper.unmount()
  })

  it('刷新列表后仍能从仅含 Spark 计量项的快照回放窗口', () => {
    const snapshot = {
      fetched_at: 1,
      additional_rate_limits: [{ metered_feature: 'codex_bengalfox', limit_name: 'Spark', rate_limit: legacy(45) }],
    }
    const account = makeAccount({ ...spark, extra: { codex_rate_limit_snapshot: snapshot } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    expect(wrapper.get(windows).text()).toMatch(/5h.*45%/)
    wrapper.unmount()
  })

  it('影子行自己的规范化窗口不被母账号持久化的单桶抢占', () => {
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({ ...spark, extra: {
      codex_5h_used_percent: 16, codex_rate_limit_snapshot: { fetched_at: 1, rate_limit: legacy(91) },
    } }) } })
    expect(wrapper.get(windows).text()).toMatch(/5h.*16%/)
    wrapper.unmount()
  })

  it('影子账号(parent_account_id 非空)的 reset 按钮被禁用且提示在母账号重置', () => {
    const account = makeAccount({ parent_account_id: 100 })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })

    const btn = resetButton(wrapper)
    expect(btn.attributes('disabled')).toBeDefined()
    expect(btn.attributes('title')).toBe('admin.accounts.openaiQuotaReset.resetTooltipShadow')
    wrapper.unmount()
  })

  it('普通账号(无 parent_account_id)未查询时禁用原因是「需先查询」而非影子提示', () => {
    const account = makeAccount({ parent_account_id: null })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })

    const btn = resetButton(wrapper)
    // 未加载数据时本就 disabled(无次数),但提示语必须是 needQuery,不得是 shadow 提示。
    expect(btn.attributes('title')).toBe('admin.accounts.openaiQuotaReset.resetTooltipNeedQuery')
    wrapper.unmount()
  })

  it('查询后默认折叠，展开用量详情可按到期时间查看全部卡片', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limit_reset_credits: {
        available_count: 3,
        credits: [
          { expires_at: '2026-07-05T04:05:06Z' },
          { expires_at: '2026-07-03T04:05:06Z' },
          { expires_at: 'not-a-date' },
        ],
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const account = makeAccount({ parent_account_id: null })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })

    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()

    expect(refreshOpenAIQuota).toHaveBeenCalledWith(1)
    expect(wrapper.find('[data-testid="reset-credit-expiry-details"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('not-a-date')

    const toggle = wrapper.find(detailsToggle)
    expect(toggle.exists()).toBe(true)
    expect(toggle.attributes('aria-expanded')).toBe('false')
    await toggle.trigger('click')

    expect(toggle.attributes('aria-expanded')).toBe('true')
    const dates = wrapper.get('[data-testid="reset-credit-expiry-details"]').findAll('time')
    expect(dates.map(date => date.attributes('datetime'))).toEqual([
      '2026-07-03T04:05:06Z', '2026-07-05T04:05:06Z', 'not-a-date',
    ])
    expect(wrapper.text()).toContain('not-a-date')
    expect(wrapper.text()).not.toContain('undefined')
    wrapper.unmount()
  })

  it('只有一张重置卡时，详情展示唯一到期日期', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limit_reset_credits: {
        available_count: 1,
        credits: [
          { expires_at: '2026-07-03T04:05:06Z' },
        ],
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const account = makeAccount({ parent_account_id: null })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })

    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="reset-credit-expiry-details"]').exists()).toBe(false)
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.get('[data-testid="reset-credit-expiry-details"] time').attributes('datetime')).toBe('2026-07-03T04:05:06Z')
    wrapper.unmount()
  })

  it('从账号缓存恢复次数时会丢弃过期卡并收紧可用次数', async () => {
    const dateNowSpy = vi.spyOn(Date, 'now').mockReturnValue(Date.parse('2026-08-05T00:00:00Z'))
    const account = makeAccount({
      extra: {
        codex_reset_credit_snapshot: {
          available_count: 2,
          credits: [
            { expires_at: '2026-08-01T00:00:00Z' },
            { expires_at: '2026-08-10T00:00:00Z' },
          ],
        },
      },
    })

    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })

    try {
      expect(wrapper.get('[data-testid="openai-reset-credit-count"]').text()).toContain('1')
      expect(resetButton(wrapper).attributes('disabled')).toBeUndefined()
      await wrapper.get(detailsToggle).trigger('click')
      expect(wrapper.findAll('[data-testid="reset-credit-expiry-details"] time')).toHaveLength(1)
      expect(wrapper.get('[data-testid="reset-credit-expiry-details"] time').attributes('datetime')).toBe('2026-08-10T00:00:00Z')
    } finally {
      wrapper.unmount()
      dateNowSpy.mockRestore()
    }
  })

  it('实时查询成功但缓存写入失败时仍显示次数并给出局部失败提示', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limit_reset_credits: {
        available_count: 1,
        credits: [],
      },
      fetched_at: 1770000000,
      cache_persisted: false,
    })
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}) },
    })

    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="openai-reset-credit-count"]').text()).toContain('1')
    expect(wrapper.text()).toContain('admin.accounts.openaiQuotaReset.refreshCachePersistFailed')
    wrapper.unmount()
  })

  it('查询后展示 App Server 返回的多个 rate-limit 桶', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limits_by_limit_id: {
        codex: {
          limit_id: 'codex',
          limit_name: null,
          primary: {
            used_percent: 25,
            window_duration_mins: 15,
            resets_at: 1730947200,
          },
        },
        codex_other: {
          limit_id: 'codex_other',
          limit_name: 'codex_other',
          primary: {
            used_percent: 42,
            window_duration_mins: 60,
            resets_at: 1730950800,
          },
        },
      },
      rate_limit_reset_credits: { available_count: 0, credits: [] },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}) },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'color'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}|{{ resetsAt }}</div>',
          },
        },
      },
    })

    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="openai-rate-limit-buckets"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('15m|25|2024-11-07T02:40:00.000Z')
    expect(wrapper.text()).toContain('codex_other 1h|42|2024-11-07T03:40:00.000Z')
    expect(wrapper.text()).toContain('15m')
    expect(wrapper.text()).toContain('1h')
    wrapper.unmount()
  })

  it('账号行自动刷新替换 extra 后仍保留已查询的桶百分比', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limits_by_limit_id: {
        codex: {
          limit_id: 'codex',
          primary: {
            used_percent: 100,
            window_duration_mins: 10080,
            resets_at: 1730947200,
          },
        },
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}) },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}</div>',
          },
        },
      },
    })

    await wrapper.find('[data-testid="openai-primary-query"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('7d|100')

    await wrapper.setProps({
      account: makeAccount({
        extra: {
          codex_reset_credit_snapshot: {
            available_count: 0,
            credits: [],
          },
        },
      }),
    })
    await flushPromises()

    expect(wrapper.text()).toContain('7d|100')
    wrapper.unmount()
  })

  it('账号列表携带持久化桶快照时首屏直接显示百分比', () => {
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: {
        account: makeAccount({
          id: 1900,
          extra: {
            codex_rate_limit_snapshot: {
              fetched_at: 1770000000,
              rate_limits_by_limit_id: {
                codex: {
                  limit_id: 'codex',
                  primary: {
                    used_percent: 88,
                    window_duration_mins: 10080,
                    resets_at: 1730947200,
                  },
                },
              },
            },
          },
        }),
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}</div>',
          },
        },
      },
    })

    expect(wrapper.text()).toContain('7d|88')
    wrapper.unmount()
  })

  it('没有主动快照时按规范化窗口显示被动额度并标明来源', () => {
    const sampledAt = new Date().toISOString()
    const fiveHourReset = new Date(Date.now() + 5 * 60 * 60 * 1000).toISOString()
    const sevenDayReset = new Date(Date.now() + 7 * 24 * 60 * 60 * 1000).toISOString()
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: {
        account: makeAccount({
          id: 1901,
          extra: {
            codex_usage_updated_at: sampledAt,
            codex_5h_used_percent: 21,
            codex_5h_window_minutes: 300,
            codex_5h_reset_at: fiveHourReset,
            codex_7d_used_percent: 54,
            codex_7d_window_minutes: 10080,
            codex_7d_reset_at: sevenDayReset
          }
        })
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}</div>'
          }
        }
      }
    })

    expect(wrapper.text()).toContain('5h|21')
    expect(wrapper.text()).toContain('7d|54')
    expect(wrapper.text()).toContain('admin.accounts.usageWindow.passiveSampled')
    expect(refreshOpenAIQuota).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('主动持久化桶优先于可能不同的被动响应头快照', () => {
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: {
        account: makeAccount({
          id: 1902,
          extra: {
            codex_5h_used_percent: 91,
            codex_5h_window_minutes: 300,
            codex_rate_limit_snapshot: {
              fetched_at: 1770000000,
              rate_limits_by_limit_id: {
                codex: {
                  limit_id: 'codex',
                  primary: {
                    used_percent: 24,
                    window_duration_mins: 300
                  }
                }
              }
            }
          }
        })
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}</div>'
          }
        }
      }
    })

    expect(wrapper.text()).toContain('5h|24')
    expect(wrapper.text()).not.toContain('5h|91')
    expect(wrapper.text()).not.toContain('admin.accounts.usageWindow.passiveSampled')
    wrapper.unmount()
  })

  it('窗口已过重置点且没有新采样时，主被动数据都不当成现值，也不据此估算费用', () => {
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: {
        account: makeAccount({
          id: 1903,
          extra: {
            codex_5h_used_percent: 0,
            codex_5h_reset_at: '2020-01-01T00:00:00Z',
            codex_rate_limit_snapshot: { fetched_at: 1, rate_limits_by_limit_id: {
              codex: { primary: { used_percent: 100, window_duration_mins: 10080, resets_at: 2 } },
            } },
          }
        }),
        localWindowStats: { seven_day: { requests: 13, tokens: 1000, cost: 4, user_cost: 2, standard_cost: 6 } },
      },
    })

    const bars = wrapper.get(windows).text()
    expect(bars).toMatch(/5h.*—.*usage.resetPending.*7d.*—.*usage.resetPending/)
    expect(bars).not.toContain('%')
    expect(bars).toContain('A $4.00')
    expect(wrapper.find(estimatedCost).exists()).toBe(false)
    wrapper.unmount()
  })

  it('主查询也会刷新父组件提供的本地计数', async () => {
    const queryLocalUsage = vi.fn().mockResolvedValue(undefined)
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limits_by_limit_id: {
        codex: {
          limit_id: 'codex',
          primary: {
            used_percent: 25,
            window_duration_mins: 10080,
            resets_at: 1730947200,
          },
        },
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}), queryLocalUsage },
    })

    await wrapper.find('[data-testid="openai-primary-query"]').trigger('click')
    await flushPromises()

    expect(queryLocalUsage).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('父组件提供查询按钮时，次数只作为只读徽章显示', () => {
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}) },
      slots: {
        'pre-actions': '<button data-testid="parent-query">查询</button>',
      },
    })

    expect(wrapper.find('[data-testid="parent-query"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="openai-reset-credit-count"]').element.tagName).toBe('SPAN')
    expect(wrapper.find('[data-testid="openai-secondary-quota-query"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('查询后本地窗口常驻，服务端 Token 计数仅在展开详情后显示', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limits_by_limit_id: {
        codex: {
          limit_id: 'codex',
          primary: {
            used_percent: 25,
            window_duration_mins: 300,
            resets_at: 1730947200,
          },
        },
      },
      server_token_usage: {
        summary: {
          lifetime_tokens: 1234,
          peak_daily_tokens: 456,
          longest_running_turn_seconds: 12,
          current_streak_days: 3,
          longest_streak_days: 7,
        },
        current_reset_cycle_tokens: 777,
        current_reset_cycle_window_minutes: 10080,
        current_reset_cycle_limit_id: 'codex',
        current_reset_cycle_approximate: false,
        daily_usage_buckets: [{ start_date: '2026-08-23', tokens: 321 }],
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const wrapper = mount(OpenAIQuotaResetCell, {
      props: {
        account: makeAccount({}),
        localWindowStats: {
          five_hour: {
            requests: 16,
            tokens: 900,
            cost: 0.09,
            standard_cost: 0.09,
            user_cost: 0.04,
          },
        },
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'windowStats', 'color'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}|{{ windowStats?.requests }}|{{ windowStats?.tokens }}|{{ windowStats?.cost }}|{{ windowStats?.user_cost }}</div>',
          },
        },
      },
    })

    await wrapper.get('[data-testid="openai-primary-query"]').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('5h|25')
    const local = wrapper.get('.rate-limit-bar')
    expect(local.text()).toContain('|16|900|0.09|0.04')
    expect(wrapper.find('[data-testid="openai-local-7d"]').exists()).toBe(false)
    expect(wrapper.find(estimatedCost).exists()).toBe(false)
    const serverUsage = '[data-testid="openai-server-token-usage"]'
    expect(wrapper.find(serverUsage).exists()).toBe(false)
    await wrapper.get(detailsToggle).trigger('click')
    const server = wrapper.get('[data-testid="openai-usage-details"]').get(serverUsage)
    expect(server.text()).toContain('admin.accounts.openaiQuotaReset.serverUsageFields.lifetimeTokens: 1.2K')
    expect(server.text()).toContain('admin.accounts.openaiQuotaReset.serverUsageFields.currentResetCycleTokens (7d): 777')
    expect(server.text()).toContain('admin.accounts.openaiQuotaReset.serverUsageFields.dailyBucket 2026-08-23: 321')
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.find(serverUsage).exists()).toBe(false)
    expect(wrapper.get('.rate-limit-bar').text()).toContain('|16|900|0.09|0.04')
    wrapper.unmount()
  })

  it('未知桶保留英文原字段和值而不静默丢弃', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limits_by_limit_id: {
        'gpt-aaa': {
          limit_id: 'gpt-aaa',
          raw_value: 100,
        },
        future: {
          limitId: 'future',
          raw_fields: {
            windowDurationMins: 100,
            newField: 'keep-me',
          },
        },
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({}) } })
    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()

    await wrapper.get(detailsToggle).trigger('click')
    const buckets = wrapper.get('[data-testid="openai-extra-windows"]')
    expect(buckets.text()).toContain('gpt-aaa')
    expect(buckets.text()).toContain('100')
    expect(buckets.text()).toContain('windowDurationMins: 100')
    expect(buckets.text()).toContain('newField: keep-me')
    wrapper.unmount()
  })

  it('直接收到标量未知桶时也按原始英文键值显示', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rateLimitsByLimitId: { 'gpt-aaa': 100 },
      fetched_at: 1770000000,
      cache_persisted: true,
    })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({}) } })
    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.get('[data-testid="openai-extra-windows"]').text()).toContain('gpt-aaa: 100')
    wrapper.unmount()
  })

  it('兼容直接传入的 camelCase App Server 字段', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rateLimitsByLimitId: {
        codex_other: {
          limitId: 'codex_other',
          limitName: 'Other',
          primary: {
            usedPercent: 11,
            windowDurationMins: 30,
            resetsAt: 1730950800,
          },
        },
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}) },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'color'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}</div>',
          },
        },
      },
    })

    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('Other 30m|11')
    expect(wrapper.text()).toContain('30m')
    wrapper.unmount()
  })

  it('没有多桶时回退显示旧的单桶窗口', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limit: {
        allowed: true,
        limit_reached: false,
        primary_window: {
          used_percent: 63,
          limit_window_seconds: 18000,
          reset_after_seconds: 1200,
          reset_at: 1730947200,
        },
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}) },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'color'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}</div>',
          },
        },
      },
    })

    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('5h|63')
    wrapper.unmount()
  })

  it('按 windowDurationMins 标注仅返回的周窗口', async () => {
    vi.mocked(refreshOpenAIQuota).mockResolvedValue({
      rate_limits_by_limit_id: {
        codex: {
          limit_id: 'codex',
          primary: {
            used_percent: 33,
            window_duration_mins: 10080,
            resets_at: 1730950800,
          },
        },
      },
      fetched_at: 1770000000,
      cache_persisted: true,
    })

    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}) },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'color'],
            template: '<div class="rate-limit-bar">{{ label }}|{{ utilization }}</div>',
          },
        },
      },
    })

    await wrapper.findAll('button')[0].trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('7d|33')
    expect(wrapper.text()).not.toContain('10080m')
    wrapper.unmount()
  })
})

describe('OpenAI quota observation freshness', () => {
  const quota = (fetched_at: number, used_percent: number) => ({
    fetched_at, rate_limits_by_limit_id: { codex: { primary: { used_percent, window_duration_mins: 300 } } },
  })

  const windows = '[data-testid="openai-rate-limit-buckets"]'
  const at = Math.floor(Date.now() / 1000)
  const iso = (seconds: number) => new Date(seconds * 1000).toISOString()
  const cached = {
    fetched_at: at - 600, rate_limits_by_limit_id: {
      codex: {
        primary: { used_percent: 100, window_duration_mins: 300, resets_at: at - 300 },
        secondary: { used_percent: 28, window_duration_mins: 10080, resets_at: at + 604000 },
      },
      other: { primary: { used_percent: 77, window_duration_mins: 300 } },
    },
  }

  it('历史停调账号跨窗后的 0% 覆盖旧 100%，不拿共享采样时间覆盖同一周的 28%', async () => {
    const account = makeAccount({ schedulable: false, extra: {
      codex_rate_limit_snapshot: cached, codex_usage_updated_at: iso(at),
      codex_5h_used_percent: 0, codex_5h_reset_at: iso(at + 18000),
      codex_7d_used_percent: 15, codex_7d_reset_at: iso(at + 604000),
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    expect(wrapper.get(windows).text()).toMatch(/5h0%.*7d28%/)
    expect(wrapper.get(windows).text()).not.toContain('usage.resetPending')
    await wrapper.get(detailsToggle).trigger('click')
    expect(wrapper.get('[data-testid="openai-extra-windows"]').text()).toContain('77%')
    expect(wrapper.get('[data-testid="openai-quota-observed-at"] time').attributes('datetime')).toBe(iso(at))
    expect(refreshOpenAIQuota).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('没有绝对截止时间时相对秒数从原采样时间计算', () => {
    const account = makeAccount({ extra: {
      codex_rate_limit_snapshot: { fetched_at: at - 300, rate_limits_by_limit_id: {
        codex: { primary: { used_percent: 100, window_duration_mins: 300, reset_after_seconds: 120 } },
      } },
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    expect(wrapper.get(windows).text()).toContain('usage.resetPending')
    expect(wrapper.get(windows).text()).not.toContain('100%')
    wrapper.unmount()
  })

  it('上游明确返回 0% 且尚未开始下一周期时不等待刷新', () => {
    const account = makeAccount({ extra: {
      codex_5h_observed_at: iso(at - 60), codex_5h_reset_at: iso(at - 60), codex_5h_used_percent: 0,
      codex_rate_limit_snapshot: { fetched_at: at - 120, rate_limits_by_limit_id: {
        codex: { secondary: { used_percent: 0, window_duration_mins: 10080, resets_at: at - 120 } },
      } },
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    expect(wrapper.get(windows).text()).toMatch(/5h0%usage.resetNow.*7d0%usage.resetNow/)
    wrapper.unmount()
  })

  it('仅 5h 有更新时独立选取 7d，迟到的推送只更新有更新证据的窗口', async () => {
    const extra = {
      codex_rate_limit_snapshot: cached, codex_usage_updated_at: iso(at),
      codex_5h_used_percent: 4, codex_5h_reset_at: iso(at + 18000), codex_5h_observed_at: iso(at),
      codex_7d_used_percent: 14, codex_7d_observed_at: iso(at - 700),
    }
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({ extra }) } })
    expect(wrapper.get(windows).text()).toMatch(/5h.*4%.*7d.*28%/)
    await wrapper.setProps({ liveQuotaResult: {
      fetched_at: at - 1, rate_limits_by_limit_id: { codex: {
        primary: { used_percent: 98, window_duration_mins: 300 },
        secondary: { used_percent: 39, window_duration_mins: 10080 },
      } },
    } })
    expect(wrapper.get(windows).text()).toMatch(/5h.*4%.*7d.*39%/)
    await wrapper.setProps({ account: makeAccount({ extra: { ...extra, codex_7d_observed_at: undefined } }) })
    expect(wrapper.get(windows).text()).toMatch(/5h.*4%.*7d.*39%/)
    await wrapper.setProps({ account: makeAccount({ extra: { ...extra, codex_7d_observed_at: iso(at + 1) } }) })
    expect(wrapper.get(windows).text()).toMatch(/5h.*4%.*7d.*14%/)
    wrapper.unmount()
  })

  it.each([99, 100])('手查期间收到新推送，迟到的 %i 秒答复只保留账号恢复和写入警告', async fetchedAt => {
    let finish!: (result: Awaited<ReturnType<typeof refreshOpenAIQuota>>) => void
    vi.mocked(refreshOpenAIQuota).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const account = makeAccount({})
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    const query = wrapper.get('[data-testid="openai-primary-query"]')
    await query.trigger('click')
    await wrapper.setProps({ liveQuotaResult: { ...quota(100, 93), rate_limit_reset_credits: { available_count: 0 } } })
    finish({
      ...quota(fetchedAt, 88), cache_persisted: false, account_auto_enabled: true, account,
      rate_limit_reset_credits: { available_count: 1 },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('93%')
    expect(wrapper.emitted('quota-updated')).toHaveLength(1)
    expect(wrapper.emitted('account-updated')).toEqual([[account]])
    expect(wrapper.text()).toContain('admin.accounts.openaiQuotaReset.refreshCachePersistFailed')
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    // 同一秒内再次手查，没有新推送时也能主动纠正缓存。
    vi.mocked(refreshOpenAIQuota).mockResolvedValueOnce({ ...quota(100, 94), cache_persisted: true })
    await query.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('94%')
    wrapper.unmount()
  })

  it('批量查询和列表快照只接替更旧的窗口，同秒连续推送按到达顺序更新', async () => {
    const row = (at: number, percent: number) => makeAccount({ extra: { codex_rate_limit_snapshot: quota(at, percent) } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: row(99, 70), liveQuotaResult: quota(100, 80) } })
    await wrapper.setProps({ externalQuotaResult: { ...quota(100, 73), cache_persisted: true } })
    expect(wrapper.text()).toContain('80%')
    await wrapper.setProps({ liveQuotaResult: { ...quota(100, 81), rate_limit_reset_credits: { available_count: 1 } } })
    expect(wrapper.text()).toContain('81%')
    await wrapper.setProps({ account: row(101, 82) })
    expect(wrapper.text()).toContain('82%')
    expect(resetButton(wrapper).attributes('disabled')).toBeUndefined()
    await wrapper.setProps({ account: row(99, 74), liveQuotaResult: quota(100, 78) })
    expect(wrapper.text()).toContain('82%')
    await wrapper.setProps({ externalQuotaResult: { ...quota(102, 83), cache_persisted: true } })
    expect(wrapper.text()).toContain('83%')
    wrapper.unmount()
  })

  it('同秒内按采样时间更新，迟到的推送和列表旧窗口都不覆盖恢复结果', async () => {
    const older = { ...quota(at, 100), observed_at: iso(at + 0.2) }
    const newer = { ...quota(at, 10), observed_at: iso(at + 0.8) }
    const row = (snapshot: typeof older) => makeAccount({ extra: {
      codex_rate_limit_snapshot: snapshot, codex_5h_observed_at: older.observed_at, codex_5h_used_percent: 100,
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: row(older) } })
    expect(wrapper.get(windows).text()).toContain('100%')
    await wrapper.setProps({ account: row(newer) })
    expect(wrapper.get(windows).text()).toContain('10%')
    await wrapper.setProps({ liveQuotaResult: older })
    expect(wrapper.get(windows).text()).toContain('10%')
    await wrapper.setProps({ account: row(older) })
    expect(wrapper.get(windows).text()).toContain('10%')
    wrapper.unmount()
  })

  it('用卡回读迟到时更新卡数，但不回滚已收到的更新额度条', async () => {
    const account = makeAccount({})
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account, liveQuotaResult: { ...quota(99, 99), rate_limit_reset_credits: { available_count: 1 } } },
      global: { stubs: { ConfirmDialog: confirmation } },
    })
    let finish!: (result: Awaited<ReturnType<typeof resetOpenAIQuota>>) => void
    vi.mocked(resetOpenAIQuota).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await resetButton(wrapper).trigger('click')
    await wrapper.get('[data-test="confirm"]').trigger('click')
    await wrapper.setProps({ liveQuotaResult: quota(101, 4) })
    finish({
      code: 'ok', windows_reset: 1, cache_refreshed: true, account_state_recovered: false,
      quota: { ...quota(100, 0), rate_limit_reset_credits: { available_count: 0 } },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('4%')
    expect(wrapper.get('[data-testid="openai-reset-credit-count"]').text()).toContain('0')
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('admin.accounts.openaiQuotaReset.resetSuccess')
    wrapper.unmount()
  })

  it('额度窗口采样时间没变时，也要显示独立更新的卡数', async () => {
    const row = (available_count: number) => makeAccount({ extra: {
      codex_rate_limit_snapshot: quota(100, 82),
      codex_reset_credit_snapshot: { available_count, credits: available_count ? [{ expires_at: '2099-01-01T00:00:00Z' }] : [] },
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: row(1) } })
    expect(resetButton(wrapper).attributes('disabled')).toBeUndefined()
    await wrapper.setProps({ account: row(0) })
    expect(wrapper.text()).toContain('82%')
    expect(wrapper.get('[data-testid="openai-reset-credit-count"]').text()).toContain('0')
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('用卡成功但回读失败，只清除旧卡，不抹掉期间到达的新窗口', async () => {
    const wrapper = mount(OpenAIQuotaResetCell, {
      props: { account: makeAccount({}), liveQuotaResult: { ...quota(99, 99), rate_limit_reset_credits: { available_count: 1 } } },
      global: { stubs: { ConfirmDialog: confirmation } },
    })
    let finish!: (result: Awaited<ReturnType<typeof resetOpenAIQuota>>) => void
    vi.mocked(resetOpenAIQuota).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await resetButton(wrapper).trigger('click')
    await wrapper.get('[data-test="confirm"]').trigger('click')
    await wrapper.setProps({ liveQuotaResult: quota(101, 4) })
    finish({
      code: 'ok', windows_reset: 1, cache_refreshed: false, account_state_recovered: false,
      warning_code: 'reset_credit_cache_refresh_failed',
    })
    await flushPromises()
    expect(wrapper.text()).toContain('4%')
    expect(wrapper.get('[data-testid="openai-reset-credit-count"]').text()).toContain('—')
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('迟到的旧列表快照不复活新推送中已经用完的卡', async () => {
    const wrapper = mount(OpenAIQuotaResetCell, { props: {
      account: makeAccount({}),
      liveQuotaResult: { ...quota(101, 7), rate_limit_reset_credits: { available_count: 0 } },
    } })
    await wrapper.setProps({ account: makeAccount({ extra: {
      codex_rate_limit_snapshot: quota(100, 95),
      codex_reset_credit_snapshot: { available_count: 1, credits: [{ expires_at: '2099-01-01T00:00:00Z' }] },
    } }) })
    expect(wrapper.text()).toContain('7%')
    expect(resetButton(wrapper).attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('keeps the observation timestamp and cached bars when a refresh fails', async () => {
    const observedAt = '2026-11-01T01:02:03Z'
    const account = makeAccount({ id: 879001, extra: {
      codex_usage_updated_at: observedAt, codex_5h_used_percent: 45,
      codex_5h_window_minutes: 300, codex_5h_reset_at: new Date(Date.now() + 3600_000).toISOString(),
    } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    await wrapper.get(detailsToggle).trigger('click')
    const timestamp = () => wrapper.get('[data-testid="openai-quota-observed-at"] time').attributes('datetime')
    expect(timestamp()).toBe(new Date(observedAt).toISOString())
    vi.mocked(refreshOpenAIQuota).mockRejectedValueOnce(new Error('fixture upstream unavailable'))
    await wrapper.get('[data-testid="openai-primary-query"]').trigger('click')
    await flushPromises()
    expect(timestamp()).toBe(new Date(observedAt).toISOString())
    expect(wrapper.get('[role="alert"]').text()).toContain('admin.accounts.usageWindow.quotaRefreshFailedCached')
    wrapper.unmount()
  })

  it.each([
    ['重新授权', { credentials: { chatgpt_account_id: 'replacement' } }],
    ['更换代理', { proxy_id: 99 }],
  ])('同一 ID %s后清掉旧快照，并忽略在途的额度查询', async (_, changes) => {
    const account = makeAccount({ id: 879001 })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account, liveQuotaResult: {
      fetched_at: 1770000000,
      rate_limits_by_limit_id: { codex: { limit_id: 'codex', primary: { used_percent: 88, window_duration_mins: 300 } } },
    } } })
    expect(wrapper.text()).toContain('88%')
    let resolve!: (result: Awaited<ReturnType<typeof refreshOpenAIQuota>>) => void
    vi.mocked(refreshOpenAIQuota).mockReturnValueOnce(new Promise(result => { resolve = result }))
    await wrapper.get('[data-testid="openai-primary-query"]').trigger('click')
    await wrapper.setProps({ account: { ...account, ...changes }, liveQuotaResult: null })
    expect(wrapper.text()).not.toContain('88%')
    resolve({ fetched_at: 1770000001, cache_persisted: true,
      rate_limits_by_limit_id: { codex: { limit_id: 'codex', primary: { used_percent: 99, window_duration_mins: 300 } } },
    })
    await flushPromises()
    expect(wrapper.text()).not.toContain('99%')
    expect(wrapper.emitted('quota-updated')).toHaveLength(1)
    wrapper.unmount()
  })

  it('ignores a late quota reply after the row switches accounts and returns', async () => {
    let resolve!: (result: Awaited<ReturnType<typeof refreshOpenAIQuota>>) => void
    vi.mocked(refreshOpenAIQuota).mockReturnValueOnce(new Promise(result => { resolve = result }))
    const account = makeAccount({ id: 879002 })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account } })
    await wrapper.get('[data-testid="openai-primary-query"]').trigger('click')
    await wrapper.setProps({ account: makeAccount({ id: 879003 }) })
    await wrapper.setProps({ account })
    resolve({ fetched_at: 1770000000, cache_persisted: true,
      rate_limits_by_limit_id: { old: { limit_id: 'old', limit_name: 'old-account', primary: { used_percent: 99, window_duration_mins: 300 } } },
    })
    await flushPromises()
    expect(wrapper.text()).not.toContain('old-account')
    expect(wrapper.find('[data-testid="openai-rate-limit-buckets"]').exists()).toBe(false)
    wrapper.unmount()
  })
})

describe('OpenAIQuotaResetCell — 额度查询认证错误', () => {
  const revoked = {
    status: 401, reason: 'OPENAI_QUOTA_UPSTREAM_ERROR', message: 'Token revoked (401)'
  }

  it('影子账号的查询只更新后端确认的母账号', async () => {
    vi.mocked(refreshOpenAIQuota).mockRejectedValueOnce({ ...revoked, metadata: { account_error_id: '100' } })
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({ parent_account_id: 100 }) } })
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('account-error')).toEqual([[{ id: 100, message: revoked.message }]])
    wrapper.unmount()
  })

  it.each([
    revoked,
    { ...revoked, metadata: { account_error_id: '2' } },
    { ...revoked, reason: 'TOKEN_EXPIRED', metadata: { account_error_id: '1' } }
  ])('未确认写入当前账号的错误不改变列表状态 %j', async (failure) => {
    vi.mocked(refreshOpenAIQuota).mockRejectedValueOnce(failure)
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account: makeAccount({}) } })
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('account-error')).toBeUndefined()
    expect(wrapper.text()).toContain(revoked.message)
    wrapper.unmount()
  })
})
