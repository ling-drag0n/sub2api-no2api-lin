import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import type { AdminUser, ApiKey } from '@/types'
import UserApiKeysDialog from '@/features/admin-users/presentation/widgets/UserApiKeysDialog.vue'

const { getUserApiKeys, getAllGroups, updateApiKeyGroup, showSuccess, showError } = vi.hoisted(() => ({
  getUserApiKeys: vi.fn(),
  getAllGroups: vi.fn(),
  updateApiKeyGroup: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/features/admin-users/data/datasources/adminUsersDatasource', () => ({ getUserApiKeys }))
vi.mock('@/features/admin-groups/data/datasources/adminGroupQueries', () => ({ getAll: getAllGroups }))
vi.mock('@/features/admin-usage/data/datasources/apiKeysDatasource', () => ({ updateApiKeyGroup }))
vi.mock('@/core/stores/appStore', () => ({ useAppStore: () => ({ showSuccess, showError }) }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => `${key}${params ? JSON.stringify(params) : ''}` }),
}))

const user = { id: 7, email: 'u@example.com', username: 'user' } as AdminUser

const createKey = (overrides: Partial<ApiKey> = {}): ApiKey => ({
  id: 11,
  user_id: user.id,
  key: 'sk-test-key',
  name: 'test-key',
  group_id: 1,
  group_version: 'v1',
  group_bindings: [{ group_id: 1, max_rate_multiplier: null }],
  status: 'active',
  ip_whitelist: [],
  ip_blacklist: [],
  last_used_at: null,
  last_used_ip: null,
  quota: 0,
  quota_used: 0,
  expires_at: null,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  concurrency_limit: 0,
  current_concurrency: 0,
  rate_limit_5h: 0,
  rate_limit_1d: 0,
  rate_limit_7d: 0,
  usage_5h: 0,
  usage_1d: 0,
  usage_7d: 0,
  window_5h_start: null,
  window_1d_start: null,
  window_7d_start: null,
  reset_5h_at: null,
  reset_1d_at: null,
  reset_7d_at: null,
  ...overrides,
})

const mountDialog = async (key: ApiKey, pages = 1) => {
  getUserApiKeys.mockResolvedValue({ items: [key], pages })
  getAllGroups.mockResolvedValue([
    { id: 1, name: 'g1', platform: 'openai', subscription_type: 'standard', rate_multiplier: 1 },
    { id: 2, name: 'g2', platform: 'openai', subscription_type: 'standard', rate_multiplier: 1 },
  ])
  const wrapper = mount(UserApiKeysDialog, {
    props: { show: false, user },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        GroupBadge: { props: ['name'], template: '<span>{{ name }}</span>' },
        GroupOptionItem: { props: ['name'], template: '<span>{{ name }}</span>' },
        Teleport: true,
      },
    },
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

const selectGroup = async (wrapper: Awaited<ReturnType<typeof mountDialog>>, name: string) => {
  const trigger = wrapper.findAll('button')[0]
  expect(trigger).toBeTruthy()
  await trigger!.trigger('click')
  const option = wrapper.findAll('button').slice(1).find((button) => button.text().trim() === name)
  expect(option).toBeTruthy()
  await option!.trigger('click')
  await flushPromises()
}

describe('UserApiKeysDialog group binding behavior', () => {
  beforeEach(() => {
    getUserApiKeys.mockReset()
    getAllGroups.mockReset()
    updateApiKeyGroup.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
    vi.spyOn(window, 'confirm').mockReturnValue(true)
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('keeps fallbacks and rate ceilings when selecting the existing primary group again', async () => {
    const key = createKey({
      group_bindings: [
        { group_id: 1, max_rate_multiplier: null },
        { group_id: 2, max_rate_multiplier: 1.5 },
      ],
    })
    const wrapper = await mountDialog(key)

    await selectGroup(wrapper, 'g1')

    expect(window.confirm).not.toHaveBeenCalled()
    expect(updateApiKeyGroup).not.toHaveBeenCalled()
  })

  it('normalizes a conflicting binding when the selected primary matches group_id', async () => {
    const key = createKey({ group_bindings: [{ group_id: 2, max_rate_multiplier: 1.5 }] })
    const updatedKey = createKey({ group_bindings: [{ group_id: 1, max_rate_multiplier: null }] })
    updateApiKeyGroup.mockResolvedValue({ api_key: updatedKey, auto_granted_group_access: false })
    const wrapper = await mountDialog(key)

    await selectGroup(wrapper, 'g1')

    expect(window.confirm).toHaveBeenCalledTimes(1)
    expect(updateApiKeyGroup).toHaveBeenCalledWith(key.id, 1, 'v1')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('confirms before replacing multiple bindings and refreshes the parent after save', async () => {
    const key = createKey({
      group_bindings: [
        { group_id: 1, max_rate_multiplier: null },
        { group_id: 2, max_rate_multiplier: 1.5 },
      ],
    })
    const updatedKey = createKey({ group_id: 2, group_bindings: [{ group_id: 2, max_rate_multiplier: null }] })
    updateApiKeyGroup.mockResolvedValue({ api_key: updatedKey, auto_granted_group_access: false })
    const wrapper = await mountDialog(key)

    await selectGroup(wrapper, 'g2')

    expect(window.confirm).toHaveBeenCalledWith(expect.stringContaining('apiKeyGroupReplaceConfirm'))
    expect(updateApiKeyGroup).toHaveBeenCalledWith(key.id, 2, 'v1')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('reloads on group conflict and only submits the new version after an explicit retry', async () => {
    const key = createKey()
    const wrapper = await mountDialog(key)
    updateApiKeyGroup.mockRejectedValueOnce({ status: 409, reason: 'API_KEY_GROUP_CONFLICT' })
    getUserApiKeys.mockResolvedValueOnce({ items: [createKey({ name: 'fresh-key', group_version: 'v2' })] })

    await selectGroup(wrapper, 'g2')

    expect(showError).toHaveBeenCalledWith('admin.users.apiKeyGroupConflict')
    expect(updateApiKeyGroup).toHaveBeenCalledTimes(1)
    expect(wrapper.emitted('success')).toBeUndefined()
    expect(wrapper.text()).toContain('fresh-key')

    updateApiKeyGroup.mockResolvedValueOnce({ api_key: createKey({ group_version: 'v3' }) })
    await selectGroup(wrapper, 'g2')
    expect(updateApiKeyGroup).toHaveBeenLastCalledWith(key.id, 2, 'v2')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('shows primary and ordered bindings even when the response omits the expanded group', async () => {
    const wrapper = await mountDialog(createKey({
      group_bindings: [
        { group_id: 2, max_rate_multiplier: 1.5 },
        { group_id: 77, max_rate_multiplier: null },
        { group_id: 88, max_rate_multiplier: null },
      ],
      group_binding_names: { 77: 'inactive' },
    }))

    expect(wrapper.find('button').text()).toBe('g1')
    expect(wrapper.text()).toContain('admin.users.apiKeyGroupMismatch')
    expect(wrapper.text()).toContain('g2 (≤1.5×) → inactive → #88')
  })

  it('supports paging and reloads the current page when the version conflicts', async () => {
    const second = createKey({ id: 21, name: 'second-page' })
    const wrapper = await mountDialog(createKey(), 2)
    expect(getUserApiKeys).toHaveBeenCalledOnce()
    getUserApiKeys.mockResolvedValue({ items: [second], page: 2, pages: 2 })
    await wrapper.findAll('button').find((button) => button.text() === 'pagination.next')!.trigger('click')
    await flushPromises()
    expect(getUserApiKeys).toHaveBeenLastCalledWith(user.id, 2)
    expect(wrapper.text()).toContain('second-page')
    updateApiKeyGroup.mockRejectedValueOnce({ status: 409, code: 'API_KEY_GROUP_CONFLICT' })
    await selectGroup(wrapper, 'g2')
    expect(getUserApiKeys).toHaveBeenCalledTimes(3)
    expect(getUserApiKeys).toHaveBeenLastCalledWith(user.id, 2)
    expect(updateApiKeyGroup).toHaveBeenCalledOnce()
  })

  it('does not reload a different user on a late conflict', async () => {
    const wrapper = await mountDialog(createKey())
    let reject!: (error: unknown) => void
    updateApiKeyGroup.mockReturnValueOnce(new Promise((_, fail) => { reject = fail }))
    await selectGroup(wrapper, 'g2')
    getUserApiKeys.mockResolvedValueOnce({ items: [createKey({ id: 50, name: 'other-user-key' })] })
    await wrapper.setProps({ user: { ...user, id: 40 } })
    await flushPromises()
    reject({ status: 409, reason: 'API_KEY_GROUP_CONFLICT' })
    await flushPromises()
    expect(getUserApiKeys).toHaveBeenCalledTimes(2)
    expect(wrapper.text()).toContain('other-user-key')
    expect(showError).not.toHaveBeenCalled()
  })

  it('notifies the parent when a save succeeds after the dialog switched users', async () => {
    const wrapper = await mountDialog(createKey())
    let finish!: (value: unknown) => void
    updateApiKeyGroup.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await selectGroup(wrapper, 'g2')
    await wrapper.setProps({ user: { ...user, id: 40 } })
    finish({ api_key: createKey({ id: 1, group_id: 2 }) })
    await flushPromises()

    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('distinguishes refresh failure from an empty list and allows retrying the read', async () => {
    getUserApiKeys.mockRejectedValueOnce(new Error('offline'))
    const wrapper = await mountDialog(createKey())
    expect(wrapper.text()).toContain('admin.users.failedToLoadApiKeys')
    expect(wrapper.text()).not.toContain('admin.users.noApiKeys')
    await wrapper.find('button').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('test-key')
    expect(updateApiKeyGroup).not.toHaveBeenCalled()
  })

  it('asks before discarding a rate ceiling on a single binding', async () => {
    const wrapper = await mountDialog(createKey({
      group_bindings: [{ group_id: 1, max_rate_multiplier: 1.5 }],
    }))
    vi.mocked(window.confirm).mockReturnValueOnce(false)
    await selectGroup(wrapper, 'g2')
    expect(window.confirm).toHaveBeenCalledOnce()
    expect(updateApiKeyGroup).not.toHaveBeenCalled()
  })
})
