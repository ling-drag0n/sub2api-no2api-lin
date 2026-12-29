import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import type { AdminUser } from '@/types'
import UserAllowedGroupsDialog from '@/features/admin-users/presentation/widgets/UserAllowedGroupsDialog.vue'

const { update, getAll, showSuccess, showError } = vi.hoisted(() => ({
  update: vi.fn(),
  getAll: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/features/admin-users/data/datasources/adminUsersDatasource', () => ({ update }))
vi.mock('@/features/admin-groups/data/datasources/adminGroupQueries', () => ({ getAll }))
vi.mock('@/core/stores/appStore', () => ({ useAppStore: () => ({ showSuccess, showError }) }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))

const group = (id: number, isExclusive: boolean) => ({
  id, name: `g${id}`, platform: 'openai', is_exclusive: isExclusive, rate_multiplier: 1,
  subscription_type: 'standard', status: 'active',
})

async function mountDialog(user: Partial<AdminUser>) {
  const wrapper = mount(UserAllowedGroupsDialog, {
    props: { show: false, user: { id: 7, email: 'u@example.com', allowed_groups: [], ...user } as AdminUser },
    global: { stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' }, PlatformIcon: true } },
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

async function save(wrapper: Awaited<ReturnType<typeof mountDialog>>) {
  const button = wrapper.findAll('button').find((b) => b.text().includes('common.save'))
  expect(button).toBeTruthy()
  await button!.trigger('click')
  await flushPromises()
}

describe('UserAllowedGroupsDialog public group restriction', () => {
  beforeEach(() => {
    update.mockReset().mockResolvedValue({})
    getAll.mockReset().mockResolvedValue([group(1, true), group(2, false), group(3, false)])
    showError.mockReset()
    showSuccess.mockReset()
  })

  it('keeps public groups out of allowed_groups when unrestricted', async () => {
    const wrapper = await mountDialog({ allowed_groups: null })
    expect(wrapper.find('[data-testid="public-group-2"]').exists()).toBe(false)
    await save(wrapper)
    expect(update).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="exclusive-group-1"]').trigger('change')
    await save(wrapper)
    expect(update).toHaveBeenCalledWith(7, {
      allowed_groups: [1],
      expected_group_access: { allowed_groups: [], restrict_public_groups: false },
    })
  })

  it('saves only checked public groups when restricted and shows selected/total count with neutral unselected styling', async () => {
    const wrapper = await mountDialog({ allowed_groups: [3], restrict_public_groups: true })
    expect(wrapper.get('[data-testid="public-groups-count"]').text()).toBe('(1/2)')
    expect(wrapper.get('[data-testid="public-group-card-2"]').classes()).toContain('bg-white')
    expect(wrapper.get('[data-testid="public-group-card-3"]').classes()).toContain('border-green-400')
    expect((wrapper.find('[data-testid="public-group-3"]').element as HTMLInputElement).checked).toBe(true)
    await wrapper.find('[data-testid="public-group-2"]').trigger('change')
    expect(wrapper.get('[data-testid="public-groups-count"]').text()).toBe('(2/2)')
    await save(wrapper)
    expect(update).toHaveBeenCalledWith(7, {
      allowed_groups: expect.any(Array),
      expected_group_access: { allowed_groups: [3], restrict_public_groups: true },
    })
    expect([...update.mock.calls[0][1].allowed_groups].sort()).toEqual([2, 3])
  })

  it('shows error toast when save fails', async () => {
    update.mockReset().mockRejectedValue({ message: 'Forbidden' })
    showError.mockReset()
    const wrapper = await mountDialog({ allowed_groups: [1] })
    await wrapper.get('[data-testid="exclusive-group-1"]').trigger('change')
    await save(wrapper)
    expect(showError).toHaveBeenCalledWith('Forbidden')
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(wrapper.emitted('success')).toBeUndefined()
    update.mockResolvedValueOnce({})
    await save(wrapper)
    expect(update.mock.calls[1]).toEqual(update.mock.calls[0])
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('keeps inactive, subscription, unmapped and unrestricted public grants while editing an exclusive grant', async () => {
    getAll.mockResolvedValueOnce([
      group(1, true), group(2, false), { ...group(4, true), status: 'inactive' },
      { ...group(5, true), subscription_type: 'subscription' }, group(1001, true),
    ])
    const wrapper = await mountDialog({ allowed_groups: [1, 2, 4, 5, 99] })
    expect(getAll).toHaveBeenCalledWith()
    expect(wrapper.find('[data-testid="exclusive-group-4"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="exclusive-group-5"]').exists()).toBe(false)
    await wrapper.get('[data-testid="exclusive-group-1"]').trigger('change')
    await wrapper.get('[data-testid="exclusive-group-1001"]').trigger('change')
    await save(wrapper)
    expect(update).toHaveBeenCalledWith(7, {
      allowed_groups: [2, 4, 5, 99, 1001],
      expected_group_access: { allowed_groups: [1, 2, 4, 5, 99], restrict_public_groups: false },
    })
  })

  it('sends only changed rates and uses null only for the rate explicitly cleared', async () => {
    const wrapper = await mountDialog({
      allowed_groups: [1, 2, 99],
      group_rates: { 1: 1.5, 2: 0.9, 3: 0.2, 99: 2 },
    })
    const inputs = wrapper.findAll('input[type="number"]')
    await inputs[0]!.setValue('2.5')
    await inputs[1]!.setValue('')
    await save(wrapper)
    expect(update).toHaveBeenCalledWith(7, { group_rates: { 1: 2.5, 2: null } })
  })

  it('sends only a restriction change when the set of grants is unchanged', async () => {
    const wrapper = await mountDialog({ allowed_groups: [1, 99], restrict_public_groups: true })
    await wrapper.get('[data-testid="restrict-public-groups"]').trigger('change')
    await save(wrapper)
    expect(update).toHaveBeenCalledWith(7, {
      restrict_public_groups: false,
      expected_group_access: { allowed_groups: [1, 99], restrict_public_groups: true },
    })
  })

  it('keeps the original checked subset after toggling public restrictions off and back on', async () => {
    const wrapper = await mountDialog({ allowed_groups: [3, 99], restrict_public_groups: true })
    const toggle = wrapper.get('[data-testid="restrict-public-groups"]')
    await toggle.trigger('change')
    await toggle.trigger('change')
    expect(wrapper.get('[data-testid="public-groups-count"]').text()).toBe('(1/2)')
    await save(wrapper)
    expect(update).not.toHaveBeenCalled()
  })

  it('blocks a save on catalog failure and enables editing after retry', async () => {
    getAll.mockRejectedValueOnce(new Error('offline'))
    const wrapper = await mountDialog({ allowed_groups: [1] })
    expect(wrapper.text()).toContain('admin.users.failedToLoadGroups')
    expect(wrapper.text()).not.toContain('common.noGroupsAvailable')
    await save(wrapper)
    expect(update).not.toHaveBeenCalled()
    await wrapper.findAll('button').find(button => button.text() === 'common.retry')!.trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="exclusive-group-1"]').trigger('change')
    await save(wrapper)
    expect(update).toHaveBeenCalledWith(7, {
      allowed_groups: [],
      expected_group_access: { allowed_groups: [1], restrict_public_groups: false },
    })
  })

  it('refreshes the parent and closes stale access settings on conflict without retrying', async () => {
    update.mockRejectedValueOnce({ status: 409, reason: 'GROUP_ACCESS_CHANGED' })
    const wrapper = await mountDialog({ allowed_groups: [1, 99] })
    await wrapper.get('[data-testid="exclusive-group-1"]').trigger('change')
    await save(wrapper)
    expect(update).toHaveBeenCalledOnce()
    expect(showError).toHaveBeenCalledWith('admin.users.groupAccessConflict')
    expect(showSuccess).not.toHaveBeenCalled()
    expect(wrapper.emitted('success')).toBeUndefined()
    expect(wrapper.emitted('refresh')).toHaveLength(1)
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it('ignores late save success after switching to another user', async () => {
    let finish!: () => void
    update.mockReturnValueOnce(new Promise<void>(resolve => { finish = resolve }))
    const wrapper = await mountDialog({ allowed_groups: [1] })
    await wrapper.get('[data-testid="exclusive-group-1"]').trigger('change')
    await save(wrapper)
    await wrapper.setProps({ user: { id: 8, email: 'other@example.com', allowed_groups: [] } as AdminUser })
    await flushPromises()
    finish()
    await flushPromises()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(wrapper.emitted('success')).toBeUndefined()
    expect(wrapper.emitted('refresh')).toHaveLength(1)
    expect(showSuccess).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="exclusive-group-1"]').trigger('change')
    await save(wrapper)
    expect(update).toHaveBeenLastCalledWith(8, {
      allowed_groups: [1],
      expected_group_access: { allowed_groups: [], restrict_public_groups: false },
    })
  })

  it('ignores late errors after closing the dialog', async () => {
    let reject!: (reason: unknown) => void
    update.mockReturnValueOnce(new Promise((_, fail) => { reject = fail }))
    const wrapper = await mountDialog({ allowed_groups: [1] })
    await wrapper.get('[data-testid="exclusive-group-1"]').trigger('change')
    await save(wrapper)
    await wrapper.get('button.btn-secondary').trigger('click')
    reject({ status: 409, reason: 'GROUP_ACCESS_CHANGED' })
    await flushPromises()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(wrapper.emitted('refresh')).toBeUndefined()
    expect(showError).not.toHaveBeenCalled()
  })
})
