import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import AccountHourlyUsageCell from '@/features/admin-accounts/presentation/widgets/AccountHourlyUsageCell.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, args?: { minutes?: number; delta?: string }) => args?.minutes ? `${args.minutes}m` : args?.delta ?? key,
  }),
}))

enableAutoUnmount(afterEach)

const fullStats = () => ({
  total_requests: 10,
  successful_requests: 9,
  success_rate: 0.9,
  avg_first_token_ms: 1_500,
  cache_hit_rate: 0.75,
  error_4xx: 1,
  error_5xx: 0,
  performance: {
    captured_at: '2026-12-31T08:30:00Z',
    window_minutes: 25,
    stale: true,
    scheduler_delta: -1.25,
    avg_tps: 25,
    tps_samples: 5,
    quality_30m: { wrong: 0, total: 3 },
    quality_60m: { wrong: 1, total: 4 },
    quality_180m: { wrong: 1, total: 6 },
    avg_ttft_ms: 1_500,
    p25_ttft_ms: 700,
    ttft_samples: 5,
    avg_cache_hit_rate: 0,
    p95_cache_hit_rate: 0.8,
    cache_samples: 5,
    transport: { http_responses: 10, http_errors: 0, ws_turns: 4, ws_disconnects: 1 },
  },
})

const visibleTooltip = (): HTMLElement | undefined =>
  [...document.body.querySelectorAll<HTMLElement>('[role="tooltip"]')]
    .find(node => node.style.display !== 'none')

describe('AccountHourlyUsageCell', () => {
  it('renders the five Ranxi metric rows in the contract order with measured zero values', () => {
    const wrapper = mount(AccountHourlyUsageCell, { props: { stats: fullStats() } })

    const rows = wrapper.findAll('[data-metric]')
    expect(rows.map(row => row.attributes('data-metric'))).toEqual([
      'tps', 'degradation', 'ttft', 'cache', 'upstream',
    ])
    expect(wrapper.get('[data-metric="tps"]').text()).toContain('25.0 t/s')
    expect(wrapper.get('[data-metric="degradation"] button[title]').text()).toBe('0% / 25% / 16.7%')
    expect(wrapper.get('[data-metric="ttft"] button[title]').text()).toBe('1.50s / 0.70s')
    const cache = wrapper.get('[data-metric="cache"] button[title]')
    expect(cache.text()).toBe('0.0% / 80.0%')
    expect(cache.findAll('span')[0].classes()).toContain('text-red-600')
    expect(cache.findAll('span')[2].classes()).toContain('text-emerald-600')
    expect(wrapper.get('[data-metric="upstream"]').text()).toContain('0.0% · admin.accounts.hourlyUsage.localSample')
  })

  it('keeps percentile colors and help independent of the average and sample dialog', async () => {
    const stats = fullStats()
    stats.performance.avg_ttft_ms = 60_000
    const wrapper = mount(AccountHourlyUsageCell, { props: { stats } })
    const spans = wrapper.get('[data-metric="ttft"] button[title]').findAll('span')
    expect(spans[0].text()).toBe('60.00s')
    expect(spans[0].classes()).toContain('text-red-600')
    expect(spans[2].classes()).toContain('text-emerald-600')
    await wrapper.get('[data-metric="ttft"] button[aria-label]').trigger('click')
    expect(visibleTooltip()?.textContent).toContain('admin.accounts.hourlyUsage.ttftHint')
    expect(visibleTooltip()?.textContent).not.toContain('admin.accounts.hourlyUsage.schedulerDelta')
    await wrapper.setProps({ stats: { ...stats, performance: { ...stats.performance, p25_ttft_ms: null } } })
    expect(wrapper.get('[data-metric="ttft"] button[title]').text()).toBe('60.00s / —')
  })

  it('keeps detailed evidence behind the performance samples entry point', async () => {
    const wrapper = mount(AccountHourlyUsageCell, { props: { stats: fullStats() } })

    await wrapper.get('[data-testid="performance-samples"]').trigger('click')
    const tooltip = visibleTooltip()
    expect(tooltip).not.toBeUndefined()
    expect(tooltip?.textContent).toContain('25m')
    expect(tooltip?.textContent).toContain('90.0%')
    expect(tooltip?.textContent).toContain('75.0%')
    expect(tooltip?.textContent).toContain('25.0%')
    expect(tooltip?.textContent).toContain('1 / 0')
    expect(tooltip?.textContent).toContain('-1.25')
  })

  it('replaces sample details with the selected metric explanation', async () => {
    const wrapper = mount(AccountHourlyUsageCell, { attachTo: document.body, props: { stats: fullStats() } })
    await wrapper.get('[data-testid="performance-samples"]').trigger('click')
    expect(visibleTooltip()?.textContent).toContain('-1.25')
    await wrapper.get('[data-metric="cache"] button[aria-label]').trigger('click')
    const open = [...document.body.querySelectorAll<HTMLElement>('[role="tooltip"]')]
      .filter(node => node.style.display !== 'none')
    expect(open).toHaveLength(1)
    expect(open[0].textContent).toContain('admin.accounts.hourlyUsage.cacheHint')
  })

  it('collapses to the cache average and falls back to the first available metric', async () => {
    const stats = fullStats()
    const wrapper = mount(AccountHourlyUsageCell, { props: { stats } })
    const fold = wrapper.get('button[aria-expanded]')

    expect(fold.attributes('aria-expanded')).toBe('true')
    await fold.trigger('click')
    expect(fold.attributes('aria-expanded')).toBe('false')
    expect(wrapper.find('[data-metric="cache"]').exists()).toBe(true)
    expect(wrapper.find('[data-metric="tps"]').exists()).toBe(false)
    expect(wrapper.find('[data-metric="degradation"]').exists()).toBe(false)
    expect(wrapper.find('[data-metric="ttft"]').exists()).toBe(false)
    expect(wrapper.find('[data-metric="upstream"]').exists()).toBe(false)
    expect(wrapper.get('[data-metric="cache"]').text()).toContain('0.0%')

    await wrapper.setProps({
      stats: {
        ...stats,
        performance: { ...stats.performance, avg_cache_hit_rate: null, cache_samples: 0 },
      },
    })
    expect(wrapper.find('[data-metric="cache"]').exists()).toBe(false)
    expect(wrapper.get('[data-metric="ttft"]').text()).toContain('1.50s')
    await wrapper.setProps({ stats: { ...stats, performance: { ...stats.performance, cache_samples: 0, ttft_samples: 0 } } })
    expect(wrapper.get('[data-metric="tps"]').text()).toContain('25.0 t/s')
  })

  it('distinguishes uncollected metrics from real zeros', () => {
    const stats = fullStats()
    const wrapper = mount(AccountHourlyUsageCell, { props: {
      stats: { ...stats, total_requests: 0, performance: {
        captured_at: stats.performance.captured_at, tps_samples: 0, ttft_samples: 0, cache_samples: 0,
        avg_tps: 0, avg_ttft_ms: 0, avg_cache_hit_rate: 0,
      } },
    } })
    expect(wrapper.get('[data-metric="cache"]').text()).toContain('admin.accounts.hourlyUsage.noSample')
    expect(wrapper.get('[data-metric="degradation"]').text()).toContain('— / — / —')
    expect(wrapper.text()).not.toMatch(/0\.0%|0\.00s|0 t\/s/)
  })

  it('keeps stale status and renders quality-only or transport-only observations as collapsible metrics', async () => {
    const qualityOnly = mount(AccountHourlyUsageCell, {
      props: {
        stats: {
          ...fullStats(),
          total_requests: 0,
          performance: {
            captured_at: '2026-12-31T08:30:00Z',
            stale: true,
            quality_60m: { wrong: 1, total: 4 },
            tps_samples: 0,
            ttft_samples: 0,
            cache_samples: 0,
          },
        },
      },
    })
    expect(qualityOnly.text()).toContain('admin.accounts.hourlyUsage.stale')
    expect(qualityOnly.find('[data-metric="degradation"]').exists()).toBe(true)
    expect(qualityOnly.find('button[aria-expanded]').exists()).toBe(true)

    await qualityOnly.get('button[aria-expanded]').trigger('click')
    expect(qualityOnly.get('[data-metric="degradation"]').text()).toContain('— / 25% / —')
    expect(qualityOnly.text()).toContain('admin.accounts.hourlyUsage.stale')
    const stats = fullStats()
    const transportOnly = mount(AccountHourlyUsageCell, { props: {
      collapsed: true,
      stats: { ...stats, total_requests: 0, performance: {
        captured_at: stats.performance.captured_at, tps_samples: 0, ttft_samples: 0, cache_samples: 0,
        transport: { http_responses: 10, http_errors: 1, ws_turns: 0, ws_disconnects: 0 },
      } },
    } })
    expect(transportOnly.get('[data-metric="upstream"]').text()).toContain('10.0%')
  })

  it('uses the shared Ops warning and error boundaries without rounding the rate', async () => {
    const stats = fullStats()
    stats.performance.transport.http_errors = 1
    const wrapper = mount(AccountHourlyUsageCell, { props: { stats } })
    const color = () => wrapper.get('[data-metric="upstream"] button[title] span').classes()
    expect(color()).toContain('text-gray-500')
    await wrapper.setProps({ upstreamErrorThreshold: 10 })
    expect(color()).toContain('text-red-600')
    await wrapper.setProps({ upstreamErrorThreshold: 12.5 })
    expect(color()).toContain('text-yellow-600')
    await wrapper.setProps({ upstreamErrorThreshold: 20 })
    expect(color()).toContain('text-green-600')
    const transport = { ...stats.performance.transport, http_responses: 100, http_errors: 29 }
    await wrapper.setProps({
      upstreamErrorThreshold: 29,
      stats: { ...stats, performance: { ...stats.performance, transport } },
    })
    expect(color()).toContain('text-red-600')
  })

  it('keeps legacy TTFT, success-rate, token-cache, and dash rendering when performance is absent', () => {
    const wrapper = mount(AccountHourlyUsageCell, {
      props: {
        stats: {
          total_requests: 1,
          successful_requests: 1,
          success_rate: 1,
          avg_first_token_ms: 250,
          cache_hit_rate: 0.75,
          error_4xx: 0,
          error_5xx: 0,
        },
      },
    })
    expect(wrapper.text()).toContain('250ms')
    expect(wrapper.text()).toContain('100.0%')
    expect(wrapper.text()).toContain('75.0%')
    expect(mount(AccountHourlyUsageCell).text()).toBe('-')
  })
})
