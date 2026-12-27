import { effectScope, reactive, ref, shallowRef } from 'vue'
import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest'
import { useTableSelection } from '@/common/composables/useTableSelection'
import { useAccountsBulkActions } from '@/features/admin-accounts/presentation/composables/useAccountsBulkActions'
import type { Account } from '@/types'

const { list, bulkUpdate } = vi.hoisted(() => ({ list: vi.fn(), bulkUpdate: vi.fn() }))

vi.mock('@/features/admin-accounts/data/datasources/adminAccountQueries', () => ({ list }))
vi.mock('@/features/admin-accounts/data/datasources/adminAccountActions', () => ({ bulkUpdate }))
vi.mock('@/features/admin-accounts/presentation/composables/useAccountEmailCopy', () => ({
  useAccountEmailCopy: () => ({ copyingEmails: ref(false), handleCopyEmails: vi.fn() })
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const rows = (...ids: number[]) => ids.map(id => ({ id, platform: 'openai', type: 'oauth' } as Account))
const result = (...ids: number[]) => ({ items: rows(...ids), total: ids.length, pages: 1 })

function deferList() {
  let resolve!: (page: ReturnType<typeof result>) => void
  let reject!: (error: Error) => void
  list.mockReturnValueOnce(new Promise((ok, fail) => { resolve = ok; reject = fail }))
  return { resolve, reject }
}

function setup() {
  const scope = effectScope()
  onTestFinished(() => scope.stop())
  const accounts = shallowRef(rows(1, 2))
  const pagination = reactive({ total: 3 })
  const selection = useTableSelection({ rows: accounts, getId: account => account.id })
  const openActionConfirm = vi.fn()
  const showError = vi.fn()
  const bulkEditTarget = ref(null)
  const actions = scope.run(() => useAccountsBulkActions({
    accounts,
    params: { platform: 'openai', status: 'active' },
    pagination,
    selIds: selection.selectedIds,
    selectedSet: selection.selectedSet,
    isSelected: selection.isSelected,
    setSelectedIds: selection.setSelectedIds,
    clearSelectedIds: selection.clear,
    selectCurrentPage: selection.selectVisible,
    showBulkEdit: ref(false),
    showProxyBalance: ref(false),
    bulkEditTarget,
    showImportData: ref(false),
    showExportDataDialog: ref(false),
    includeProxyOnExport: ref(false),
    openActionConfirm,
    invalidateUpstreamQuotaState: vi.fn(),
    buildAccountQueryFilters: () => ({}),
    loadAccounts: vi.fn().mockResolvedValue(undefined),
    reloadAccounts: vi.fn().mockResolvedValue(undefined),
    showError,
    showSuccess: vi.fn(),
    showWarning: vi.fn(),
    t: (key: string) => key
  }))!
  return { actions, accounts, selection, pagination, openActionConfirm, showError, bulkEditTarget, scope }
}

describe('account selection across pages', () => {
  beforeEach(() => {
    list.mockReset()
    bulkUpdate.mockReset()
  })

  it('counts the entire page even if virtualized; add, toggle and replace have distinct scopes', () => {
    const { actions, selection, accounts } = setup()
    accounts.value = rows(...Array.from({ length: 100 }, (_, i) => i + 1))
    selection.setSelectedIds([1, 100, 101])
    expect(actions.pageSelected.value).toBe(2)
    actions.selectPage()
    expect(selection.selectedCount.value).toBe(101)
    expect(selection.allVisibleSelected.value).toBe(true)
    selection.toggleVisible(false)
    expect(selection.selectedIds.value).toEqual([101])

    accounts.value = rows(100, 101)
    expect(actions.pageSelected.value).toBe(1)
    selection.select(99)
    actions.selectOnlyPage()
    expect(selection.selectedIds.value).toEqual([100, 101])
  })

  it('freezes shadow-account metadata for a selected bulk edit without altering auth modes', async () => {
    const { actions, accounts, selection, bulkEditTarget } = setup()
    accounts.value = [
      { ...rows(1)[0], credentials: { auth_mode: 'codex' } },
      { ...rows(2)[0], credentials: { auth_mode: 'codex' }, parent_account_id: 1 },
    ]
    selection.setSelectedIds([1, 2])

    expect(actions.selAuthModes.value).toEqual(['codex'])
    expect(actions.selectedHasShadowAccounts.value).toBe(true)
    await actions.openBulkEditSelected()

    expect(bulkEditTarget.value).toMatchObject({
      mode: 'selected',
      accountIds: [1, 2],
      selectedAuthModes: ['codex'],
      selectedHasShadowAccounts: true,
    })
    accounts.value = rows(1, 2)
    expect(actions.selectedHasShadowAccounts.value).toBe(false)
    expect(bulkEditTarget.value).toHaveProperty('selectedHasShadowAccounts', true)
  })

  it('freezes shadow-account metadata loaded for a filtered bulk edit', async () => {
    const { actions, bulkEditTarget } = setup()
    list.mockResolvedValueOnce({
      items: [{ ...rows(3)[0], parent_account_id: 1 }],
      total: 1,
      pages: 1,
    })

    await actions.openBulkEditFiltered()

    expect(bulkEditTarget.value).toMatchObject({
      mode: 'filtered',
      previewCount: 1,
      selectedAuthModes: [''],
      selectedHasShadowAccounts: true,
    })
  })

  it('aborts full-result selection on drag and ignores a late response', async () => {
    const { actions, selection, showError } = setup()
    selection.select(1)
    const request = deferList()
    const pending = actions.handleSelectAllResults()
    expect(list).toHaveBeenCalledWith(1, 1000, expect.objectContaining({
      platform: 'openai', status: 'active', lite: '1'
    }), expect.objectContaining({ signal: expect.any(AbortSignal) }))
    selection.batchUpdate(draft => draft.add(2))
    expect(list.mock.calls[0][3].signal.aborted).toBe(true)
    expect(actions.selectingAllResults.value).toBe(false)
    request.resolve(result(1, 2, 3))
    await pending
    expect(selection.selectedIds.value).toEqual([1, 2])
    expect(actions.allResultsSelected.value).toBe(false)
    expect(showError).not.toHaveBeenCalled()
  })

  it('keeps a new request active if the aborted request rejects after a clear', async () => {
    const { actions, selection, showError } = setup()
    selection.select(1)
    const first = deferList()
    const oldRequest = actions.handleSelectAllResults()
    actions.clearSelection()
    selection.select(2)
    const second = deferList()
    const newRequest = actions.handleSelectAllResults()
    first.reject(new Error('stale request'))
    await oldRequest
    expect(actions.selectingAllResults.value).toBe(true)
    expect(showError).not.toHaveBeenCalled()
    second.resolve(result(1, 2, 3))
    await newRequest
    expect(actions.allResultsSelected.value).toBe(true)
    expect(selection.selectedIds.value).toEqual([1, 2, 3])
    selection.toggle(2)
    expect(actions.allResultsSelected.value).toBe(false)
  })

  it('does not claim to select newly added results when the total changes', async () => {
    const { actions, pagination } = setup()
    list.mockResolvedValueOnce(result(1, 2, 3))
    await actions.handleSelectAllResults()
    expect(actions.allResultsSelected.value).toBe(true)
    pagination.total++
    expect(actions.allResultsSelected.value).toBe(false)
  })

  it('cancels pending selection on teardown and discards its late result', async () => {
    const { actions, selection, scope } = setup()
    selection.select(1)
    const request = deferList()
    const pending = actions.handleSelectAllResults()
    scope.stop()
    expect(list.mock.calls[0][3].signal.aborted).toBe(true)
    request.resolve(result(1, 2, 3))
    await pending
    expect(selection.selectedIds.value).toEqual([1])
  })

  it('confirms an off-page stop and only consumes the selection shown in the confirmation', async () => {
    const { actions, selection, openActionConfirm } = setup()
    selection.setSelectedIds([1, 3])
    bulkUpdate.mockResolvedValueOnce({ success: 2, failed: 0, success_ids: [1, 3] })

    await actions.handleBulkToggleSchedulable(false)

    expect(openActionConfirm).toHaveBeenCalledTimes(1)
    const confirmation = openActionConfirm.mock.calls[0][0]
    expect(confirmation.message).toBe('admin.accounts.bulkActions.disableAcrossPagesConfirm')
    expect(bulkUpdate).not.toHaveBeenCalled()
    const pending = confirmation.onConfirm()
    selection.setSelectedIds([2])
    await pending
    expect(bulkUpdate).toHaveBeenCalledWith([1, 3], { schedulable: false })
    expect(selection.selectedIds.value).toEqual([2])
  })

  it('does not add confirmation for enabling or for a same-page stop', async () => {
    const { actions, selection, openActionConfirm } = setup()
    selection.select(1)
    bulkUpdate.mockResolvedValueOnce({ success: 1, failed: 0, success_ids: [1] })
    await actions.handleBulkToggleSchedulable(false)
    expect(bulkUpdate).toHaveBeenCalledWith([1], { schedulable: false })
    expect(selection.selectedIds.value).toEqual([])

    selection.setSelectedIds([1, 3])
    bulkUpdate.mockResolvedValueOnce({ success: 2, failed: 0, success_ids: [1, 3] })
    await actions.handleBulkToggleSchedulable(true)
    expect(bulkUpdate).toHaveBeenCalledWith([1, 3], { schedulable: true })
    expect(openActionConfirm).not.toHaveBeenCalled()
  })
})
