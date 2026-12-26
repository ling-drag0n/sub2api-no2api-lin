import { effectScope, nextTick, shallowRef } from 'vue'
import { flushPromises } from '@vue/test-utils'
import { describe, expect, it, onTestFinished, vi } from 'vitest'
import type { Account } from '@/types'
import { refreshOpenAIQuotaBatch } from '../data/datasources/adminAccountActions'
import { useAccountsUpstreamBilling } from '../presentation/composables/useAccountsUpstreamBilling'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('../data/datasources/adminAccountQueries', () => ({}))
vi.mock('../data/datasources/adminAccountActions', () => ({ refreshOpenAIQuotaBatch: vi.fn() }))

function setup(shouldAutoHydrateQuota = false) {
  const row = { id: 7, status: 'active', platform: 'openai', type: 'oauth', proxy_id: 1 } as Account
  const rows = shallowRef([row])
  const patchAccountInList = vi.fn()
  const onQuotaChanged = vi.fn()
  const scope = effectScope()
  onTestFinished(() => scope.stop())
  const billing = scope.run(() => {
    const service = useAccountsUpstreamBilling({
      currentAdminID: () => 1, getAccounts: () => rows.value, getSelectedAccountIDs: () => [7], patchAccountInList,
      getPagination: vi.fn(), getParams: vi.fn(), getSortState: vi.fn(), setAccounts: vi.fn(), isLoading: vi.fn(),
      isAnyModalOpen: vi.fn(), isActionMenuOpen: vi.fn(), isToolsDropdownOpen: vi.fn(), isAutoRefreshDropdownOpen: vi.fn(),
      syncAccountListDerivedParams: vi.fn(), loadAccounts: vi.fn(), syncAccountRefs: vi.fn(), showError: vi.fn(),
      showSuccess: vi.fn(), showProgress: vi.fn(), hideProgress: vi.fn(),
      shouldAutoHydrateQuota: () => shouldAutoHydrateQuota, onQuotaChanged,
    })
    service.registerQuotaHydrationWatch(rows)
    return service
  })!
  const reply = (fetched_at: number) => ({
    results: { 7: { fetched_at, cache_persisted: true, account_auto_enabled: true, account: row } },
    errors: {}, skipped_account_ids: [],
  })
  return { billing, patchAccountInList, rows, row, reply, onQuotaChanged }
}

describe('OpenAI OAuth 批量额度', () => {
  beforeEach(() => vi.clearAllMocks())

  it('同 ID 重授权后清掉缓存，原账号的在途答复也不能改写新账号', async () => {
    const { billing, patchAccountInList, rows, row, reply, onQuotaChanged } = setup()
    vi.mocked(refreshOpenAIQuotaBatch).mockResolvedValueOnce(reply(10))
    await billing.handleBulkQueryOpenAIQuota()
    expect(onQuotaChanged).toHaveBeenCalledOnce()
    expect(patchAccountInList).toHaveBeenCalledOnce()
    expect(billing.bulkOpenAIQuotaResults.get(7)?.fetched_at).toBe(10)
    let finish!: (result: ReturnType<typeof reply>) => void
    vi.mocked(refreshOpenAIQuotaBatch).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const pending = billing.handleBulkQueryOpenAIQuota()
    rows.value = [{ ...row, credentials: { chatgpt_account_id: 'replacement' } }]
    await nextTick()
    expect(billing.bulkOpenAIQuotaResults.has(7)).toBe(false)
    finish(reply(11))
    await pending
    expect(billing.bulkOpenAIQuotaResults.has(7)).toBe(false)
    expect(patchAccountInList).toHaveBeenCalledOnce()
  })

  it('仅普通列表更新时保留结果，再次批查的旧快照不回填', async () => {
    const { billing, rows, row, reply } = setup()
    vi.mocked(refreshOpenAIQuotaBatch).mockResolvedValueOnce(reply(10)).mockResolvedValueOnce(reply(9))
    await billing.handleBulkQueryOpenAIQuota()
    rows.value = [{ ...row, updated_at: '2026-12-01T00:00:00Z' }]
    await nextTick()
    expect(billing.bulkOpenAIQuotaResults.get(7)?.fetched_at).toBe(10)
    await billing.handleBulkQueryOpenAIQuota()
    expect(billing.bulkOpenAIQuotaResults.get(7)?.fetched_at).toBe(10)
  })

  it('SIWC 首屏无快照时由页面批量回填，并复用同一账号的在途请求', async () => {
    const { billing, rows, row } = setup(true)
    rows.value = [{ ...row, credentials: { auth_mode: 'siwc' } }]
    let finish!: (result: ReturnType<typeof reply>) => void
    vi.mocked(refreshOpenAIQuotaBatch).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))

    await nextTick()
    expect(refreshOpenAIQuotaBatch).toHaveBeenCalledWith([7])

    const manual = billing.handleBulkQueryOpenAIQuota()
    expect(refreshOpenAIQuotaBatch).toHaveBeenCalledTimes(1)
    finish({
      results: { 7: { fetched_at: 20, cache_persisted: true, account_auto_enabled: false } },
      errors: {},
      skipped_account_ids: [],
    })
    await Promise.all([manual, flushPromises()])

    expect(refreshOpenAIQuotaBatch).toHaveBeenCalledTimes(1)
    expect(billing.bulkOpenAIQuotaResults.get(7)?.fetched_at).toBe(20)
  })
})
