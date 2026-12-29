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

const mountDialog = async (key: ApiKey) => {
  getUserApiKeys.mockResolvedValue({ items: [key] })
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
  const option = wrapper.findAll('button').find((button) => button.text().trim() === name)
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
    expect(updateApiKeyGroup).toHaveBeenCalledWith(key.id, 1)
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
    expect(updateApiKeyGroup).toHaveBeenCalledWith(key.id, 2)
    expect(wrapper.emitted('success')).toHaveLength(1)
  })
})
