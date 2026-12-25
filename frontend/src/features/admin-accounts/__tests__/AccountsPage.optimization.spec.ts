import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Component } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import AccountsPage from '@/features/admin-accounts/presentation/pages/AccountsPage.vue'
import Pagination from '@/common/widgets/data/Pagination.vue'
import AccountTableFilters from '@/features/admin-accounts/presentation/widgets/AccountTableFilters.vue'
import { AUTO_REFRESH_STORAGE_KEY } from '@/features/admin-accounts/presentation/composables/useAccountsAutoRefresh'
import ConfirmDialog from '@/common/widgets/feedback/ConfirmDialog.vue'
import AccountActionMenu from '@/features/admin-accounts/presentation/widgets/AccountActionMenu.vue'

const {
  listAccounts,
  readOpenAIQuotaSnapshots,
  listWithEtag,
  getStatusSummary,
  getBatchTodayStats,
  getAllProxies,
  getAllGroups,
  batchDelete,
  batchClearError,
  batchRefresh,
  refreshCredentials,
  resetAccountQuota,
  deleteAccount,
  showError,
  showSuccess,
  showWarning
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  readOpenAIQuotaSnapshots: vi.fn(),
  listWithEtag: vi.fn(),
  getStatusSummary: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn(),
  batchDelete: vi.fn(),
  batchClearError: vi.fn(),
  batchRefresh: vi.fn(),
  refreshCredentials: vi.fn(),
  resetAccountQuota: vi.fn(),
  deleteAccount: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
  showWarning: vi.fn()
}))

vi.mock('@/features/admin-accounts/data/datasources/openAIQuotaSnapshots', () => ({ readOpenAIQuotaSnapshots }))

vi.mock('@/features/admin-accounts/data/datasources/adminAccountQueries', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/admin-accounts/data/datasources/adminAccountQueries')>()),
  list: listAccounts,
  listWithEtag,
  getStatusSummary,
  getBatchTodayStats,
  getUpstreamBillingRatesWithEtag: vi.fn().mockResolvedValue({ notModified: true, etag: null, data: null }),
  getUpstreamBillingProbeSettings: vi.fn().mockResolvedValue({ enabled: false, interval_minutes: 30 }),
  getById: vi.fn()
}))

vi.mock('@/features/admin-accounts/data/datasources/adminAccountActions', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/admin-accounts/data/datasources/adminAccountActions')>()),
  batchDelete,
  batchClearError,
  batchRefresh,
  refreshCredentials,
  resetAccountQuota,
  deleteAccount
}))

vi.mock('@/features/admin-proxies/data/datasources/adminProxiesDatasource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/admin-proxies/data/datasources/adminProxiesDatasource')>()),
  getAllWithCount: getAllProxies
}))
vi.mock('@/features/admin-groups/data/datasources/adminGroupQueries', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/admin-groups/data/datasources/adminGroupQueries')>()),
  getAll: getAllGroups
}))
vi.mock('@/core/stores/appStore', () => ({
  useAppStore: () => ({ showError, showSuccess, showWarning, showToast: vi.fn(), hideToast: vi.fn() })
}))
vi.mock('@/core/i18n', () => ({ i18n: { global: { t: (key: string) => key } } }))
vi.mock('@/features/auth/presentation/stores/authStore', () => ({
  useAuthStore: () => ({ token: 'test-token', isSimpleMode: false })
}))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const DataTableStub = {
  props: ['columns', 'data', 'activeRowKey', 'windowScrollMargin'],
  emits: ['rowClick', 'sort'],
  computed: {
    tableWrapperEl(this: { $el: HTMLElement }) { return this.$el }
  },
  template: `
    <div data-test="data-table">
      <slot name="header-select" />
      <div
        v-for="row in data"
        :key="row.id"
        :data-test="'row-' + row.id"
        :data-active="String(activeRowKey === row.id)"
        @click="$emit('rowClick', row)"
      >
        <slot name="cell-select" :row="row" />
        <slot name="cell-name" :row="row" :value="row.name" />
        <slot name="cell-actions" :row="row" />
      </div>
    </div>
  `
}

const sampleAccount = {
  id: 11,
  name: 'alpha-acc',
  platform: 'openai',
  type: 'oauth',
  status: 'active',
  schedulable: true,
  priority: 1,
  concurrency: 5,
  created_at: '2026-12-01T00:00:00Z',
  updated_at: '2026-12-03T00:00:00Z'
}

const mountPage = (dataTable: Component = DataTableStub) =>
  mount(AccountsPage, {
    attachTo: document.body,
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="actions" /><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: dataTable,
        Pagination: true,
        ConfirmDialog: true,
        AccountTableFilters: { template: '<div data-test="account-filters"><slot name="pagination" /></div>' },
        AccountActionMenu: true,
        AccountInspectorDrawer: {
          props: ['show', 'account'],
          emits: ['close'],
          template: '<div v-if="show" data-test="inspector-stub">{{ account?.name }}</div>'
        },
        Icon: true,
        PlatformTypeBadge: true,
        AccountStatusIndicator: true,
        AccountUsageCell: true,
        AccountCapacityCell: true,
        AccountTodayStatsCell: true,
        AccountHourlyUsageCell: true,
        AccountGroupsCell: true,
        AccountPriorityCell: true,
        UpstreamBillingRateCell: true,
        HelpTooltip: true,
        TotpStepUpDialog: true
      }
    }
  })

describe('AccountsPage P0-P3 optimizations', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.clearAllMocks()
    readOpenAIQuotaSnapshots.mockResolvedValue([])
    listAccounts.mockResolvedValue({ items: [sampleAccount], total: 1, page: 1, page_size: 20, pages: 1 })
    listWithEtag.mockResolvedValue({ notModified: true, etag: null, data: null })
    getStatusSummary.mockResolvedValue({
      total: 10,
      active: 7,
      rate_limited: 1,
      temp_unschedulable: 0,
      error: 1,
      unschedulable: 1,
      inactive: 0
    })
    getBatchTodayStats.mockResolvedValue({ stats: {} })
    getAllProxies.mockResolvedValue([])
    getAllGroups.mockResolvedValue([])
    batchDelete.mockResolvedValue({ success: 1, failed: 0, success_ids: [11] })
    batchClearError.mockResolvedValue({ success: 1, failed: 0 })
    batchRefresh.mockResolvedValue({ success: 1, failed: 0 })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    document.body.innerHTML = ''
  })

  it('reads the whole visible OAuth page once, including unschedulable accounts', async () => {
    listAccounts.mockResolvedValueOnce({
      items: [sampleAccount, { ...sampleAccount, id: 12, schedulable: false }, { ...sampleAccount, id: 13, type: 'apikey' }],
      total: 3, page: 1, page_size: 20, pages: 1
    })
    const wrapper = mountPage()
    await flushPromises()
    expect(readOpenAIQuotaSnapshots).toHaveBeenCalledTimes(1)
    expect(readOpenAIQuotaSnapshots).toHaveBeenCalledWith([11, 12], expect.any(AbortSignal))
    wrapper.unmount()
  })

  it('keeps one bottom pager and resets only the desktop table when paging or sorting', async () => {
    vi.stubGlobal('__APP_CONFIG__', { table_default_page_size: 25, table_page_size_options: [25, 50] })
    const wrapper = mountPage()
    await flushPromises()
    const grid = wrapper.get<HTMLElement>('.accounts-grid')
    const scroll = vi.fn()
    grid.element.scrollIntoView = scroll
    const pager = wrapper.getComponent(Pagination)
    expect(wrapper.findAllComponents(Pagination)).toHaveLength(1)
    expect(wrapper.get('[data-test="account-filters"]').find('pagination-stub').exists()).toBe(false)
    expect(grid.element.compareDocumentPosition(pager.element) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(pager.props('compact')).toBe(false)
    expect(pager.props('showMobilePageSize')).toBe(true)
    expect(pager.props('pageSizeOptions')).toEqual(expect.arrayContaining([25, 50, 100, 200]))
    expect(pager.props('pageSize')).toBe(25)
    const dataTable = wrapper.getComponent(DataTableStub)
    const scroller = wrapper.get<HTMLElement>('[data-test="data-table"]').element
    expect(dataTable.props('windowScrollMargin')).toBeUndefined()
    scroller.scrollLeft = 80
    for (const size of [100, 200]) {
      scroller.scrollTop = 300
      pager.vm.$emit('update:pageSize', size)
      await flushPromises()
      expect(listAccounts).toHaveBeenLastCalledWith(1, size, expect.anything(), expect.anything())
      expect(pager.props('pageSize')).toBe(size)
      expect(scroller.scrollTop).toBe(0)
    }
    scroller.scrollTop = 700
    pager.vm.$emit('update:page', 2)
    await flushPromises()
    expect(scroller.scrollTop).toBe(0)
    scroller.scrollTop = 500
    let finishSort!: () => void
    listAccounts.mockImplementationOnce(() => new Promise(resolve => {
      finishSort = () => resolve({ items: [sampleAccount], total: 1, pages: 1 })
    }))
    dataTable.vm.$emit('sort', 'name', 'desc')
    await flushPromises()
    // 虚拟器会在新排序生效时按旧行 ID 锚定，因此要等新数据渲染后再回顶。
    expect(scroller.scrollTop).toBe(500)
    finishSort()
    await flushPromises()
    expect(scroller.scrollTop).toBe(0)
    expect(scroller.scrollLeft).toBe(80)
    expect(scroll).not.toHaveBeenCalled()

    scroller.scrollTop = 500
    await wrapper.get('[aria-label="common.refresh"]').trigger('click')
    await flushPromises()
    expect(scroller.scrollTop).toBe(500)
    wrapper.unmount()
  })

  it('returns focus to the mobile cards only on page changes, not filtering or refreshing', async () => {
    const wrapper = mountPage({ template: '<div data-test="mobile-cards" />' })
    await flushPromises()
    const grid = wrapper.get<HTMLElement>('.accounts-grid').element
    const focus = vi.spyOn(grid, 'focus')
    grid.scrollIntoView = vi.fn()

    await wrapper.get('[data-test="status-kpi-error"]').trigger('click')
    await flushPromises()
    await wrapper.get('[aria-label="common.refresh"]').trigger('click')
    await flushPromises()
    expect(focus).not.toHaveBeenCalled()
    expect(grid.scrollIntoView).not.toHaveBeenCalled()

    wrapper.getComponent(Pagination).vm.$emit('update:page', 2)
    await flushPromises()
    expect(focus).toHaveBeenCalledWith({ preventScroll: true })
    expect(grid.scrollIntoView).toHaveBeenCalledWith({ block: 'start', inline: 'nearest', behavior: 'instant' })
    wrapper.unmount()
  })

  it('debounces the list and summary together without deferring selection clearing or replaying a later sort', async () => {
    const wrapper = mountPage()
    await flushPromises()
    vi.useFakeTimers()
    try {
      const filters = wrapper.getComponent(AccountTableFilters)
      const search = (value: string) => {
        filters.vm.$emit('update:searchQuery', value)
        filters.vm.$emit('change')
      }
      const selected = wrapper.get<HTMLInputElement>('[data-test="row-11"] input')
      await selected.setValue(true)
      const table = wrapper.get<HTMLElement>('[data-test="data-table"]').element
      table.scrollTop = 420
      vi.clearAllMocks()
      for (const value of ['0', '00', '001']) {
        search(value)
        await vi.advanceTimersByTimeAsync(40)
      }
      expect(selected.element.checked).toBe(false)
      expect(listAccounts).not.toHaveBeenCalled()
      expect(getStatusSummary).not.toHaveBeenCalled()
      expect(table.scrollTop).toBe(420)
      await vi.advanceTimersByTimeAsync(300)
      expect(listAccounts).toHaveBeenCalledOnce()
      expect(getStatusSummary).toHaveBeenCalledExactlyOnceWith({ search: '001' })
      expect(table.scrollTop).toBe(0)

      vi.clearAllMocks()
      search('002')
      wrapper.getComponent(DataTableStub).vm.$emit('sort', 'name', 'desc')
      await vi.advanceTimersByTimeAsync(600)
      expect(listAccounts).toHaveBeenCalledOnce()
      expect(listAccounts.mock.calls[0][2]).toMatchObject({ search: '002', sort_order: 'desc' })
      expect(getStatusSummary).toHaveBeenCalledExactlyOnceWith({ search: '002' })

      vi.clearAllMocks()
      search('003')
      await wrapper.get('[aria-label="common.refresh"]').trigger('click')
      await vi.advanceTimersByTimeAsync(600)
      expect(listAccounts).toHaveBeenCalledOnce()
      expect(getStatusSummary).toHaveBeenCalledExactlyOnceWith({ search: '003' })
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('refreshes once when an off-page quota pause expires, without losing selection', async () => {
    vi.useFakeTimers()
    getStatusSummary.mockResolvedValueOnce({
      total: 2, active: 1, quota_paused: 1, quota_pause_until: new Date(Date.now() + 1000).toISOString()
    })
    const wrapper = mountPage()
    try {
      await flushPromises()
      const selected = wrapper.get<HTMLInputElement>('[data-test="row-11"] input')
      await selected.setValue(true)
      vi.clearAllMocks()
      await vi.advanceTimersByTimeAsync(900)
      expect(listWithEtag).not.toHaveBeenCalled()
      await vi.advanceTimersByTimeAsync(8000)
      expect(listWithEtag).toHaveBeenCalledOnce()
      expect(getStatusSummary).toHaveBeenCalledOnce()
      expect(selected.element.checked).toBe(true)
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('discards an in-flight page 1 auto refresh after navigating to page 2', async () => {
    const pageOne = { items: [sampleAccount], total: 21, page: 1, page_size: 20, pages: 2 }
    const pageTwo = { ...pageOne, page: 2, items: [{ ...sampleAccount, id: 21 }] }
    listAccounts.mockResolvedValueOnce(pageOne).mockResolvedValueOnce(pageTwo)
    let finishOldPage!: () => void
    listWithEtag.mockImplementationOnce(() => new Promise(resolve => {
      finishOldPage = () => resolve({ notModified: false, etag: 'old-page', data: pageOne })
    }))
    localStorage.setItem(AUTO_REFRESH_STORAGE_KEY, JSON.stringify({ enabled: true, interval_seconds: 5 }))
    vi.useFakeTimers()
    const wrapper = mountPage()
    try {
      await flushPromises()
      await vi.advanceTimersByTimeAsync(5000)
      expect(listWithEtag).toHaveBeenCalledOnce()
      wrapper.getComponent(Pagination).vm.$emit('update:page', 2)
      await flushPromises()
      expect(wrapper.find('[data-test="row-21"]').exists()).toBe(true)
      // 即使底层没有及时响应取消，旧结果也不能覆盖当前行、计数和 ETag。
      finishOldPage()
      await flushPromises()
      expect(wrapper.find('[data-test="row-21"]').exists()).toBe(true)
      expect(wrapper.find('[data-test="row-11"]').exists()).toBe(false)
      expect(listWithEtag.mock.calls[0][3].signal.aborted).toBe(true)
      expect(getStatusSummary).toHaveBeenCalledOnce()
      await vi.advanceTimersByTimeAsync(5000)
      expect(listWithEtag).toHaveBeenLastCalledWith(2, 20, expect.anything(), expect.objectContaining({ etag: null }))
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('copies the account name without opening the inspector or selecting the row', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    vi.stubGlobal('isSecureContext', true)
    vi.stubGlobal('navigator', { clipboard: { writeText } })
    const wrapper = mountPage()
    await flushPromises()
    const row = wrapper.get('[data-test="row-11"]')
    await row.get('[data-testid="copy-account-name"]').trigger('click')
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith(sampleAccount.name)
    expect(row.get<HTMLInputElement>('input').element.checked).toBe(false)
    expect(wrapper.find('[data-test="inspector-stub"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('presents mixed selection, lets keyboard users reach batch actions and returns to the original row', async () => {
    listAccounts.mockResolvedValueOnce({
      items: [sampleAccount, { ...sampleAccount, id: 12, name: 'beta-acc' }],
      total: 2, page: 1, page_size: 20, pages: 1
    })
    const wrapper = mountPage()
    await flushPromises()

    const all = wrapper.get<HTMLInputElement>('[data-test="data-table"] > label input')
    const first = wrapper.get<HTMLInputElement>('[data-test="row-11"] input')
    expect(all.element.indeterminate).toBe(false)
    first.element.focus()
    await first.setValue(true)
    expect(all.element.indeterminate).toBe(true)
    expect(all.element.checked).toBe(false)
    await wrapper.get('[data-test="row-11"] .jump-to-batch').trigger('click')
    expect(document.activeElement).toBe(wrapper.get('[data-test="bulk-scope"]').element)
    await wrapper.get('[data-test="bulk-clear-selection"]').trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(first.element)
    expect(all.element.indeterminate).toBe(false)
    expect(wrapper.find('[data-test="account-bulk-actions-dock"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="inspector-stub"]').exists()).toBe(false)
    await all.setValue(true)
    expect(first.element.checked).toBe(true)
    expect(all.element.checked).toBe(true)
    wrapper.unmount()
  })

  it('keeps the original toolbar and adds batch actions between the filters and the table', async () => {
    const wrapper = mountPage()
    await flushPromises()

    const toolbar = wrapper.get('[data-test="accounts-toolbar"]')
    const buttons = toolbar.findAll('button').map(button => button.element)
    expect(buttons).toHaveLength(5)
    const expectSameToolbar = () => {
      const current = wrapper.get('[data-test="accounts-toolbar"]').findAll('button')
      expect(current).toHaveLength(buttons.length)
      current.forEach((button, i) => expect(button.element).toBe(buttons[i]))
      expect(toolbar.get('[data-test="account-tools-trigger"]').text()).toContain('admin.accounts.moreActions')
    }

    await wrapper.get('[data-test="row-11"] input').setValue(true)
    expectSameToolbar()
    const filters = wrapper.get('[data-test="account-filters"]').element
    const bulk = wrapper.get('[data-test="account-bulk-actions-dock"]').element
    const table = wrapper.get('[data-test="data-table"]').element
    expect(filters.compareDocumentPosition(bulk) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(bulk.compareDocumentPosition(table) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()

    await wrapper.get('[data-test="bulk-clear-selection"]').trigger('click')
    expect(wrapper.find('[data-test="account-bulk-actions-dock"]').exists()).toBe(false)
    expectSameToolbar()
    wrapper.unmount()
  })

  it('replaces native window.confirm with ConfirmDialog for bulk delete, reset status, and refresh token', async () => {
    const nativeConfirm = vi.fn(() => true)
    vi.stubGlobal('confirm', nativeConfirm)

    const wrapper = mountPage()
    await flushPromises()

    // Select row 11 to reveal the batch actions
    await wrapper.get('[data-test="row-11"] input[type="checkbox"]').trigger('change')
    await flushPromises()

    // Bulk delete uses ConfirmDialog
    await wrapper.get('[data-test="bulk-action-delete"]').trigger('click')
    await flushPromises()
    expect(nativeConfirm).not.toHaveBeenCalled()
    let confirmDlg = wrapper.findAllComponents(ConfirmDialog).find(c => c.props('show'))
    expect(confirmDlg?.props('danger')).toBe(true)
    confirmDlg?.vm.$emit('confirm')
    await flushPromises()
    expect(batchDelete).toHaveBeenCalledWith([11])

    // Re-select and trigger bulk reset status
    await wrapper.get('[data-test="row-11"] input[type="checkbox"]').trigger('change')
    await flushPromises()
    await wrapper.get('[data-test="bulk-group-schedule"]').trigger('click')
    await wrapper.get('[data-test="bulk-action-reset-status"]').trigger('click')
    await flushPromises()
    expect(nativeConfirm).not.toHaveBeenCalled()
    confirmDlg = wrapper.findAllComponents(ConfirmDialog).find(c => c.props('show'))
    expect(confirmDlg).toBeTruthy()
    confirmDlg?.vm.$emit('confirm')
    await flushPromises()
    expect(batchClearError).toHaveBeenCalledWith([11])

    // Re-select and trigger bulk refresh token
    await wrapper.get('[data-test="row-11"] input[type="checkbox"]').trigger('change')
    await flushPromises()
    await wrapper.get('[data-test="bulk-group-sync"]').trigger('click')
    await wrapper.get('[data-test="bulk-action-refresh-token"]').trigger('click')
    await flushPromises()
    expect(nativeConfirm).not.toHaveBeenCalled()
    confirmDlg = wrapper.findAllComponents(ConfirmDialog).find(c => c.props('show'))
    expect(confirmDlg).toBeTruthy()
    confirmDlg?.vm.$emit('confirm')
    await flushPromises()
    expect(batchRefresh).toHaveBeenCalledWith([11])

    wrapper.unmount()
  })

  it('surfaces error feedback for refresh, reset quota, and delete failures instead of failing silently', async () => {
    const consoleErr = vi.spyOn(console, 'error').mockImplementation(() => {})
    refreshCredentials.mockRejectedValueOnce(new Error('refresh boom'))
    resetAccountQuota.mockRejectedValueOnce(new Error('quota boom'))
    deleteAccount.mockRejectedValueOnce(new Error('delete boom'))

    const wrapper = mountPage()
    await flushPromises()

    const menu = wrapper.findComponent(AccountActionMenu)
    menu.vm.$emit('refresh-token', sampleAccount)
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('refresh boom')

    menu.vm.$emit('reset-quota', sampleAccount)
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('quota boom')

    // Click row delete button then confirm
    const deleteButton = wrapper.findAll('[data-test="row-11"] button').find(button => button.text() === 'common.delete')
    await deleteButton!.trigger('click')
    await flushPromises()
    const deleteConfirm = wrapper.findAllComponents(ConfirmDialog).find(c => c.props('show'))
    deleteConfirm?.vm.$emit('confirm')
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('delete boom')

    consoleErr.mockRestore()
    wrapper.unmount()
  })

  it('filters by KPI status card and opens inspector drawer on row click', async () => {
    const wrapper = mountPage()
    await flushPromises()

    const scroller = wrapper.get<HTMLElement>('[data-test="data-table"]').element
    scroller.scrollTop = 420
    expect(listAccounts.mock.calls[0]?.[2]?.lite).toBeUndefined()
    await wrapper.get('[data-test="status-kpi-error"]').trigger('click')
    await flushPromises()
    expect(listAccounts.mock.calls.at(-1)?.[2]).toMatchObject({ status: 'error' })
    expect(getStatusSummary).toHaveBeenCalledOnce()
    expect(scroller.scrollTop).toBe(0)

    // Click row 11 -> opens inspector drawer and marks row active
    await wrapper.get('[data-test="row-11"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="inspector-stub"]').text()).toContain('alpha-acc')
    expect(wrapper.get('[data-test="row-11"]').attributes('data-active')).toBe('true')

    wrapper.unmount()
  })
})
