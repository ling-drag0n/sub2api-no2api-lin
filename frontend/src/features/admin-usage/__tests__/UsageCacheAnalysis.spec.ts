import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { Line } from 'vue-chartjs'
import UsageCacheAnalysis from '../presentation/widgets/UsageCacheAnalysis.vue'
import { cacheHitRate, formatCacheRate, summarizeCache } from '../presentation/cacheMetrics'
import type { CacheBucket } from '../data/datasources/adminUsageDatasource'
import type { CacheRoute } from '../data/dtos/cacheDiagnostic'

const { getCacheAnalysis } = vi.hoisted(() => ({ getCacheAnalysis: vi.fn() }))
vi.mock('../data/datasources/adminUsageDatasource', () => ({ getCacheAnalysis }))
vi.mock('vue-chartjs', () => ({ Line: { props: ['data', 'options'], template: '<canvas />' } }))

function row(route: CacheRoute, time: string, total: number, read: number): CacheBucket {
  return {
    route, time, requests: 1, missing_requests: 0, historical_requests: 0, long_requests: total >= 32768 ? 1 : 0,
    dispatch_requests: 0, identified_requests: 0, first_token_samples: 0, first_token_ms_sum: 0,
    total_input: total, cache_read: read,
  }
}

describe('cache analysis', () => {
  it('uses token weights, joins SIWC paths and leaves missing periods blank', () => {
    const start = '2027-01-01T05:00:00+08:00'
    const end = '2027-01-01T07:00:00+08:00'
    const summary = summarizeCache([
      row('native_chat', end, 100, 0),
      row('siwc_chat', start, 1000, 0),
      row('siwc_responses', start, 98900, 90000),
    ], 'hour')
    expect(summary.totals).toMatchObject({ requests: 3, read: 90000, input: 100000, missed: 10000, rate: 90, coverage: 100 })
    expect(summary.routes.map(r => [r.route, r.share])).toEqual([
      ['native_chat', 1], ['siwc_chat', 10], ['siwc_responses', 89],
    ])
    expect(summary.periods).toHaveLength(3)
    expect(summary.periods[0]).toMatchObject({ time: Date.parse(start), siwcLong: 1, siwcRequests: 2 })
    expect(summary.periods[1].rates).toEqual([null, null, null, null])
    expect(summary.periods[2].rates).toEqual([0, 0, null, null])
    expect(formatCacheRate(cacheHitRate(0, 0))).toBe('—')
    expect(formatCacheRate(cacheHitRate(0, 100))).toBe('0.00%')
    expect(summarizeCache([row('native_chat', start, 100, 100)], 'day').routes[0].share).toBeNull()
    expect(summarizeCache([], 'hour').periods).toHaveLength(0)
  })

  it('counts reports by request, separately from token weights and historical estimates', () => {
    const time = '2027-01-01T00:00:00Z'
    const result = summarizeCache([
      { ...row('native_chat', time, 9000, 9000), requests: 799 },
      { ...row('siwc_chat', time, 1000, 0), missing_requests: 200 },
      { ...row('native_responses', time, 2000, 1800), historical_requests: 1 },
    ], 'hour')
    expect(result.totals).toMatchObject({ rate: 90, requests: 801, reported: 800, eligible: 1000, historical: 1, coverage: 80 })
    expect(result.routes.find(r => r.route === 'siwc_chat')).toMatchObject({ rate: 0, reported: 1, eligible: 201 })
    expect(result.routes.find(r => r.route === 'native_responses')?.coverage).toBeNull()
    expect(result.periods[0]).toMatchObject({ coverage: 80, requests: 801 })
  })

  it('merges protocol buckets by route and weights coverage and latency by their own sample sizes', () => {
    const time = '2027-01-01T00:00:00Z'
    const result = summarizeCache([
      { ...row('native_responses', time, 3000, 2700), transport: 'http_ws', requests: 3, missing_requests: 1,
        dispatch_requests: 4, identified_requests: 2, first_token_samples: 3, first_token_ms_sum: 1200 },
      { ...row('native_responses', time, 1000, 100), transport: 'http_http', first_token_samples: 1 },
      { ...row('native_chat', time, 1000, 800), historical_requests: 1 },
    ], 'hour')
    expect(result.totals).toMatchObject({
      requests: 5, reported: 4, eligible: 5, dispatched: 4, dispatchRate: 80, identified: 2, identifiedRate: 40,
      rate: 72, firstTokenSamples: 4, firstTokenMean: 300,
    })
    expect(result.routes).toHaveLength(2)
    expect(result.periods[0].rates).toEqual([72, 80, 70])
    expect(result.transports).toHaveLength(3)
    expect(result.transports.find(r => r.transport === 'http_http')).toMatchObject({ rate: 10, firstTokenMean: 0 })
    expect(result.transports.find(r => r.historical)).toMatchObject({
      firstTokenMean: null, identifiedRate: null, dispatchRate: null, transport: undefined,
    })
  })

  it('splits paths by transport without refetching, and does not drill unknown transport into all protocols', async () => {
    const base = row('siwc_responses', '2027-01-01T00:00:00Z', 1000, 400)
    getCacheAnalysis.mockReset().mockResolvedValueOnce([
      { ...base, transport: 'http_ws', dispatch_requests: 1, first_token_samples: 1 },
      { ...base, historical_requests: 1 },
    ])
    const wrapper = mount(UsageCacheAnalysis, {
      props: { filters: {}, granularity: 'hour' },
      global: {
        plugins: [createI18n({ legacy: false, locale: 'en', missingWarn: false, fallbackWarn: false })],
        stubs: { HelpTooltip: true },
      },
    })
    await flushPromises()
    expect(wrapper.findAll('tbody tr')).toHaveLength(1)
    await wrapper.get('button[aria-pressed="false"]').trigger('click')
    expect(getCacheAnalysis).toHaveBeenCalledOnce()
    const rows = wrapper.findAll('tbody tr')
    expect(rows).toHaveLength(2)
    expect(rows.find(r => r.text().includes('usage.analysis.unknownTransport'))!.find('button').exists()).toBe(false)
    const ws = rows.find(r => r.text().includes('HTTP → WS'))!
    expect(ws.text()).toContain('0 ms')
    await ws.get('button').trigger('click')
    expect(wrapper.emitted('select-route')).toEqual([['siwc_responses', 'http_ws']])
    wrapper.unmount()
  })

  it('shows zero coverage without fabricating a zero hit rate or an empty drill-down', async () => {
    getCacheAnalysis.mockResolvedValueOnce([{
      ...row('siwc_responses', '2027-01-01T00:00:00Z', 0, 0), requests: 0, missing_requests: 8,
    }])
    const wrapper = mount(UsageCacheAnalysis, {
      props: { filters: {}, granularity: 'hour' },
      global: {
        plugins: [createI18n({ legacy: false, locale: 'en', missingWarn: false, fallbackWarn: false,
          messages: { en: { usage: { analysis: { reported: 'Reported {reported}/{eligible}', coverage: 'Coverage {rate}' } } } },
        })],
        stubs: { HelpTooltip: true },
      },
    })
    await flushPromises()
    const coverage = wrapper.findAll('dl')[1]
    expect(coverage.text()).toContain('0 / 8')
    expect(coverage.text()).toContain('0.00%')
    const cells = wrapper.findAll('tbody tr:first-child td').map(cell => cell.text())
    expect(cells[1]).toContain('Reported 0/8')
    expect(cells[2]).toBe('—')
    expect(cells[3]).toContain('Coverage 0.00%')
    expect(cells[4]).toBe('—')
    expect(wrapper.text()).not.toContain('usage.analysis.details')
    expect(wrapper.getComponent(Line).props('data').datasets[0].data).toEqual([null])
    wrapper.unmount()
  })

  it('distinguishes the same hour on different days in the trend', async () => {
    getCacheAnalysis.mockResolvedValueOnce([1, 2].map(day =>
      row('native_chat', new Date(2027, 0, day, 8).toISOString(), 100, 40)
    ))
    const wrapper = mount(UsageCacheAnalysis, {
      props: { filters: {}, granularity: 'hour' },
      global: {
        plugins: [createI18n({ legacy: false, locale: 'en', missingWarn: false, fallbackWarn: false })],
        stubs: { HelpTooltip: true, DataTable: true },
      },
    })
    await flushPromises()
    const labels = wrapper.getComponent(Line).props('data').labels!
    expect(labels[0]).toBe('01-01 08:00')
    expect(labels[24]).toBe('01-02 08:00')
    wrapper.unmount()
  })

  it('discards stale requests and drills down by route', async () => {
    let finish!: (rows: CacheBucket[]) => void
    getCacheAnalysis.mockReset().mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
      .mockResolvedValueOnce([row('native_chat', '2027-01-01T00:00:00Z', 1000, 830)])
    const i18n = createI18n({ legacy: false, locale: 'en', missingWarn: false, fallbackWarn: false })
    const wrapper = mount(UsageCacheAnalysis, {
      props: { filters: {}, granularity: 'hour' },
      global: {
        plugins: [i18n],
        stubs: {
          HelpTooltip: true,
          DataTable: { inheritAttrs: false, props: ['data'], template: '<slot name="cell-actions" :row="data[0]" />' },
        },
      },
    })
    const signal: AbortSignal = getCacheAnalysis.mock.calls[0][1]
    await wrapper.setProps({ filters: { account_id: 9 }, granularity: 'day' })
    expect(signal.aborted).toBe(true)
    expect(getCacheAnalysis.mock.lastCall![0]).toEqual({ account_id: 9, granularity: 'day' })
    finish([])
    await flushPromises()
    expect(wrapper.text()).toContain('83.00%')
    await wrapper.findAll('button').find(b => b.text().includes('usage.analysis.details'))!.trigger('click')
    expect(wrapper.emitted('select-route')).toEqual([['native_chat']])
    getCacheAnalysis.mockRejectedValueOnce(new Error('server error')).mockResolvedValueOnce([])
    await wrapper.setProps({ filters: { account_id: 12 } })
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('usage.analysis.error')
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('usage.analysis.empty')
    wrapper.unmount()
  })
})
