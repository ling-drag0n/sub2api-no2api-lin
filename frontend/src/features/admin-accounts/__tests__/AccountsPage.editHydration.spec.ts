import { describe, expect, it, vi, beforeEach } from 'vitest'
import { ref } from 'vue'
import { useAccountsRowActions } from '@/features/admin-accounts/presentation/composables/useAccountsRowActions'
import { useAccountsDialogs } from '@/features/admin-accounts/presentation/composables/useAccountsDialogs'
import { hydrateCNAccountEditor } from '@/features/admin-accounts/presentation/hydrateCNAccountEditor'
import type { Account } from '@/types'

const { getByIdMock } = vi.hoisted(() => ({
  getByIdMock: vi.fn(),
}))

vi.mock('@/features/admin-accounts/data/datasources/adminAccountQueries', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/admin-accounts/data/datasources/adminAccountQueries')>()),
  getById: getByIdMock,
}))

vi.mock('@/features/admin-accounts/data/datasources/adminAccountActions', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/admin-accounts/data/datasources/adminAccountActions')>()),
}))

function createRowActionsHarness(initialAccounts: Account[]) {
  const accounts = ref<Account[]>(initialAccounts)
  const edAcc = ref<Account | null>(null)
  const showEdit = ref(false)
  const showError = vi.fn()
  const rowActions = useAccountsRowActions({
    accounts,
    pagination: { page: 1, page_size: 20, total: initialAccounts.length, pages: 1 },
    hasPendingListSync: ref(false),
    edAcc,
    showEdit,
    tempUnschedAcc: ref(null),
    showTempUnsched: ref(false),
    deletingAcc: ref(null),
    showDeleteDialog: ref(false),
    creatingShadowAcc: ref(null),
    showCreateShadowDialog: ref(false),
    reAuthAcc: ref(null),
    showReAuth: ref(false),
    testingAcc: ref(null),
    showTest: ref(false),
    statsAcc: ref(null),
    showStats: ref(false),
    scheduleAcc: ref(null),
    showSchedulePanel: ref(false),
    scheduleModelOptions: ref([]),
    inspectedAccountId: ref(null),
    menu: { show: false, acc: null, anchorRect: null },
    removeSelectedAccounts: vi.fn(),
    updateSchedulableInList: vi.fn(),
    syncAccountRefs: vi.fn(),
    invalidateUpstreamQuotaState: vi.fn(),
    enterAutoRefreshSilentWindow: vi.fn(),
    buildAccountQueryFilters: () => ({} as any),
    reloadAccounts: vi.fn().mockResolvedValue(undefined),
    showError,
    showSuccess: vi.fn(),
    showWarning: vi.fn(),
    t: (key: string) => key,
  })
  return { accounts, edAcc, showEdit, showError, rowActions }
}

describe('Edit account hydration fixes', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('fetches full account details via getById before opening edit dialog so base_url is not lost', async () => {
    const liteRow = {
      id: 42,
      name: 'custom-relay-key',
      platform: 'openai',
      type: 'apikey',
      status: 'active',
      schedulable: true,
      priority: 1,
      concurrency: 5,
      created_at: '2026-12-01T00:00:00Z',
      updated_at: '2026-12-03T00:00:00Z',
    } as unknown as Account

    const detailedAccount = {
      ...liteRow,
      notes: 'relay notes',
      proxy_id: 7,
      credentials: {
        base_url: 'https://relay.example.internal/v1',
        api_key: '***',
        model_mapping: { 'gpt-5.4': 'gpt-5.4' },
      },
      extra: {
        custom_base_url_enabled: true,
        custom_base_url: 'https://relay.example.internal/v1',
      },
    } as unknown as Account

    getByIdMock.mockResolvedValueOnce(detailedAccount)

    const { accounts, edAcc, showEdit, rowActions } = createRowActionsHarness([liteRow])
    await rowActions.handleEdit(liteRow)

    expect(getByIdMock).toHaveBeenCalledWith(42)
    expect(showEdit.value).toBe(true)
    expect((edAcc.value?.credentials as Record<string, unknown>)?.base_url).toBe('https://relay.example.internal/v1')
    expect(edAcc.value?.notes).toBe('relay notes')
    expect((accounts.value[0].credentials as Record<string, unknown>)?.base_url).toBe('https://relay.example.internal/v1')
  })

  it('does not open edit dialog with incomplete lite row when getById fails', async () => {
    const consoleErr = vi.spyOn(console, 'error').mockImplementation(() => {})
    const liteRow = {
      id: 99,
      name: 'lite-only',
      platform: 'openai',
      type: 'apikey',
      status: 'active',
      schedulable: true,
      priority: 1,
      concurrency: 1,
      created_at: '2026-12-01T00:00:00Z',
      updated_at: '2026-12-03T00:00:00Z',
    } as unknown as Account

    getByIdMock.mockRejectedValueOnce(new Error('network error'))

    const { edAcc, showEdit, showError, rowActions } = createRowActionsHarness([liteRow])
    await rowActions.handleEdit(liteRow)

    expect(showEdit.value).toBe(false)
    expect(edAcc.value).toBeNull()
    expect(showError).toHaveBeenCalledWith('network error')
    consoleErr.mockRestore()
  })

  it('falls back to stored protocol URL in hydrateCNAccountEditor when legacy base_url is empty', () => {
    const hydrated = hydrateCNAccountEditor('kimi', {
      api_protocol: 'anthropic',
      api_base_urls: {
        anthropic: 'https://custom-kimi-anthropic.example.com/v1',
      },
    })
    expect(hydrated?.baseURL).toBe('https://custom-kimi-anthropic.example.com/v1')
  })

  it('keeps the active edit snapshot during same-account refresh and syncs it after close', () => {
    const dialogs = useAccountsDialogs()
    const editSnapshot = { id: 42, name: 'draft name', proxy_id: 7 } as unknown as Account
    const refreshed = { id: 42, name: 'server name', proxy_id: 11 } as unknown as Account

    dialogs.edAcc.value = editSnapshot
    dialogs.showEdit.value = true
    const activeEditSnapshot = dialogs.edAcc.value
    dialogs.syncAccountRefs(refreshed)

    expect(dialogs.edAcc.value).toBe(activeEditSnapshot)
    expect(dialogs.edAcc.value?.proxy_id).toBe(7)

    dialogs.showEdit.value = false
    dialogs.syncAccountRefs(refreshed)

    expect(dialogs.edAcc.value).not.toBe(activeEditSnapshot)
    expect(dialogs.edAcc.value?.proxy_id).toBe(11)
  })

  it('continues syncing other same-account references while edit stays open', () => {
    const dialogs = useAccountsDialogs()
    const editSnapshot = { id: 42, name: 'draft name' } as unknown as Account
    const refreshed = { id: 42, name: 'server name' } as unknown as Account

    dialogs.edAcc.value = editSnapshot
    dialogs.showEdit.value = true
    const activeEditSnapshot = dialogs.edAcc.value
    dialogs.reAuthAcc.value = editSnapshot
    dialogs.tempUnschedAcc.value = editSnapshot
    dialogs.menu.acc = editSnapshot

    dialogs.syncAccountRefs(refreshed)

    expect(dialogs.edAcc.value).toBe(activeEditSnapshot)
    expect(dialogs.reAuthAcc.value?.name).toBe('server name')
    expect(dialogs.tempUnschedAcc.value?.name).toBe('server name')
    expect(dialogs.menu.acc?.name).toBe('server name')
  })
})
