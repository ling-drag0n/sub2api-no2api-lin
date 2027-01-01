import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, ref } from 'vue'
import { saveAs } from 'file-saver'

import UsageView from '@/features/admin-usage/presentation/pages/UsagePage.vue'

const { list, getStats, getCacheAnalysis, getSnapshotV2, getById, getModelStats, getUserBreakdown, listErrorLogs, routeQuery } = vi.hoisted(() => {
  vi.stubGlobal('localStorage', {
    getItem: vi.fn(() => null),
    setItem: vi.fn(),
    removeItem: vi.fn(),
  })

  return {
    list: vi.fn(),
    getStats: vi.fn(),
    getCacheAnalysis: vi.fn(),
    getSnapshotV2: vi.fn(),
    getById: vi.fn(),
    getModelStats: vi.fn(),
    getUserBreakdown: vi.fn(),
    listErrorLogs: vi.fn(),
    routeQuery: {} as Record<string, string>,
  }
})

vi.mock('file-saver', () => ({ saveAs: vi.fn() }))

const messages: Record<string, string> = {
  'admin.dashboard.timeRange': 'Time Range',
  'admin.dashboard.day': 'Day',
  'admin.dashboard.hour': 'Hour',
  'admin.usage.failedToLoadUser': 'Failed to load user',
  'admin.usage.requestId': 'Request ID',
  'admin.users.columnSettings': 'Column settings',
}

vi.mock('@/features/admin-usage/data/datasources/adminUsageDatasource', () => ({
  cancelCleanupTask: vi.fn(),
  createCleanupTask: vi.fn(),
  getStats,
  getCacheAnalysis,
  list,
  listCleanupTasks: vi.fn(),
  searchApiKeys: vi.fn(),
  searchUsers: vi.fn(),
}))

vi.mock('@/features/admin-dashboard/data/datasources/adminDashboardDatasource', () => ({
  getModelStats,
  getSnapshotV2,
  getUserBreakdown,
}))

vi.mock('@/features/admin-users/data/datasources/adminUsersDatasource', () => ({
  getById,
}))

vi.mock('@/features/admin-users/userBalanceHistoryDialog', () => ({
  default: { name: 'UserBalanceHistoryModal', template: '<div />' },
}))

vi.mock('@/features/admin-ops/data/datasources/opsErrorQueries', () => ({
  listErrorLogs,
}))

vi.mock('@/core/stores/appStore', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showWarning: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn(),
  }),
}))

vi.mock('@/core/utils/format', () => ({
  formatReasoningEffort: (value: string | null | undefined) => value ?? '-',
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => messages[key] ?? key,
    }),
  }
})

vi.mock('vue-router', () => ({
  useRoute: () => ({
    query: routeQuery
  })
}))

const AppLayoutStub = { template: '<div><slot /></div>' }
const UsageFiltersStub = defineComponent({
  setup(_, { expose }) {
    const userKeyword = ref('')
    let userSearchRevision = 0
    const setUserKeyword = (email: string) => {
      userSearchRevision += 1
      userKeyword.value = email
    }
    expose({
      getUserSearchRevision: () => userSearchRevision,
      setUserKeyword,
      simulateUserInput: setUserKeyword,
    })
    return { userKeyword }
  },
  template: '<div><span data-test="user-filter-label">{{ userKeyword }}</span><slot name="after-reset" /></div>',
})
const UsageTableStub = {
  props: ['audience', 'columns'],
  emits: ['userClick'],
  template: '<div data-test="usage-table"><button class="user-click" @click="$emit(\'userClick\', 2)">user</button></div>',
}
const UserTokenRankingStub = {
  emits: ['select-user'],
  template: '<div data-test="ranking"><button class="pick-user" @click="$emit(\'select-user\', 5, \'rank@test.com\')">pick</button></div>',
}
const ModelDistributionChartStub = {
  props: ['metric'],
  emits: ['update:metric'],
  template: `
    <div data-test="model-chart">
      <span class="metric">{{ metric }}</span>
      <button class="switch-metric" @click="$emit('update:metric', 'actual_cost')">switch</button>
    </div>
  `,
}
const GroupDistributionChartStub = {
  props: ['metric'],
  emits: ['update:metric'],
  template: `
    <div data-test="group-chart">
      <span class="metric">{{ metric }}</span>
      <button class="switch-metric" @click="$emit('update:metric', 'actual_cost')">switch</button>
    </div>
  `,
}

const mountRouteFilteredUsageView = () => mount(UsageView, {
  global: { stubs: {
    AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
    UsageTable: true, UsageExportProgress: true, UsageCleanupDialog: true,
    UserBalanceHistoryModal: true, Pagination: true, Select: true,
    DateRangePicker: true, Icon: true, TokenUsageTrend: true,
    ModelDistributionChart: true, GroupDistributionChart: true,
    EndpointDistributionChart: true,
  } },
})

describe('admin UsageView request ID column visibility', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.mocked(localStorage.getItem).mockReset().mockImplementation((key: string) => {
      if (key === 'usage-hidden-columns') return JSON.stringify(['user_agent'])
      return null
    })
    vi.mocked(localStorage.setItem).mockReset()
    list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockReset().mockResolvedValue({
      total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
      total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
    })
    getSnapshotV2.mockReset().mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockReset().mockResolvedValue({ models: [] })
    listErrorLogs.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
  })

  afterEach(() => {
    vi.mocked(localStorage.getItem).mockReset().mockReturnValue(null)
    vi.useRealTimers()
  })

  it('migrates saved preferences with request ID hidden and allows enabling it', async () => {
    const wrapper = mount(UsageView, {
      global: { stubs: {
        AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
        UsageTable: UsageTableStub, UsageExportProgress: true, UsageCleanupDialog: true,
        UserBalanceHistoryModal: true, AuditLogModal: true, Pagination: true, Select: true,
        DateRangePicker: true, Icon: true, TokenUsageTrend: true,
        ModelDistributionChart: true, GroupDistributionChart: true, EndpointDistributionChart: true,
        UserTokenRanking: true, OpsErrorLogTable: true, OpsErrorDetailModal: true,
      } },
    })
    await wrapper.vm.$nextTick()

    const usageTable = wrapper.findComponent(UsageTableStub)
    expect(usageTable.props('audience')).toBe('admin')
    expect(usageTable.props('columns')).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'reasoning_tokens' })]),
    )
    expect(usageTable.props('columns')).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'request_id' })]),
    )
    expect(usageTable.props('columns')).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'upstream_request_id' })]),
    )
    expect(localStorage.setItem).toHaveBeenCalledWith(
      'usage-hidden-columns-version',
      'upstream-request-id-hidden-by-default',
    )

    await wrapper.get('button[title="Column settings"]').trigger('click')
    const requestIdToggle = wrapper.findAll('button').find((button) => button.text() === 'Request ID')
    expect(requestIdToggle).toBeDefined()
    await requestIdToggle!.trigger('click')

    expect(usageTable.props('columns')).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'request_id', label: 'Request ID' })]),
    )
  })
})

describe('admin UsageView route filters', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    Object.keys(routeQuery).forEach((key) => delete routeQuery[key])
    list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockReset().mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockReset().mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockReset().mockResolvedValue({ models: [] })
    getUserBreakdown.mockReset().mockResolvedValue({ users: [] })
    getById.mockReset()
  })

  afterEach(() => {
    Object.keys(routeQuery).forEach((key) => delete routeQuery[key])
    vi.useRealTimers()
  })

  it('defaults to today and keeps the selected rolling window fixed while paging', async () => {
    vi.setSystemTime(new Date(2026, 11, 28, 0, 1))
    list.mockResolvedValue({ items: [], total: 100, pages: 5 })
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()

    const picker = wrapper.getComponent({ name: 'DateRangePicker' })
    expect(picker.props()).toMatchObject({
      startDate: '2026-12-28', endDate: '2026-12-28', rolling24Hours: false,
    })
    picker.vm.$emit('change', {
      startDate: '2026-12-27T00:01:00+08:00', endDate: '2026-12-28T00:01:00+08:00', preset: 'last24Hours',
    })
    await flushPromises()
    expect(picker.props('rolling24Hours')).toBe(true)

    vi.setSystemTime(new Date(2026, 11, 28, 0, 5))
    wrapper.getComponent(UsageFiltersStub).vm.$emit('refresh')
    await flushPromises()
    const { start_date, end_date } = list.mock.lastCall![0]
    expect(Date.parse(end_date)).toBe(Date.now())
    expect(Date.parse(end_date) - Date.parse(start_date)).toBe(86_400_000)
    for (const request of [list, getStats, getModelStats, getSnapshotV2]) {
      expect(request).toHaveBeenCalledTimes(3)
      expect(request.mock.calls[0][0]).toMatchObject({ start_date: '2026-12-28', end_date: '2026-12-28' })
      expect(request.mock.lastCall![0]).toMatchObject({ start_date, end_date })
    }
    expect(getStats.mock.lastCall![0].nocache).toBe(1)
    vi.advanceTimersByTime(60_000)
    wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    await flushPromises()
    expect(list.mock.lastCall![0]).toMatchObject({ page: 2, start_date, end_date })
    wrapper.getComponent(UsageFiltersStub).vm.$emit('refresh')
    await flushPromises()
    expect(list.mock.lastCall![0].page).toBe(1)
    expect(Date.parse(list.mock.lastCall![0].end_date)).toBe(Date.now())
    wrapper.unmount()
  })

  it('loads cache buckets only on demand and carries the selected scope into lists and totals', async () => {
    vi.setSystemTime(new Date(2026, 11, 28, 23, 59, 30))
    getCacheAnalysis.mockReset().mockResolvedValue([])
    const wrapper = mountRouteFilteredUsageView()
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    const filters = wrapper.getComponent(UsageFiltersStub)
    const vm = wrapper.vm as any
    expect(getCacheAnalysis).not.toHaveBeenCalled()
    vm.filters.group_id = 6
    await tabs[3].trigger('click')
    await flushPromises()
    expect(getCacheAnalysis.mock.lastCall![0]).toMatchObject({ start_date: '2026-12-28', group_id: 6, granularity: 'hour' })
    const scope = { model: 'friendly', cache_upstream_model: 'routed', cache_input: '32k_100k', cache_key_source: 'derived', cache_conversation: 'identified', cache_mode: 'delta' }
    Object.assign(vm.filters, scope)
    filters.vm.$emit('change')
    await flushPromises()
    expect(getCacheAnalysis).toHaveBeenCalledTimes(2)
    expect(list).toHaveBeenCalledTimes(1)
    vi.advanceTimersByTime(60_000)
    filters.vm.$emit('refresh')
    await flushPromises()
    expect(getCacheAnalysis).toHaveBeenCalledTimes(3)
    expect(getCacheAnalysis.mock.lastCall![0]).toMatchObject({ start_date: '2026-12-29', ...scope })
    filters.vm.$emit('refresh')
    await flushPromises()
    expect(getCacheAnalysis).toHaveBeenCalledTimes(4)
    wrapper.getComponent({ name: 'UsageCacheAnalysis' }).vm.$emit('select-route', 'siwc_responses', 'http_ws')
    await flushPromises()
    expect(tabs[0].attributes('aria-pressed')).toBe('true')
    for (const fn of [list, getStats]) {
      expect(fn.mock.lastCall![0]).toMatchObject({
        start_date: '2026-12-29', group_id: 6, cache_route: 'siwc_responses', cache_transport: 'http_ws', ...scope,
      })
    }
    expect(list.mock.lastCall![0].page).toBe(1)
    expect(getSnapshotV2).not.toHaveBeenCalled()
    filters.vm.$emit('reset')
    await flushPromises()
    expect(Object.keys(list.mock.lastCall![0]).filter(key => key.startsWith('cache_'))).toEqual([])
    expect(getSnapshotV2).toHaveBeenCalledOnce()
    wrapper.unmount()
  })

  it('refreshes requested models only for relevant cache scope changes and ignores stale results', async () => {
    getCacheAnalysis.mockReset().mockResolvedValue([])
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'A' }] })
    const wrapper = mountRouteFilteredUsageView()
    const vm = wrapper.vm as any
    await flushPromises()
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[3].trigger('click')
    expect(vm.modelNameOptions).toEqual(['A'])
    let finishGroup!: (result: unknown) => void
    getModelStats.mockReturnValueOnce(new Promise(resolve => { finishGroup = resolve }))
    vm.filters.group_id = 4
    await flushPromises()
    expect(vm.modelNameOptions).toEqual([])
    expect(getModelStats.mock.lastCall![0]).toMatchObject({ group_id: 4, model_source: 'requested' })
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'B' }] })
    vm.filters.account_id = 9
    await flushPromises()
    expect(getModelStats.mock.lastCall![0]).toMatchObject({ group_id: 4, account_id: 9 })
    finishGroup({ models: [{ model: 'stale' }] })
    await flushPromises()
    expect(vm.modelNameOptions).toEqual(['B'])
    Object.assign(vm.filters, { model: 'B', cache_upstream_model: 'mapped', cache_key_source: 'client' })
    await flushPromises()
    wrapper.getComponent({ name: 'UsageCacheAnalysis' }).vm.$emit('select-route', 'native_chat')
    await flushPromises()
    expect(getModelStats).toHaveBeenCalledTimes(3)
    expect(vm.modelNameOptions).toEqual(['B'])
    wrapper.unmount()
  })

  it('drops rows and pagination on a failed cache drill-down and retries only that list', async () => {
    list.mockResolvedValueOnce({ items: [{ id: 1 }, { id: 2 }, { id: 3 }], total: 3, total_is_lower_bound: true })
      .mockRejectedValueOnce(new Error('list unavailable'))
      .mockResolvedValueOnce({ items: [{ id: 2 }], total: 1 })
    getCacheAnalysis.mockReset().mockResolvedValue([])
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    expect(wrapper.getComponent({ name: 'Pagination' }).props('total')).toBe(3)
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[3].trigger('click')
    wrapper.getComponent({ name: 'UsageCacheAnalysis' }).vm.$emit('select-route', 'siwc_responses')
    await flushPromises()

    expect(wrapper.findComponent({ name: 'UsageTable' }).exists()).toBe(false)
    expect(wrapper.findComponent({ name: 'Pagination' }).exists()).toBe(false)
    expect(wrapper.get('[role="alert"]').text()).toContain('usage.failedToLoad')
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(list.mock.lastCall![0]).toMatchObject({ page: 1, cache_route: 'siwc_responses', include_cache_diagnostics: 1 })
    expect(getStats).toHaveBeenCalledTimes(2)
    expect(wrapper.getComponent({ name: 'UsageTable' }).props('data')).toEqual([{ id: 2 }])
    expect(wrapper.getComponent({ name: 'Pagination' }).props()).toMatchObject({ total: 1, totalIsLowerBound: false })
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps evidence filters through sorting, paging and route drill-down, then clears them on non-cache tabs', async () => {
    list.mockResolvedValue({ items: [], total: 100, pages: 5 })
    getCacheAnalysis.mockReset().mockResolvedValue([])
    const wrapper = mountRouteFilteredUsageView()
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    const scope = { model: 'friendly', cache_upstream_model: 'routed', cache_transport: 'http_ws', cache_key_source: 'client', cache_conversation: 'identified', cache_mode: 'explicit' }
    await tabs[3].trigger('click')
    Object.assign((wrapper.vm as any).filters, { ...scope, group_id: 5 })
    await flushPromises()
    expect(getCacheAnalysis.mock.lastCall![0]).toMatchObject(scope)
    wrapper.getComponent({ name: 'UsageCacheAnalysis' }).vm.$emit('select-route', 'native_responses')
    await flushPromises()
    wrapper.getComponent({ name: 'UsageTable' }).vm.$emit('sort', 'model', 'asc')
    await flushPromises()
    for (const page of [2, 1]) {
      wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', page)
      await flushPromises()
      expect(list.mock.lastCall![0]).toMatchObject({
        ...scope, cache_route: 'native_responses', page, sort_by: 'model', sort_order: 'asc',
      })
    }
    await tabs[1].trigger('click')
    await flushPromises()
    for (const call of [list, getStats, listErrorLogs]) {
      expect(call.mock.lastCall![0].group_id).toBe(5)
      expect(Object.keys(call.mock.lastCall![0]).filter(key => key.startsWith('cache_'))).toEqual([])
    }
    wrapper.unmount()
  })

  it('never displays previous totals for a failed scope and retries only its statistics', async () => {
    getStats.mockResolvedValueOnce({ total_requests: 42 })
      .mockRejectedValueOnce(new Error('stats unavailable'))
      .mockResolvedValueOnce({ total_requests: 2 })
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    expect(wrapper.getComponent({ name: 'UsageStatsCards' }).props('stats')).toMatchObject({ total_requests: 42 })
    ;(wrapper.vm as any).filters.cache_input = '32k_100k'
    wrapper.getComponent(UsageFiltersStub).vm.$emit('change')
    await flushPromises()
    expect(wrapper.findComponent({ name: 'UsageStatsCards' }).exists()).toBe(false)
    expect(wrapper.get('[role="alert"]').text()).toContain('usage.statsLoadFailed')
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(getStats.mock.lastCall![0]).toMatchObject({ cache_input: '32k_100k', nocache: 1 })
    expect(list).toHaveBeenCalledTimes(2)
    expect(wrapper.getComponent({ name: 'UsageStatsCards' }).props('stats')).toMatchObject({ total_requests: 2 })
    wrapper.unmount()
  })

  it('ignores late list and stats failures after a newer selection succeeds', async () => {
    let rejectList!: (reason: Error) => void
    let rejectStats!: (reason: Error) => void
    list.mockReturnValueOnce(new Promise((_, reject) => { rejectList = reject }))
      .mockResolvedValueOnce({ items: [{ id: 2 }], total: 1 })
    getStats.mockReturnValueOnce(new Promise((_, reject) => { rejectStats = reject }))
      .mockResolvedValueOnce({ total_requests: 1 })
    const wrapper = mountRouteFilteredUsageView()
    ;(wrapper.vm as any).filters.cache_route = 'native_chat'
    wrapper.getComponent(UsageFiltersStub).vm.$emit('change')
    await flushPromises()
    expect(list.mock.calls[0][1].signal.aborted).toBe(true)
    rejectList(new Error('cancelled'))
    rejectStats(new Error('stale'))
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.getComponent({ name: 'UsageTable' }).props('data')).toEqual([{ id: 2 }])
    expect(wrapper.getComponent({ name: 'UsageStatsCards' }).props('stats')).toMatchObject({ total_requests: 1 })
    wrapper.unmount()
  })

  it('does not let late responses replace a new result with no matching rows', async () => {
    let finishList!: (value: unknown) => void
    let finishStats!: (value: unknown) => void
    list.mockReturnValueOnce(new Promise(resolve => { finishList = resolve }))
    getStats.mockReturnValueOnce(new Promise(resolve => { finishStats = resolve }))
    const wrapper = mountRouteFilteredUsageView()
    ;(wrapper.vm as any).filters.cache_route = 'native_responses'
    wrapper.getComponent(UsageFiltersStub).vm.$emit('change')
    await flushPromises()
    finishList({ items: [{ id: 1 }], total: 21, total_is_lower_bound: true })
    finishStats({ total_requests: 21 })
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.getComponent({ name: 'UsageTable' }).props()).toMatchObject({ data: [], loading: false })
    expect(wrapper.getComponent({ name: 'UsageStatsCards' }).props('stats')).toMatchObject({ total_requests: 0 })
    expect(wrapper.findComponent({ name: 'Pagination' }).exists()).toBe(false)
    wrapper.unmount()
  })

  it('retries a failed page without resetting the selected page or sort order', async () => {
    list.mockResolvedValue({ items: [{ id: 1 }], total: 21, total_is_lower_bound: true })
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    wrapper.getComponent({ name: 'UsageTable' }).vm.$emit('sort', 'model', 'asc')
    await flushPromises()
    list.mockRejectedValueOnce(new Error('page unavailable')).mockResolvedValueOnce({ items: [{ id: 21 }], total: 21 })
    wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    await flushPromises()
    expect(wrapper.findComponent({ name: 'Pagination' }).exists()).toBe(false)
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(list.mock.lastCall![0]).toMatchObject({ page: 2, sort_by: 'model', sort_order: 'asc' })
    expect(wrapper.getComponent({ name: 'Pagination' }).props()).toMatchObject({ page: 2, total: 21, totalIsLowerBound: false })
    expect(wrapper.getComponent({ name: 'UsageTable' }).props()).toMatchObject({
      data: [{ id: 21 }], defaultSortKey: 'model', defaultSortOrder: 'asc',
    })
    expect(getStats).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it.each([true, false])('keeps projected times and only adds local TTFT for a cache export (scoped: %s)', async (scoped) => {
    vi.useRealTimers()
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    const vm = wrapper.vm as any
    const scope = scoped
      ? { model: 'friendly', cache_upstream_model: 'routed', cache_route: 'siwc_responses', cache_transport: 'http_http', cache_key_source: 'none', cache_mode: 'full', cache_conversation: 'unidentified' }
      : { model: 'friendly' }
    Object.assign(vm.filters, scope)
    list.mockResolvedValueOnce({
      items: [
        { cache_read_tokens: 0, cache_diagnostic: { state: 'absent' }, first_token_ms: 11 },
        { cache_read_tokens: 0, cache_diagnostic: { state: 'zero' }, first_token_ms: 0, local_first_token_ms: 0 },
        { cache_read_tokens: 1024, cache_diagnostic: { state: 'hit' }, first_token_ms: 350, local_first_token_ms: 800, local_duration_ms: 800 },
        { cache_read_tokens: 512, first_token_ms: 73, local_first_token_ms: 91, local_duration_ms: 90 },
      ],
      total: 4,
    })
    await vm.exportToExcel()
    expect(list.mock.lastCall![0]).toMatchObject({ exact_total: true, ...scope })
    expect(list.mock.lastCall![0].include_cache_diagnostics).toBeUndefined()
    const bytes = await new Promise<ArrayBuffer>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(reader.result as ArrayBuffer)
      reader.onerror = () => reject(reader.error)
      reader.readAsArrayBuffer(vi.mocked(saveAs).mock.lastCall![0] as Blob)
    })
    const XLSX = await import('xlsx')
    const sheet = XLSX.read(bytes).Sheets.Usage
    const [headers, ...rows] = XLSX.utils.sheet_to_json<unknown[]>(sheet, { header: 1, defval: '' })
    const column = headers.indexOf('admin.usage.cacheReadTokens')
    expect(rows.map(row => row[column])).toEqual(['', 0, 1024, 512])
    expect(rows.map(row => row[headers.indexOf('usage.firstToken')])).toEqual([11, 0, 350, 73])
    const localColumn = headers.indexOf('usage.timingLocalFirst')
    if (scoped) expect(rows.map(row => row[localColumn])).toEqual(['', 0, 800, ''])
    else expect(localColumn).toBe(-1)
    wrapper.unmount()
  })

  it('defers ranking filters while inspecting the cache and skips hidden manual reloads', async () => {
    getCacheAnalysis.mockReset().mockResolvedValue([])
    const wrapper = mountRouteFilteredUsageView()
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    await tabs[2].trigger('click')
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenCalledOnce()
    await tabs[3].trigger('click')
    const vm = wrapper.vm as any
    vm.filters.group_id = 4
    await flushPromises()
    vm.filters.account_id = 9
    await flushPromises()
    wrapper.getComponent({ name: 'UsageCacheAnalysis' }).vm.$emit('select-route', 'native_chat')
    await flushPromises()
    wrapper.getComponent(UsageFiltersStub).vm.$emit('refresh')
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenCalledOnce()
    await tabs[2].trigger('click')
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenCalledTimes(2)
    expect(getUserBreakdown.mock.lastCall![0]).toMatchObject({ group_id: 4, account_id: 9 })
    await tabs[0].trigger('click')
    await tabs[2].trigger('click')
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('reloads the mounted ranking once whether or not the timestamp changes', async () => {
    vi.setSystemTime(new Date(2026, 11, 28, 23, 59, 30))
    const wrapper = mountRouteFilteredUsageView()
    const filters = wrapper.getComponent(UsageFiltersStub)
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[2].trigger('click')
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenCalledTimes(1)
    vi.advanceTimersByTime(60_000)
    filters.vm.$emit('refresh')
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenCalledTimes(2)
    expect(getUserBreakdown.mock.lastCall![0]).toMatchObject({ start_date: '2026-12-29', end_date: '2026-12-29' })
    filters.vm.$emit('refresh')
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenCalledTimes(3)
    wrapper.unmount()
  })

  it('keeps explicit route timestamps fixed until reset restores today', async () => {
    vi.setSystemTime(new Date(2026, 11, 28, 23, 58, 30))
    routeQuery.start_date = '2026-10-01T08:00:00+08:00'
    routeQuery.end_date = '2026-10-02T08:00:00+08:00'
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    expect(wrapper.getComponent({ name: 'DateRangePicker' }).props('rolling24Hours')).toBe(false)
    vi.advanceTimersByTime(60_000)
    const filters = wrapper.getComponent(UsageFiltersStub)
    filters.vm.$emit('refresh')
    await flushPromises()
    expect(list.mock.calls[1][0]).toMatchObject(routeQuery)
    filters.vm.$emit('reset')
    expect(list.mock.calls[2][0]).toMatchObject({ start_date: '2026-12-28', end_date: '2026-12-28' })
    vi.advanceTimersByTime(60_000)
    filters.vm.$emit('refresh')
    await flushPromises()
    expect(list.mock.calls[3][0]).toMatchObject({ start_date: '2026-12-29', end_date: '2026-12-29' })
    expect(wrapper.getComponent({ name: 'DateRangePicker' }).props('rolling24Hours')).toBe(false)
    wrapper.unmount()
  })

  it('resets progress before the next page arrives and cancels without an error or download', async () => {
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    list.mockClear()
    vi.mocked(saveAs).mockClear()
    const vm = wrapper.vm as any
    try {
      list.mockResolvedValueOnce({ items: [{ model: "m" }], total: 1 })
      await vm.exportToExcel()
      expect(vm.exportProgress.progress).toBe(100)
      expect(saveAs).toHaveBeenCalledTimes(1)

      list.mockImplementationOnce((_params, { signal }: { signal: AbortSignal }) =>
        new Promise((_resolve, reject) => {
          signal.addEventListener('abort', () => reject(new Error('canceled')), { once: true })
        })
      )
      const pending = vm.exportToExcel()
      await flushPromises()
      expect(list).toHaveBeenCalledTimes(2)
      expect(vm.exportProgress).toMatchObject({ show: true, progress: 0, current: 0, total: 0, estimatedTime: '' })
      vm.cancelExport()
      await pending

      expect(vm.appStore.showError).not.toHaveBeenCalled()
      expect(saveAs).toHaveBeenCalledTimes(1)
      expect(vm.exportProgress.show).toBe(false)
      expect(vm.exporting).toBe(false)
      await vm.exportToExcel()
      expect(saveAs).toHaveBeenCalledTimes(2)
    } finally {
      wrapper.unmount()
    }
  })

  it('still reports genuine export failures', async () => {
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    list.mockClear()
    vi.mocked(saveAs).mockClear()
    const vm = wrapper.vm as any
    const log = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      list.mockRejectedValueOnce(new Error('network failure'))
      await vm.exportToExcel()
      expect(vm.appStore.showError).toHaveBeenCalledWith('Export Failed')
      expect(saveAs).not.toHaveBeenCalled()
      expect(vm.exportProgress.show).toBe(false)
      expect(vm.exporting).toBe(false)
    } finally {
      log.mockRestore()
      wrapper.unmount()
    }
  })

  it('marks the fast list total as a lower bound and clears it on the last page', async () => {
    list.mockResolvedValueOnce({ items: [], total: 21, pages: 2, total_is_lower_bound: true })
      .mockResolvedValueOnce({ items: [], total: 37, pages: 2 })
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    const pagination = wrapper.getComponent({ name: 'Pagination' })
    expect(pagination.props('totalIsLowerBound')).toBe(true)
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ exact_total: false, include_cache_diagnostics: 1 }), expect.anything())

    pagination.vm.$emit('update:page', 2)
    await flushPromises()
    expect(pagination.props('total')).toBe(37)
    expect(pagination.props('totalIsLowerBound')).toBe(false)
  })

  it('shows the routed user while applying user_id to usage requests', async () => {
    routeQuery.user_id = '42'
    getById.mockResolvedValue({ id: 42, email: 'route-user@test.com' })

    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    expect(getById).toHaveBeenCalledWith(42, true)
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 42 }), expect.anything())
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('route-user@test.com')
  })

  it('does not apply a stale routed user label after user_id changes', async () => {
    routeQuery.user_id = '42'
    let resolveLookup!: (user: { id: number; email: string }) => void
    getById.mockReturnValue(new Promise((resolve) => { resolveLookup = resolve }))

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.vm as any).filters.user_id = 84
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).setUserKeyword('current-user@test.com')

    resolveLookup({ id: 42, email: 'stale-user@test.com' })
    await flushPromises()

    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('current-user@test.com')
  })

  it('does not overwrite newer user input when the routed user lookup succeeds', async () => {
    routeQuery.user_id = '42'
    let resolveLookup!: (user: { id: number; email: string }) => void
    getById.mockReturnValue(new Promise((resolve) => { resolveLookup = resolve }))

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).simulateUserInput('new-search@test.com')

    resolveLookup({ id: 42, email: 'route-user@test.com' })
    await flushPromises()

    expect((wrapper.vm as any).filters.user_id).toBe(42)
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('new-search@test.com')
  })

  it('does not overwrite newer user input when the routed user lookup fails', async () => {
    routeQuery.user_id = '42'
    let rejectLookup!: (error: Error) => void
    getById.mockReturnValue(new Promise((_, reject) => { rejectLookup = reject }))

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).simulateUserInput('new-search@test.com')

    rejectLookup(new Error('lookup failed'))
    await flushPromises()

    expect((wrapper.vm as any).filters.user_id).toBe(42)
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('new-search@test.com')
  })

  it('shows the routed user ID when its label lookup fails', async () => {
    routeQuery.user_id = '42'
    getById.mockRejectedValue(new Error('lookup failed'))

    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 42 }), expect.anything())
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('42')
  })

  it('forwards the false model-audit state to all usage dashboard queries', async () => {
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    list.mockClear()
    getStats.mockClear()
    getModelStats.mockClear()
    getSnapshotV2.mockClear()

    const vm = wrapper.vm as any
    vm.filters.upstream_model_mismatch = false
    vm.applyFilters()
    await flushPromises()

    expect(list).toHaveBeenCalledWith(
      expect.objectContaining({ upstream_model_mismatch: false }),
      expect.anything(),
    )
    expect(getStats).toHaveBeenCalledWith(expect.objectContaining({ upstream_model_mismatch: false }))
    expect(getModelStats).toHaveBeenCalledWith(expect.objectContaining({ upstream_model_mismatch: false }))
    expect(getSnapshotV2).toHaveBeenCalledWith(expect.objectContaining({ upstream_model_mismatch: false }))
  })

  it('shows the compaction unfiltered chart note only when native_compaction_v2 filter is active', async () => {
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    expect(wrapper.find('[data-testid="compaction-charts-unfiltered-note"]').exists()).toBe(false)

    ;(wrapper.vm as any).filters.native_compaction_v2 = true
    await wrapper.vm.$nextTick()
    expect(wrapper.find('[data-testid="compaction-charts-unfiltered-note"]').exists()).toBe(true)
  })
})

describe('admin UsageView distribution metric toggles', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getById.mockReset()
    getModelStats.mockReset()

    list.mockResolvedValue({
      items: [],
      total: 0,
      pages: 0,
    })
    getStats.mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({
      trend: [],
      models: [],
      groups: [],
    })
    getModelStats.mockResolvedValue({ models: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('keeps previous model stats visible during refresh until new data arrives', async () => {
    // 首次加载返回 A
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'A', total_tokens: 10 }] })

    const wrapper = mount(UsageView, {
      global: { stubs: {
        AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
        UsageTable: true, UsageExportProgress: true, UsageCleanupDialog: true,
        UserBalanceHistoryModal: true, AuditLogModal: true, Pagination: true, Select: true,
        DateRangePicker: true, Icon: true, TokenUsageTrend: true,
        ModelDistributionChart: ModelDistributionChartStub, GroupDistributionChart: GroupDistributionChartStub,
        EndpointDistributionChart: true, UserTokenRanking: true,
      } },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'A', total_tokens: 10 }])

    // 刷新:让第二次 getModelStats 处于 pending,断言旧数据 A 仍在(不被清空成 [])
    let resolveSecond: (v: any) => void = () => {}
    getModelStats.mockReturnValueOnce(new Promise((res) => { resolveSecond = res }))
    ;(wrapper.vm as any).refreshData()
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'A', total_tokens: 10 }])

    // 新数据到达后替换为 B
    resolveSecond({ models: [{ model: 'B', total_tokens: 20 }] })
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'B', total_tokens: 20 }])
  })

  it('keeps model and group metric toggles independent without refetching chart data', async () => {
    vi.setSystemTime(new Date(2026, 11, 28, 12))
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: true,
          UsageExportProgress: true,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: ModelDistributionChartStub,
          GroupDistributionChart: GroupDistributionChartStub,
          UserTokenRanking: true,
        },
      },
    })

    vi.advanceTimersByTime(120)
    await flushPromises()

    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
    expect(getSnapshotV2.mock.calls[0][0]).toMatchObject({
      start_date: '2026-12-28', end_date: '2026-12-28', granularity: 'hour',
    })

    const modelChart = wrapper.find('[data-test="model-chart"]')
    const groupChart = wrapper.find('[data-test="group-chart"]')

    expect(modelChart.find('.metric').text()).toBe('tokens')
    expect(groupChart.find('.metric').text()).toBe('tokens')

    await modelChart.find('.switch-metric').trigger('click')
    await flushPromises()

    expect(modelChart.find('.metric').text()).toBe('actual_cost')
    expect(groupChart.find('.metric').text()).toBe('tokens')
    expect(getSnapshotV2).toHaveBeenCalledTimes(1)

    await groupChart.find('.switch-metric').trigger('click')
    await flushPromises()

    expect(modelChart.find('.metric').text()).toBe('actual_cost')
    expect(groupChart.find('.metric').text()).toBe('actual_cost')
    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
  })
})

describe('admin UsageView handleUserClick', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getById.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
      total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('opens user via include_deleted when clicking a usage row user', async () => {
    getById.mockResolvedValue({ id: 2, email: 'd@test.com', deleted_at: '2026-05-28T00:00:00Z' })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportProgress: true,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })

    vi.advanceTimersByTime(120)
    await flushPromises()

    await wrapper.find('[data-test="usage-table"] .user-click').trigger('click')
    await flushPromises()

    expect(getById).toHaveBeenCalledWith(2, true)
  })
})

describe('admin UsageView errors tab filter forwarding', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getModelStats.mockReset()
    listErrorLogs.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
      total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockResolvedValue({ models: [] })
    listErrorLogs.mockResolvedValue({ items: [], total: 0, pages: 0 })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  const mountErrorsView = async () => {
    const wrapper = mount(UsageView, {
      global: { stubs: {
        AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
        UsageTable: true, UsageExportProgress: true, UsageCleanupDialog: true,
        UserBalanceHistoryModal: true, AuditLogModal: true, Pagination: true, Select: true,
        DateRangePicker: true, Icon: true, TokenUsageTrend: true,
        ModelDistributionChart: true, GroupDistributionChart: true, EndpointDistributionChart: true,
        UserTokenRanking: true, OpsErrorLogTable: true, OpsErrorDetailModal: true,
      } },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    return wrapper
  }

  const deferErrorList = () => {
    type Page = { items: { id: number }[]; total: number }
    let resolve!: (page: Page) => void
    let reject!: (error: Error) => void
    listErrorLogs.mockReturnValueOnce(new Promise<Page>((res, rej) => {
      resolve = res
      reject = rej
    }))
    return { resolve, reject }
  }

  it('drops hidden error rows when refresh advances the usage window', async () => {
    vi.setSystemTime(new Date(2026, 11, 28, 23, 59, 30))
    const wrapper = await mountErrorsView()
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    listErrorLogs.mockResolvedValueOnce({ items: [{ id: 5 }], total: 1 })
    await tabs[1].trigger('click')
    await flushPromises()
    await tabs[0].trigger('click')
    vi.advanceTimersByTime(60_000)
    wrapper.getComponent(UsageFiltersStub).vm.$emit('refresh')
    await flushPromises()
    expect(listErrorLogs).toHaveBeenCalledTimes(1)
    await tabs[1].trigger('click')
    await flushPromises()
    expect(listErrorLogs).toHaveBeenCalledTimes(2)
    expect(list.mock.calls[1][0]).toMatchObject({ start_date: '2026-12-29', end_date: '2026-12-29' })
    expect(listErrorLogs.mock.calls[1][0]).toMatchObject({
      start_time: new Date(2026, 11, 29).toISOString(),
      end_time: new Date(2026, 11, 29, 23, 59, 59, 999).toISOString(),
    })
    wrapper.unmount()
  })

  it('forwards model/account_id/group_id to listErrorLogs on the errors tab', async () => {
    const wrapper = await mountErrorsView()
    // 模拟用户在过滤器里选择了模型/账户/分组
    const vm = wrapper.vm as any
    vm.filters.model = 'gpt-5.3-codex'
    vm.filters.account_id = 7
    vm.filters.group_id = 3
    await flushPromises()

    // 切换到「错误请求」标签（第二个 tab 按钮）触发 loadAdminErrors
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    await tabs[1].trigger('click')
    await flushPromises()

    expect(listErrorLogs).toHaveBeenCalledWith(expect.objectContaining({
      view: 'all',
      model: 'gpt-5.3-codex',
      account_id: 7,
      group_id: 3,
    }))
  })
  it('keeps the latest error rows and total when requests finish in reverse order', async () => {
    const wrapper = await mountErrorsView()
    const first = deferErrorList()
    listErrorLogs.mockResolvedValueOnce({ items: [{ id: 22 }], total: 22 })
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    const vm = wrapper.vm as any
    vm.filters.user_id = 2
    vm.applyFilters()
    await flushPromises()
    expect(listErrorLogs).toHaveBeenLastCalledWith(expect.objectContaining({ user_id: 2 }))

    first.resolve({ items: [{ id: 11 }], total: 11 })
    await flushPromises()
    expect(vm.errRows).toEqual([{ id: 22 }])
    expect(vm.errTotal).toBe(22)
    wrapper.unmount()
  })

  it('ignores a stale failure while the next error page is loading', async () => {
    const wrapper = await mountErrorsView()
    const first = deferErrorList()
    const second = deferErrorList()
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    const vm = wrapper.vm as any
    vm.onErrPage(2)
    first.reject(new Error('stale'))
    await flushPromises()
    expect(vm.appStore.showError).not.toHaveBeenCalled()
    expect(vm.errLoading).toBe(true)

    second.resolve({ items: [{ id: 21 }], total: 21 })
    await flushPromises()
    expect(vm.errLoading).toBe(false)
    expect(vm.errRows).toEqual([{ id: 21 }])
    wrapper.unmount()
  })

  it('discards pending results when filters change on another tab', async () => {
    const wrapper = await mountErrorsView()
    const first = deferErrorList()
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    await tabs[1].trigger('click')
    await tabs[0].trigger('click')
    const vm = wrapper.vm as any
    vm.filters.user_id = 2
    vm.applyFilters()
    first.resolve({ items: [{ id: 11 }], total: 11 })
    await flushPromises()
    expect(listErrorLogs).toHaveBeenCalledTimes(1)
    expect(vm.errRows).toEqual([])
    expect(vm.errTotal).toBe(0)

    await tabs[1].trigger('click')
    await flushPromises()
    expect(listErrorLogs).toHaveBeenCalledTimes(2)
    expect(listErrorLogs).toHaveBeenLastCalledWith(expect.objectContaining({ user_id: 2 }))
    wrapper.unmount()
  })

  it('does not notify after the view is unmounted', async () => {
    const wrapper = await mountErrorsView()
    const first = deferErrorList()
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    const { showError } = (wrapper.vm as any).appStore
    wrapper.unmount()
    first.reject(new Error('unmounted'))
    await flushPromises()
    expect(showError).not.toHaveBeenCalled()
  })
})

describe('admin UsageView ranking tab', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getModelStats.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
      total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockResolvedValue({ models: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('mounts ranking lazily and drill-down sets user filter then jumps back to usage tab', async () => {
    const wrapper = mount(UsageView, {
      global: { stubs: {
        AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
        UsageTable: true, UsageExportProgress: true, UsageCleanupDialog: true,
        UserBalanceHistoryModal: true, Pagination: true, Select: true,
        DateRangePicker: true, Icon: true, TokenUsageTrend: true,
        ModelDistributionChart: true, GroupDistributionChart: true, EndpointDistributionChart: true,
        UserTokenRanking: UserTokenRankingStub, OpsErrorLogTable: true, OpsErrorDetailModal: true,
      } },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    // 懒挂载:切到排行 tab 前不渲染
    expect(wrapper.find('[data-test="ranking"]').exists()).toBe(false)

    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    expect(tabs).toHaveLength(4)
    await tabs[2].trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="ranking"]').exists()).toBe(true)

    // 下钻:设置 user_id、切回用量明细 tab 并按新筛选重新拉取列表
    list.mockClear()
    await wrapper.find('[data-test="ranking"] .pick-user').trigger('click')
    await flushPromises()

    expect((wrapper.vm as any).activeTab).toBe('usage')
    expect((wrapper.vm as any).filters.user_id).toBe(5)
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 5 }), expect.anything())
  })
})
