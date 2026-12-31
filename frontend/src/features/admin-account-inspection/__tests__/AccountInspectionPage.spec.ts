import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { getOverview, runInspection, updateSettings, showSuccess } = vi.hoisted(() => ({
  getOverview: vi.fn(),
  runInspection: vi.fn(),
  updateSettings: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('../data/datasources/accountInspectionDatasource', () => ({
  getOverview,
  runInspection,
  updateSettings,
}))

vi.mock('@/core/stores/appStore', () => ({
  useAppStore: () => ({ showSuccess }),
}))

vi.mock('@/core/utils/apiError', () => ({
  extractApiErrorMessage: (_error: unknown, fallback: string) => fallback,
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

import AccountInspectionPage from '../presentation/pages/AccountInspectionPage.vue'
import { performanceDraft, performanceError } from '../presentation/widgets/performancePolicy'

const overviewWithHealthyResult = {
  settings: {
    enabled: true,
    interval_minutes: 60,
    auto_disable: false,
    lookback_minutes: 60,
    min_requests: 1,
    ttft_threshold_ms: 30_000,
    success_rate_threshold: 0.6,
    oauth_quota_check_enabled: true,
    api_key_quota_check_enabled: true,
    api_key_min_cache_hit_rate: 0,
    api_key_max_rate_multiplier: 0,
    api_key_min_remaining_quota: 0,
  },
  run: {
    status: 'succeeded',
    summary: {
      inspected: 1,
      healthy: 1,
      flagged: 0,
      disabled: 0,
      already_disabled: 0,
      oauth_accounts: 1,
      api_key_accounts: 0,
    },
  },
  results: {
    // Deliberately omit `reasons`, matching the legacy backend payload.
    items: [{
      account_id: 1,
      name: 'healthy-account',
      platform: 'openai',
      type: 'oauth',
      status: 'healthy',
      schedulable: true,
      action: 'none',
      total_requests: 2,
      successful_requests: 2,
      observed_at: '2026-08-21T00:00:00Z',
    }],
    total: 1,
    page: 1,
    page_size: 50,
    pages: 1,
  },
}

function mountPage(errors: unknown[]) {
  return mount(AccountInspectionPage, {
    global: {
      config: { errorHandler: (error: unknown) => errors.push(error) },
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        Icon: { template: '<span />' },
        Toggle: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template: '<button type="button" :aria-checked="modelValue" @click="$emit(\'update:modelValue\', !modelValue)" />',
        },
        Pagination: { template: '<div />' },
      },
    },
  })
}

describe('AccountInspectionPage', () => {
  beforeEach(() => {
    getOverview.mockReset()
    runInspection.mockReset()
    updateSettings.mockReset()
    showSuccess.mockReset()
    getOverview.mockResolvedValue(overviewWithHealthyResult)
  })

  it('keeps rendering when a healthy result omits reasons', async () => {
    const errors: unknown[] = []
    const wrapper = mountPage(errors)
    await flushPromises()

    expect(getOverview).toHaveBeenCalledTimes(1)
    expect(errors).toEqual([])
    expect(wrapper.text()).toContain('healthy-account')
    expect(wrapper.text()).toContain('admin.accountInspection.results.healthy')
    expect(wrapper.find('tbody details').exists()).toBe(false)
    expect(wrapper.get<HTMLDetailsElement>('#account-performance').element.open).toBe(false)
  })

  it('expands and scrolls to the global policy when linked from an account row', async () => {
    const previousUrl = window.location.href
    const frame = vi.spyOn(window, 'requestAnimationFrame').mockImplementation(() => 1)
    try {
      window.history.replaceState(null, '', '/admin/account-inspection#account-performance')
      const wrapper = mountPage([])
      await flushPromises()
      const panel = wrapper.get<HTMLDetailsElement>('#account-performance').element
      expect(panel.open).toBe(true)
      const scroll = vi.fn()
      panel.scrollIntoView = scroll
      for (const [callback] of frame.mock.calls.slice()) callback(0)
      expect(scroll).toHaveBeenCalledWith({ block: 'start' })
      wrapper.unmount()
    } finally {
      window.history.replaceState(null, '', previousUrl)
      frame.mockRestore()
    }
  })

  it('keeps legacy policies off by default and saves independent scoring without activating monitoring', async () => {
    updateSettings.mockImplementation(async value => value)
    const wrapper = mountPage([])
    await flushPromises()
    const field = (key: string) => wrapper.get(`[data-test="performance-${key}"]`)
    expect(field('enabled').attributes('aria-checked')).toBe('false')
    expect(field('auto_disable').attributes('aria-checked')).toBe('false')
    expect(field('scheduling_enabled').attributes('aria-checked')).toBe('false')
    expect((field('window_minutes').element as HTMLInputElement).value).toBe('60')
    await field('cache_percent-min').setValue('70')
    await field('cache_percent-min').setValue('')
    await field('http_error_percent-max').setValue('0')
    await field('scheduling_enabled').trigger('click')
    await wrapper.get('[data-test="save-inspection"]').trigger('click')
    expect(updateSettings).not.toHaveBeenCalled()
    expect(wrapper.get('[role="alert"]').text()).toContain('missingWeight')
    expect(wrapper.get('details').attributes('open')).toBeDefined()
    await field('cache_weight').setValue('1.5')
    await wrapper.get('[data-test="save-inspection"]').trigger('click')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith({
      ...overviewWithHealthyResult.settings,
      performance: {
        ...performanceDraft(), http_error_percent: { min: null, max: 0 }, scheduling_enabled: true, cache_weight: 1.5,
      },
    })
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(showSuccess).toHaveBeenCalledOnce()
  })

  it('round-trips inactive weights and thresholds and preserves unsaved edits on refresh', async () => {
    const performance = performanceDraft({
      enabled: true, min_samples: 9, window_minutes: 120, ws_disconnect_weight: 2.5,
      cache_percent: { min: 40, max: 60 }, ttft_ms: { min: null, max: 1750.5 },
    })
    getOverview.mockResolvedValue({ ...overviewWithHealthyResult, settings: { ...overviewWithHealthyResult.settings, performance } })
    updateSettings.mockImplementation(async value => value)
    const wrapper = mountPage([])
    await flushPromises()
    const minimum = wrapper.get<HTMLInputElement>('[data-test="performance-cache_percent-min"]')
    expect(minimum.element.value).toBe('40')
    await minimum.setValue('80')
    await wrapper.get('header button').trigger('click')
    await flushPromises()
    expect(minimum.element.value).toBe('80')
    expect(performance.cache_percent.min).toBe(40)
    await wrapper.get('[data-test="save-inspection"]').trigger('click')
    expect(wrapper.get('[role="alert"]').text()).toContain('validation.order')
    expect(updateSettings).not.toHaveBeenCalled()
    await minimum.setValue('60')
    await wrapper.get('[data-test="performance-enabled"]').trigger('click')
    await wrapper.get('[data-test="save-inspection"]').trigger('click')
    expect(updateSettings.mock.calls[0][0].performance).toEqual({
      ...performance, enabled: false, cache_percent: { min: 60, max: 60 },
    })
  })

  it('explains triggered limits and shows zero observations separately from empty samples', async () => {
    getOverview.mockResolvedValue({
      ...overviewWithHealthyResult,
      results: {
        ...overviewWithHealthyResult.results,
        items: [{
          ...overviewWithHealthyResult.results.items[0],
          reasons: ['performance_cache_percent_below_min', 'performance_quality_error_percent_above_max'],
          performance: {
            window_minutes: 30, avg_cache_hit_rate: 0, cache_samples: 5, avg_tps: 42.5, tps_samples: 10,
            avg_ttft_ms: 113, ttft_samples: 0, quality_window: { wrong: 2, total: 8 },
            transport: { http_responses: 0, http_errors: 0, ws_turns: 10, ws_disconnects: 1 },
          },
        }],
      },
    })
    const wrapper = mountPage([])
    await flushPromises()
    const row = wrapper.get('tbody tr')
    expect(row.text()).toContain('admin.accountInspection.performance.below')
    expect(row.text()).toContain('admin.accountInspection.performance.above')
    expect(row.get('details').attributes('open')).toBeDefined()
    expect(row.findAll('dd').map(dd => dd.text())).toEqual(['42.5 (10)', '—', '0.0% (5)', '25.0% (8)', '—', '10.0% (10)'])
  })

  it('validates each policy field before serialization', () => {
    expect(performanceError(performanceDraft({ window_minutes: 1440, min_samples: 10000 }))).toBeNull()
    expect(performanceError(performanceDraft({ window_minutes: 1.2 }))).toBe('window')
    expect(performanceError(performanceDraft({ min_samples: 0 }))).toBe('samples')
    expect(performanceError(performanceDraft({ target_tps: 0 }))).toBe('targets')
    expect(performanceError(performanceDraft({ target_ttft_ms: Infinity }))).toBe('targets')
    expect(performanceError(performanceDraft({ tps_weight: -1 }))).toBe('weights')
    expect(performanceError(performanceDraft({ http_error_weight: 101 }))).toBe('weights')
    expect(performanceError(performanceDraft({ enabled: true }))).toBe('missingThreshold')
    expect(performanceError(performanceDraft({ enabled: true, tps: { min: 0, max: null } }))).toBeNull()
    expect(performanceError(performanceDraft({ cache_percent: { min: null, max: 120 } }))).toBe('bounds')
  })

  it('confirms manual runs against the saved auto-disable policy, not a pending edit', async () => {
    getOverview.mockResolvedValue({
      ...overviewWithHealthyResult,
      settings: { ...overviewWithHealthyResult.settings, auto_disable: true },
    })
    const wrapper = mountPage([])
    await flushPromises()
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    try {
      await wrapper.findAll('[aria-labelledby="inspection-settings-title"] label button')[1].trigger('click')
      await wrapper.get('header button.btn-primary').trigger('click')
      expect(confirm).toHaveBeenCalledOnce()
      expect(runInspection).not.toHaveBeenCalled()
    } finally {
      confirm.mockRestore()
    }
  })

  it('uses health metrics for display while preserving legacy reports', async () => {
    getOverview.mockResolvedValue({
      ...overviewWithHealthyResult,
      run: {
        ...overviewWithHealthyResult.run,
        summary: { ...overviewWithHealthyResult.run.summary, enabled: 1 },
      },
      results: {
        ...overviewWithHealthyResult.results,
        total: 4,
        items: [
          {
            ...overviewWithHealthyResult.results.items[0],
            account_id: 10,
            name: 'health-low',
            total_requests: 10,
            successful_requests: 9,
            success_rate: 0.9,
            avg_first_token_ms: 100,
            health: { successful_requests: 1, failed_requests: 3, avg_first_token_ms: 900 },
          },
          {
            ...overviewWithHealthyResult.results.items[0],
            account_id: 11,
            name: 'health-high',
            total_requests: 10,
            successful_requests: 2,
            success_rate: 0.2,
            avg_first_token_ms: 1200,
            action: 'enabled',
            reasons: ['recovery_probe_failed'],
            health: { successful_requests: 2, failed_requests: 0, avg_first_token_ms: 200 },
          },
          {
            ...overviewWithHealthyResult.results.items[0],
            account_id: 12,
            name: 'health-unknown',
            total_requests: 0,
            successful_requests: 0,
            success_rate: 0.8,
            health: { successful_requests: 0, failed_requests: 0, avg_first_token_ms: null },
          },
          {
            ...overviewWithHealthyResult.results.items[0],
            account_id: 13,
            name: 'legacy-report',
            total_requests: 4,
            successful_requests: 3,
            success_rate: 0.75,
            avg_first_token_ms: 150,
            health: undefined,
          },
        ],
      },
    })

    const wrapper = mountPage([])
    await flushPromises()

    const rows = wrapper.findAll('tbody tr')
    expect(rows[0].text()).toContain('900ms')
    expect(rows[0].text()).toContain('25.0%')
    expect(rows[0].text()).not.toContain('100ms')
    expect(wrapper.text()).toContain('75.0%')
    expect(wrapper.text()).toContain('150ms')
    expect(wrapper.text()).toContain('admin.accountInspection.results.actionEnabled')
    expect(wrapper.text()).toContain('admin.accountInspection.reasons.recoveryProbeFailed')
    expect(rows[2].text()).toContain('-')
  })
})
