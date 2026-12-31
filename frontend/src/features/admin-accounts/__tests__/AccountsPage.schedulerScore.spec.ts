import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import { formatDateTime } from '@/core/utils/format'
import AccountsView from '@/features/admin-accounts/presentation/pages/AccountsPage.vue'

const {
  listAccounts,
  getMetricThresholds,
  listWithEtag,
  setSchedulable,
  getBatchTodayStats,
  getAllProxies,
  getAllGroups
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  getMetricThresholds: vi.fn(),
  listWithEtag: vi.fn(),
  setSchedulable: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn()
}))

vi.mock('@/features/admin-ops/data/datasources/opsSettingsQueries', () => ({ getMetricThresholds }))

vi.mock('@/features/admin-accounts/data/datasources/adminAccountQueries', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/features/admin-accounts/data/datasources/adminAccountQueries')>()
  return {
    ...actual,
    list: listAccounts,
    listWithEtag,
    getStatusSummary: vi.fn().mockResolvedValue({ total: 0, active: 0, rate_limited: 0, temp_unschedulable: 0, error: 0, unschedulable: 0, inactive: 0 }),
    getBatchTodayStats,
    getUpstreamBillingRatesWithEtag: vi.fn().mockResolvedValue({ notModified: true, etag: null, data: null }),
    getUpstreamBillingProbeSettings: vi.fn().mockResolvedValue({ enabled: true, interval_minutes: 30 }),
    getById: vi.fn()
  }
})

vi.mock('@/features/admin-accounts/data/datasources/adminAccountActions', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/admin-accounts/data/datasources/adminAccountActions')>()),
  setSchedulable,
  probeUpstreamBilling: vi.fn(),
  probeUpstreamBillingBatch: vi.fn().mockResolvedValue([]),
  queryUpstreamQuota: vi.fn()
}))

vi.mock('@/features/admin-proxies/data/datasources/adminProxiesDatasource', () => ({ getAll: getAllProxies, getAllWithCount: getAllProxies }))
vi.mock('@/features/admin-groups/data/datasources/adminGroupQueries', () => ({ getAll: getAllGroups }))

vi.mock('@/core/stores/appStore', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn()
  })
}))

vi.mock('@/features/auth/presentation/stores/authStore', () => ({
  useAuthStore: () => ({
    isAdmin: true,
    token: 'test-token'
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

// Render the scheduler-score cell slot for every row so the fallback logic is observable.
const DataTableStub = {
  props: ['columns', 'data'],
  template: `
    <div data-test="data-table">
      <slot v-if="columns.some(column => column.key === 'hourly_usage')" name="header-hourly_usage" :column="{ label: 'Performance' }" />
      <div v-for="row in data" :key="row.id" :data-test="'scheduler-score-' + row.id">
        <slot name="cell-scheduler_score" :row="row" />
      </div>
      <div v-for="row in data" :key="'hourly-' + row.id" :data-test="'hourly-usage-' + row.id">
        <slot name="cell-hourly_usage" :row="row" />
      </div>
      <div v-for="row in data" :key="'status-' + row.id" :data-test="'status-' + row.id">
        <slot name="cell-status" :row="row" />
      </div>
      <div v-for="row in data" :key="'schedule-' + row.id" :data-test="'schedule-' + row.id">
        <slot name="cell-name" :row="row" :value="row.name" />
        <slot name="cell-schedulable" :row="row" />
      </div>
      <div v-for="row in data" :key="'usage-' + row.id" :data-test="'usage-' + row.id">
        <slot name="cell-usage" :row="row" />
      </div>
    </div>
  `
}

function mountView() {
  return mount(AccountsView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: DataTableStub,
        HelpTooltip: { template: '<div><slot name="trigger" /></div>' },
        RouterLink: { props: ['to'], template: '<a :href="to"><slot /></a>' },
        Pagination: true,
        ConfirmDialog: true,
        AccountTableActions: { template: '<div><slot name="beforeCreate" /><slot name="after" /></div>' },
        AccountTableFilters: { template: '<div></div>' },
        AccountBulkActionsBar: true,
        AccountActionMenu: true,
        ImportDataModal: true,
        ReAuthAccountModal: true,
        AccountTestModal: true,
        AccountStatsModal: true,
        ScheduledTestsPanel: true,
        SyncFromCrsModal: true,
        TempUnschedStatusModal: true,
        ErrorPassthroughRulesModal: true,
        TLSFingerprintProfilesModal: true,
        CreateAccountDialog: true,
        EditAccountDialog: true,
        BulkEditAccountDialog: true,
        PlatformTypeBadge: true,
        AccountCapacityCell: true,
        AccountStatusIndicator: true,
        AccountTodayStatsCell: true,
        AccountGroupsCell: true,
        AccountKeyUsageDetails: true,
        Icon: true
      }
    }
  })
}

const baseAccount = {
  platform: 'openai',
  type: 'apikey',
  status: 'active',
  schedulable: true,
  concurrency: 1,
  priority: 0,
  error_message: null,
  last_used_at: null,
  expires_at: null,
  auto_pause_on_expired: false,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
}

describe('admin AccountsView scheduler score column', () => {
  beforeEach(() => {
    localStorage.clear()

    listAccounts.mockReset()
    getMetricThresholds.mockReset().mockResolvedValue({ upstream_error_rate_percent_max: 5 })
    listWithEtag.mockReset()
    getBatchTodayStats.mockReset()
    getAllProxies.mockReset()
    getAllGroups.mockReset()

    listAccounts.mockResolvedValue({
      items: [
        {
          ...baseAccount,
          id: 1,
          name: 'ungrouped-openai',
          // 未分组账号：后端只返回基础分（scheduler_score），无分组维度分数
          scheduler_score: {
            base_score: 1.234567,
            sticky_score: 0,
            sticky_weighted_enabled: false
          }
        },
        {
          ...baseAccount,
          id: 2,
          name: 'grouped-openai',
          scheduler_score: {
            base_score: 2,
            sticky_score: 3,
            sticky_weighted_enabled: true
          },
          scheduler_scores: [
            {
              group_id: 5,
              group_name: 'group-five',
              base_score: 2,
              sticky_score: 3,
              sticky_weighted_enabled: true
            }
          ]
        },
        {
          ...baseAccount,
          id: 3,
          name: 'no-score',
          platform: 'anthropic'
        }
      ],
      total: 3,
      page: 1,
      page_size: 20,
      pages: 1
    })
    listWithEtag.mockResolvedValue({
      notModified: true,
      etag: null,
      data: null
    })
    getBatchTodayStats.mockResolvedValue({ stats: {} })
    getAllProxies.mockResolvedValue([])
    getAllGroups.mockResolvedValue([])
  })

  it('falls back to the base score for ungrouped accounts instead of showing a dash', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(listAccounts.mock.calls[0]?.[2]).toEqual(expect.objectContaining({
      include_scheduler_score: '0',
      include_hourly_usage: '1'
    }))

    const ungroupedCell = wrapper.find('[data-test="scheduler-score-1"]')
    expect(ungroupedCell.exists()).toBe(true)
    expect(ungroupedCell.text()).toContain('1.234567')
    expect(ungroupedCell.text()).toContain('admin.accounts.schedulerScore.ungrouped')
    expect(ungroupedCell.text()).not.toBe('-')
  })

  it('keeps the schedulable switch column shrink-wrapped and centered', async () => {
    const wrapper = mountView()
    await flushPromises()

    const columns = wrapper.findComponent(DataTableStub).props('columns') as Array<{ key: string; class?: string }>
    expect(columns.find(column => column.key === 'schedulable')?.class).toBe(
      'w-px whitespace-nowrap text-center'
    )
  })

  it('keeps the last answer but drops probe ownership after a manual schedule change', async () => {
    const paused = {
      ...baseAccount, id: 1, name: 'auto', schedulable: false, quality_auto_paused: true,
      scheduling_disabled_reason: 'Probe paused',
      extra: { account_quality_history: [{ answer_outcome: 'passed', outcome: 'wrong' }] },
    }
    const manual = {
      ...baseAccount, id: 2, name: 'manual', schedulable: false, scheduling_disabled_reason: 'Maintenance',
    }
    listAccounts.mockResolvedValueOnce({ items: [paused, manual], total: 2, page: 1, page_size: 20, pages: 1 })
    setSchedulable.mockResolvedValueOnce({ schedulable: true }).mockResolvedValueOnce({ schedulable: false })
    const wrapper = mountView()
    await flushPromises()
    const cell = wrapper.get('[data-test="schedule-1"]')
    expect(cell.text()).toContain('admin.accounts.answerProbe.paused')
    expect(wrapper.get('[data-test="schedule-2"]').text()).not.toContain('admin.accounts.answerProbe.paused')
    await cell.get('[role="switch"]').trigger('click')
    await flushPromises()
    await cell.get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(cell.text()).not.toContain('admin.accounts.answerProbe.paused')
    expect(cell.find('[role="listbox"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="usage-1"] [role="option"]').attributes('data-outcome')).toBe('passed')
    const rows = wrapper.findComponent(DataTableStub).props('data')
    expect(rows[0]).toMatchObject({ schedulable: false, quality_auto_paused: false, scheduling_disabled_reason: null })
    expect(rows[1].scheduling_disabled_reason).toBe('Maintenance')
    setSchedulable.mockResolvedValueOnce({ schedulable: true })
    await wrapper.get('[data-test="schedule-2"] [role="switch"]').trigger('click')
    await flushPromises()
    expect(wrapper.findComponent(DataTableStub).props('data')[1]).toMatchObject({
      schedulable: true, scheduling_disabled_reason: null,
    })
    wrapper.unmount()
  })

  it('shows the latest probe scheduling action and lets admins inspect both local timestamps', async () => {
    const paused = '2026-12-20T23:25:02+08:00'
    const resumed = '2026-12-20T15:30:09Z'
    const extra = {
      account_quality_paused_at: paused,
      account_quality_resumed_at: resumed,
      account_quality_last_checked_at: '2026-12-21T10:00:00Z',
    }
    listAccounts.mockResolvedValueOnce({
      items: [
        { ...baseAccount, id: 1, name: 'recovered', extra },
        { ...baseAccount, id: 2, name: 'manual', schedulable: false, extra: { account_quality_paused_at: paused } },
        { ...baseAccount, id: 3, name: 'probe', schedulable: false, quality_auto_paused: true, extra: { account_quality_paused_at: paused } },
        { ...baseAccount, id: 4, name: 'checked', extra: { account_quality_last_checked_at: extra.account_quality_last_checked_at } },
        { ...baseAccount, id: 5, name: 'manual-recovered', extra: { account_quality_resumed_at: resumed } },
      ],
      total: 5, page: 1, page_size: 20, pages: 1,
    })
    const wrapper = mountView()
    await flushPromises()

    const recovered = wrapper.get('[data-test="schedule-1"]')
    const summary = recovered.get('summary')
    expect(summary.text()).toContain('admin.accounts.answerProbe.lastResumed')
    expect(summary.get('time').attributes('datetime')).toBe(resumed)
    expect(summary.attributes('title')).toContain(formatDateTime(paused))
    expect(summary.attributes('title')).toContain(formatDateTime(resumed))
    expect(summary.text()).toContain(formatDateTime(resumed, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }))
    await summary.trigger('click')
    expect(recovered.get('details').element.open).toBe(true)
    expect(recovered.text()).toContain(formatDateTime(paused))
    expect(recovered.text()).toContain(formatDateTime(resumed))
    expect(recovered.text()).not.toContain(formatDateTime(extra.account_quality_last_checked_at))
    expect(wrapper.get('[data-test="schedule-2"] summary').text()).toContain('admin.accounts.answerProbe.lastPaused')
    expect(wrapper.get('[data-test="schedule-3"] summary').text()).toContain('admin.accounts.answerProbe.paused')
    expect(wrapper.get('[data-test="schedule-4"]').find('details').exists()).toBe(false)
    expect(wrapper.get('[data-test="schedule-5"] summary time').attributes('datetime')).toBe(resumed)
    wrapper.unmount()
  })

  it('marks the current probe pause as historical after manual takeover without inventing a recovery time', async () => {
    const paused = '2026-12-20T23:25:02+08:00'
    listAccounts.mockResolvedValueOnce({
      items: [{
        ...baseAccount, id: 1, name: 'probe', schedulable: false, quality_auto_paused: true,
        extra: { account_quality_paused_at: paused, account_quality_resumed_at: '2026-12-20T10:00:09Z' },
      }],
      total: 1, page: 1, page_size: 20, pages: 1,
    })
    setSchedulable.mockResolvedValueOnce({ schedulable: true })
    const wrapper = mountView()
    await flushPromises()
    const cell = wrapper.get('[data-test="schedule-1"]')
    expect(cell.get('summary').text()).toContain('admin.accounts.answerProbe.paused')
    await cell.get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(cell.get('summary').text()).toContain('admin.accounts.answerProbe.lastPaused')
    expect(cell.get('summary time').attributes('datetime')).toBe(paused)
    wrapper.unmount()
  })

  it('respects a saved hidden performance column and only loads metrics when enabled', async () => {
    localStorage.setItem('account-hidden-columns', JSON.stringify(['hourly_usage', 'scheduler_score']))
    localStorage.setItem('account-hourly-usage-column-version', 'hidden-by-default-v1')
    const wrapper = mountView()
    await flushPromises()

    const initialColumns = wrapper.findComponent(DataTableStub).props('columns') as Array<{ key: string }>
    expect(initialColumns.some(column => column.key === 'hourly_usage')).toBe(false)
    expect(listAccounts).toHaveBeenCalledTimes(1)
    expect(listAccounts.mock.calls[0]?.[2].include_hourly_usage).toBe('0')
    expect(getMetricThresholds).not.toHaveBeenCalled()

    listAccounts.mockResolvedValue({
      items: [
        {
          ...baseAccount,
          id: 1,
          name: 'hourly-openai',
          hourly_usage: {
            total_requests: 10,
            successful_requests: 8,
            success_rate: 0.8,
            avg_first_token_ms: 1250,
            error_4xx: 1,
            error_5xx: 1
          }
        }
      ],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })

    await wrapper.get('[data-test="view-settings-trigger"]').trigger('click')
    const hourlyToggle = wrapper.get('[data-test="toggle-column-hourly_usage"]')
    await hourlyToggle.trigger('click')
    await flushPromises()

    expect(listAccounts).toHaveBeenCalledTimes(2)
    expect(getMetricThresholds).toHaveBeenCalledTimes(1)
    expect(listAccounts.mock.calls[1]?.[2]).toEqual(expect.objectContaining({
      include_hourly_usage: '1'
    }))
    const visibleColumns = wrapper.findComponent(DataTableStub).props('columns') as Array<{ key: string }>
    expect(visibleColumns.some(column => column.key === 'hourly_usage')).toBe(true)
    const cell = wrapper.find('[data-test="hourly-usage-1"]')
    expect(cell.text()).toContain('1.25s')
    expect(cell.text()).toContain('80.0%')
    expect(cell.text()).not.toContain('admin.accounts.hourlyUsage.error4xx')
  })

  it('shows performance by default and folds individual rows or the table without reloading data', async () => {
    const items = [1, 2].map(id => ({
      ...baseAccount, id, name: 'account-' + id,
      hourly_usage: {
        total_requests: 2, successful_requests: 2, success_rate: 1, error_4xx: 0, error_5xx: 0,
        performance: {
          avg_ttft_ms: 1300, ttft_samples: 2, avg_tps: 33, tps_samples: 2,
          avg_cache_hit_rate: 0.8, cache_samples: 2,
          transport: { http_responses: 20, http_errors: 1, ws_turns: 0, ws_disconnects: 0 },
        },
      },
    }))
    listAccounts.mockResolvedValue({ items, total: 2, page: 1, page_size: 20, pages: 1 })
    const wrapper = mountView()
    await flushPromises()

    const first = wrapper.get('[data-test="hourly-usage-1"]')
    const second = wrapper.get('[data-test="hourly-usage-2"]')
    const header = wrapper.get('[aria-label="admin.accounts.hourlyUsage.collapseAll"]')
    expect(first.get('[data-testid="performance-configure"]').attributes('href')).toBe('/admin/account-inspection#account-performance')
    expect(first.get('[data-metric="upstream"] button[title] span').classes()).toContain('text-red-600')
    await first.get('[aria-expanded]').trigger('click')
    expect(first.text()).toContain('80.0%')
    expect(first.text()).not.toContain('1.30s')
    expect(second.text()).toContain('1.30s')
    await header.trigger('click')
    expect(header.attributes('aria-expanded')).toBe('false')
    expect(second.text()).not.toContain('33.0 t/s')
    await second.get('[aria-expanded]').trigger('click')
    expect(second.text()).toContain('33.0 t/s')
    expect(first.text()).not.toContain('1.30s')
    await header.trigger('click')
    expect(first.text()).toContain('1.30s')
    expect(second.text()).toContain('1.30s')
    expect(listAccounts).toHaveBeenCalledTimes(1)
    expect(getMetricThresholds).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('migrates existing saved layouts with hourly usage hidden', async () => {
    localStorage.setItem('account-hidden-columns', JSON.stringify([]))
    localStorage.setItem('account-hidden-columns-version', 'scheduler-score-hidden-by-default')

    const wrapper = mountView()
    await flushPromises()

    expect(listAccounts.mock.calls[0]?.[2]).toEqual(expect.objectContaining({
      include_hourly_usage: '0'
    }))
    const columns = wrapper.findComponent(DataTableStub).props('columns') as Array<{ key: string }>
    expect(columns.some(column => column.key === 'hourly_usage')).toBe(false)
    expect(JSON.parse(localStorage.getItem('account-hidden-columns') ?? '[]')).toContain('hourly_usage')
  })

  it('renders per-group scores for grouped accounts', async () => {
    const wrapper = mountView()
    await flushPromises()

    const groupedCell = wrapper.find('[data-test="scheduler-score-2"]')
    expect(groupedCell.exists()).toBe(true)
    expect(groupedCell.text()).toContain('group-five')
    expect(groupedCell.text()).toContain('2')
  })

  it('keeps scheduler score hidden for old saved column settings until the admin opts in again', async () => {
    localStorage.setItem('account-hidden-columns', JSON.stringify(['today_stats']))

    mountView()
    await flushPromises()

    expect(listAccounts.mock.calls[0]?.[2]).toEqual(expect.objectContaining({
      include_scheduler_score: '0'
    }))
    expect(JSON.parse(localStorage.getItem('account-hidden-columns') || '[]')).toContain('scheduler_score')
  })

  it('requests scheduler scores when the migrated column settings explicitly show the column', async () => {
    localStorage.setItem('account-hidden-columns', JSON.stringify(['today_stats']))
    localStorage.setItem('account-hidden-columns-version', 'scheduler-score-hidden-by-default')

    mountView()
    await flushPromises()

    expect(listAccounts.mock.calls[0]?.[2]).toEqual(expect.objectContaining({
      include_scheduler_score: '1'
    }))
  })

  it('still shows a dash when no scheduler score is available', async () => {
    const wrapper = mountView()
    await flushPromises()

    const emptyCell = wrapper.find('[data-test="scheduler-score-3"]')
    expect(emptyCell.exists()).toBe(true)
    expect(emptyCell.text()).toBe('-')
  })

  it('marks accounts whose stream scheduling is degraded', async () => {
    listAccounts.mockResolvedValue({
      items: [{
        ...baseAccount,
        id: 43,
        name: 'degraded-stream',
        stream_degraded: true,
        stream_degradation_level: 2,
        stream_next_probe_at: '2026-07-23T10:00:00Z'
      }],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })

    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-test="status-43"]').text()).toContain('admin.accounts.streamDegraded')
    expect(wrapper.find('[data-test="status-43"]').text()).toContain('admin.accounts.streamNextProbe')
  })
})
