import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

import UsageFilters from '@/features/admin-usage/presentation/widgets/UsageFilters.vue'

// --- i18n messages (only what UsageFilters needs) ---
const messages: Record<string, string> = {
  'admin.usage.userDeletedBadge': 'deleted',
  'admin.usage.userFilter': 'User',
  'admin.usage.searchUserPlaceholder': 'Search user...',
  'usage.apiKeyFilter': 'API Key',
  'admin.usage.searchApiKeyPlaceholder': 'Search API key...',
  'usage.model': 'Model',
  'admin.usage.allModels': 'All Models',
  'admin.usage.account': 'Account',
  'admin.usage.searchAccountPlaceholder': 'Search account...',
  'usage.type': 'Type',
  'admin.usage.allTypes': 'All Types',
  'usage.ws': 'WS',
  'usage.stream': 'Stream',
  'usage.sync': 'Sync',
  'admin.usage.billingType': 'Billing Type',
  'admin.usage.allBillingTypes': 'All Billing Types',
  'admin.usage.billingTypeBalance': 'Balance',
  'admin.usage.billingTypeSubscription': 'Subscription',
  'admin.usage.billingMode': 'Billing Mode',
  'admin.usage.allBillingModes': 'All Billing Modes',
  'admin.usage.billingModeToken': 'Token',
  'admin.usage.billingModePerRequest': 'Per Request',
  'admin.usage.billingModeImage': 'Image',
  'admin.usage.upstreamModelAudit': 'Upstream model audit',
  'admin.usage.allUpstreamModelAudit': 'All response model states',
  'admin.usage.upstreamModelMismatchOnly': 'Mismatched only',
  'admin.usage.upstreamModelMatchedOnly': 'Matched only',
  'admin.usage.group': 'Group',
  'admin.usage.allGroups': 'All Groups',
  'common.refresh': 'Refresh',
  'common.reset': 'Reset',
  'admin.usage.cleanup.button': 'Cleanup',
  'usage.exportExcel': 'Export',
}

// Mock vue-i18n
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => messages[key] ?? key,
    }),
  }
})

// Mock each owning datasource so these tests cannot pass through the legacy admin barrel.
const mockSearchUsers = vi.fn()
const mockSearchApiKeys = vi.fn().mockResolvedValue([])
const mockGroupsList = vi.fn().mockResolvedValue({ items: [] })
const mockGetModelStats = vi.fn().mockResolvedValue({ models: [] })
const mockAccountsList = vi.fn().mockResolvedValue({ items: [] })

vi.mock('@/features/admin-usage/data/datasources/adminUsageDatasource', () => ({
  searchApiKeys: (...args: any[]) => mockSearchApiKeys(...args),
  searchUsers: (...args: any[]) => mockSearchUsers(...args),
}))

vi.mock('@/features/admin-groups/data/datasources/adminGroupQueries', () => ({
  list: (...args: any[]) => mockGroupsList(...args),
}))

vi.mock('@/features/admin-dashboard/data/datasources/adminDashboardDatasource', () => ({
  getModelStats: (...args: any[]) => mockGetModelStats(...args),
}))

vi.mock('@/features/admin-accounts/data/datasources/adminAccountQueries', () => ({
  list: (...args: any[]) => mockAccountsList(...args),
}))

// Default props helper
const defaultFilters = () => ({
  user_id: undefined,
  api_key_id: undefined,
  account_id: undefined,
  model: null,
  request_type: null,
  billing_type: null,
  billing_mode: null,
  upstream_model_mismatch: null,
  group_id: null,
  start_date: '',
  end_date: '',
})

function mountFilters(filters = defaultFilters()) {
  return mount(UsageFilters, {
    props: {
      modelValue: filters,
      exporting: false,
      startDate: '2026-05-01',
      endDate: '2026-05-28',
      showActions: false,
      modelOptions: [],
    },
    global: {
      stubs: {
        Select: true,
        Teleport: true,
      },
    },
  })
}

function deferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((promiseResolve, promiseReject) => {
    resolve = promiseResolve
    reject = promiseReject
  })

  return { promise, resolve, reject }
}

it('keeps cache scope visible on drill-down without offering a broader cleanup', async () => {
  const wrapper = mountFilters()
  await wrapper.setProps({ mode: 'cache', showActions: true })
  expect(wrapper.find('[aria-label="usage.analysis.route"]').exists()).toBe(true)
  expect(wrapper.find('[aria-label="usage.analysis.inputLength"]').exists()).toBe(true)
  for (const [label, values] of Object.entries({
    'usage.cacheDiagnostic.transport': ['http_http', 'http_ws', 'ws_http', 'ws_ws'],
    'usage.analysis.keySource': ['client', 'derived', 'none', 'empty', 'unknown'],
    'usage.analysis.conversation': ['identified', 'unidentified'],
    'usage.analysis.mode': ['full', 'delta', 'explicit', 'prewarm'],
  })) {
    const field = wrapper.getComponent(`[aria-label="${label}"]`)
    expect(field.props('options').map((option: { value: string | null }) => option.value)).toEqual([null, ...values])
  }
  await wrapper.setProps({ mode: 'usage', modelValue: { ...defaultFilters(), cache_conversation: 'unidentified' } })
  expect(wrapper.text()).not.toContain('Cleanup')
  await wrapper.setProps({ mode: 'usage', modelValue: { ...defaultFilters(), cache_route: 'native_chat' } })
  const route = wrapper.getComponent('[aria-label="usage.analysis.route"]')
  expect(route.props('options')[0].value).toBe('all')
  await wrapper.setProps({ modelValue: { ...defaultFilters(), cache_route: 'all' } })
  expect(wrapper.find('[aria-label="usage.analysis.route"]').exists()).toBe(true)
  expect(wrapper.text()).not.toContain('Cleanup')
  expect(wrapper.text()).toContain('Export')
  await wrapper.setProps({ modelValue: defaultFilters() })
  expect(wrapper.text()).toContain('Cleanup')
  wrapper.unmount()
})

it('commits the upstream model independently of the requested model, only in cache scope', async () => {
  const wrapper = mountFilters()
  const selector = 'input[name="cache_upstream_model"]'
  expect(wrapper.find(selector).exists()).toBe(false)
  await wrapper.setProps({ mode: 'cache', modelValue: { ...defaultFilters(), model: 'friendly' } })
  await wrapper.get('[aria-controls]').trigger('click')
  expect(wrapper.text()).toContain('admin.ops.errorDetail.requestedModel')
  const input = wrapper.get<HTMLInputElement>(selector)
  input.element.value = '  routed  '
  await input.trigger('input')
  expect(wrapper.props('modelValue')).not.toHaveProperty('cache_upstream_model')
  await input.trigger('keydown.enter')
  await input.trigger('change')
  expect(wrapper.emitted('change')).toHaveLength(1)
  expect(wrapper.props('modelValue')).toMatchObject({ model: 'friendly', cache_upstream_model: 'routed' })
  await wrapper.setProps({ mode: 'usage' })
  expect(wrapper.get<HTMLInputElement>(selector).element.value).toBe('routed')
  await input.setValue('')
  expect(wrapper.props('modelValue')).not.toHaveProperty('cache_upstream_model')
  expect(wrapper.props('modelValue').model).toBe('friendly')
  expect(wrapper.find(selector).exists()).toBe(false)
  wrapper.unmount()
})

describe('UsageFilters — user search dropdown', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    mockSearchUsers.mockReset()
    mockSearchApiKeys.mockResolvedValue([])
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('(a) labels deleted users with the i18n badge and (b) sorts active users before deleted ones, (c) selection sets user_id', async () => {
    // Arrange: mock returns deleted FIRST (proves sorting re-orders to active-first)
    mockSearchUsers.mockResolvedValue([
      { id: 2, email: 'gone@test.com', deleted: true },
      { id: 1, email: 'active@test.com', deleted: false },
    ])

    const wrapper = mountFilters()

    // Trigger focus (sets showUserDropdown = true) then input (fires debounceUserSearch)
    const input = wrapper.find('input[type="text"]')
    await input.trigger('focus')
    await input.setValue('test')
    await input.trigger('input')

    // Advance debounce timer (300ms) then flush the resolved promise
    vi.advanceTimersByTime(300)
    await flushPromises()

    // --- (b) Sort: active user should appear BEFORE deleted user ---
    // Check the underlying component state via rendered DOM order
    const buttons = wrapper.findAll('.usage-filter-dropdown button[type="button"]')
    const emailTexts = buttons.map((b) => b.text())

    // active@test.com should be listed first
    const activeIdx = emailTexts.findIndex((t) => t.includes('active@test.com'))
    const deletedIdx = emailTexts.findIndex((t) => t.includes('gone@test.com'))
    expect(activeIdx).toBeGreaterThanOrEqual(0)
    expect(deletedIdx).toBeGreaterThanOrEqual(0)
    expect(activeIdx).toBeLessThan(deletedIdx)

    // --- (a) Label: deleted user's button shows the badge text ---
    const deletedButton = buttons[deletedIdx]
    expect(deletedButton.text()).toContain('deleted')

    // active user's button does NOT show the badge text
    const activeButton = buttons[activeIdx]
    expect(activeButton.text()).not.toContain('deleted')

    // --- (c) Selection: clicking active user button sets filters.user_id ---
    await activeButton.trigger('click')
    await flushPromises()

    // The component emits 'update:modelValue' or modifies filters.user_id via toRef
    // selectUser sets filters.value.user_id = u.id and emits 'change'
    const changeEmits = wrapper.emitted('change')
    expect(changeEmits).toBeTruthy()
    expect(changeEmits!.length).toBeGreaterThan(0)

    // Also confirm user_id was set by checking the emitted change came through
    // (the component uses toRef so modelValue is mutated in place and 'change' is emitted)
    expect(wrapper.props('modelValue').user_id).toBe(1)
  })

  it('keeps results from the latest user search when responses arrive out of order', async () => {
    const firstSearch = deferred<Array<{ id: number; email: string; deleted: boolean }>>()
    const secondSearch = deferred<Array<{ id: number; email: string; deleted: boolean }>>()
    mockSearchUsers
      .mockImplementationOnce(() => firstSearch.promise)
      .mockImplementationOnce(() => secondSearch.promise)

    const wrapper = mountFilters()
    const input = wrapper.find('input[type="text"]')
    await input.trigger('focus')

    await input.setValue('a')
    vi.advanceTimersByTime(300)
    await flushPromises()

    await input.setValue('ab')
    vi.advanceTimersByTime(300)
    await flushPromises()

    secondSearch.resolve([{ id: 2, email: 'ab@test.com', deleted: false }])
    await flushPromises()
    expect(wrapper.text()).toContain('ab@test.com')

    firstSearch.resolve([{ id: 1, email: 'a@test.com', deleted: false }])
    await flushPromises()
    expect(wrapper.text()).toContain('ab@test.com')
    expect(wrapper.text()).not.toContain('a@test.com')
  })

  it('does not restore stale user results after the search is cleared', async () => {
    const pendingSearch = deferred<Array<{ id: number; email: string; deleted: boolean }>>()
    mockSearchUsers.mockImplementationOnce(() => pendingSearch.promise)

    const wrapper = mountFilters()
    const input = wrapper.find('input[type="text"]')
    await input.trigger('focus')

    await input.setValue('stale')
    vi.advanceTimersByTime(300)
    await flushPromises()

    await input.setValue('')
    vi.advanceTimersByTime(300)
    await flushPromises()

    pendingSearch.resolve([{ id: 3, email: 'stale@test.com', deleted: false }])
    await flushPromises()
    expect(wrapper.text()).not.toContain('stale@test.com')
  })
})

describe('UsageFilters — model options come from prop (no dup request)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    mockGetModelStats.mockClear()
    mockGroupsList.mockClear()
  })
  afterEach(() => { vi.useRealTimers() })

  it('does not call dashboard.getModelStats on mount and renders model options from prop', async () => {
    const wrapper = mount(UsageFilters, {
      props: {
        modelValue: defaultFilters(),
        exporting: false,
        startDate: '2026-05-01',
        endDate: '2026-05-28',
        showActions: false,
        modelOptions: ['claude-3', 'gpt-4o'],
      },
      global: { stubs: { Select: true, Teleport: true } },
    })
    await flushPromises()

    expect(mockGetModelStats).not.toHaveBeenCalled()

    const opts = (wrapper.vm as any).modelOptions as Array<{ value: string | null; label: string }>
    expect(opts.map((o) => o.value)).toEqual([null, 'claude-3', 'gpt-4o'])
  })

  it('counts native_compaction_v2 in activeSecondaryFilterCount only when showActions is true', () => {
    const filtersWithCompaction = { ...defaultFilters(), native_compaction_v2: true }
    const hiddenActions = mount(UsageFilters, {
      props: {
        modelValue: filtersWithCompaction,
        exporting: false,
        startDate: '2026-05-01',
        endDate: '2026-05-28',
        showActions: false,
        modelOptions: [],
      },
      global: { stubs: { Select: true, Teleport: true } },
    })
    expect((hiddenActions.vm as any).activeSecondaryFilterCount).toBe(0)

    const shownActions = mount(UsageFilters, {
      props: {
        modelValue: filtersWithCompaction,
        exporting: false,
        startDate: '2026-05-01',
        endDate: '2026-05-28',
        showActions: true,
        modelOptions: [],
      },
      global: { stubs: { Select: true, Teleport: true } },
    })
    expect((shownActions.vm as any).activeSecondaryFilterCount).toBe(1)
  })
})
