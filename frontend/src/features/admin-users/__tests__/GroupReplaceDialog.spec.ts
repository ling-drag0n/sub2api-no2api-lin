import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import type { AdminGroup, AdminUser } from '@/types'
import GroupReplaceDialog from '@/features/admin-users/presentation/widgets/GroupReplaceDialog.vue'

const { replaceGroup, showSuccess, showError } = vi.hoisted(() => ({
  replaceGroup: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
}))
vi.mock('@/features/admin-users/data/datasources/adminUsersDatasource', () => ({ replaceGroup }))
vi.mock('@/core/stores/appStore', () => ({ useAppStore: () => ({ showSuccess, showError }) }))
vi.mock('vue-i18n', async (original) => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))

const group = (id: number, overrides: Partial<AdminGroup> = {}) => ({
  id, name: `group-${id}`, platform: 'openai', status: 'active', is_exclusive: true,
  subscription_type: 'standard', ...overrides,
} as AdminGroup)
const source = group(1, { status: 'inactive' })
const target = group(2)
const user = { id: 7, allowed_groups: [1, 3] } as AdminUser

const mountDialog = (allGroups: AdminGroup[] = [source, target]) => mount(GroupReplaceDialog, {
  props: { show: true, user, oldGroup: { id: source.id, name: source.name }, allGroups },
  global: {
    stubs: {
      BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
      Icon: true,
    },
  },
})

describe('GroupReplaceDialog', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    replaceGroup.mockResolvedValue({ migrated_keys: 1 })
  })

  it('allows an inactive source and only lists active exclusive standard targets on the same platform', async () => {
    const wrapper = mountDialog([
      source, target, group(3, { platform: 'anthropic' }), group(4, { is_exclusive: false }),
      group(5, { status: 'inactive' }), group(6, { subscription_type: 'subscription' }),
    ])
    expect(wrapper.findAll('input')).toHaveLength(1)
    expect(wrapper.get('input').attributes('value')).toBe('2')
    await wrapper.get('input').setValue()
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(replaceGroup).toHaveBeenCalledWith(7, 1, 2)
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('requires a known, assigned exclusive standard source and a valid target', async () => {
    const wrapper = mountDialog()
    await wrapper.get('input').setValue()
    for (const allGroups of [
      [target],
      [group(1, { is_exclusive: false }), target],
      [group(1, { subscription_type: 'subscription' }), target],
      [source, group(2, { status: 'inactive' })],
    ]) {
      await wrapper.setProps({ allGroups })
      expect(wrapper.findAll('input')).toHaveLength(0)
      expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
    }
    await wrapper.setProps({ allGroups: [source, target], user: { ...user, allowed_groups: [] } })
    expect(wrapper.findAll('input')).toHaveLength(0)
    expect(replaceGroup).not.toHaveBeenCalled()
  })

  it('clears the previous selection when switching users or source groups', async () => {
    const wrapper = mountDialog([source, target, group(3)])
    await wrapper.get('input[value="2"]').setValue()
    await wrapper.setProps({ user: { ...user, id: 8 } })
    expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
    await wrapper.get('input[value="2"]').setValue()
    await wrapper.setProps({ oldGroup: group(3) })
    expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
    expect(wrapper.find('input[value="3"]').exists()).toBe(false)
    expect(replaceGroup).not.toHaveBeenCalled()
  })

  it('does not close the new dialog when an earlier replacement completes late', async () => {
    let finish!: () => void
    replaceGroup.mockReturnValueOnce(new Promise(resolve => {
      finish = () => resolve({ migrated_keys: 2 })
    }))
    const wrapper = mountDialog()
    await wrapper.get('input').setValue()
    await wrapper.get('button.btn-primary').trigger('click')
    await wrapper.setProps({ user: { ...user, id: 8 } })
    finish()
    await flushPromises()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(showSuccess).not.toHaveBeenCalled()
    expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
  })

  it('refreshes and closes after a group access conflict', async () => {
    replaceGroup.mockRejectedValueOnce({ status: 409, reason: 'GROUP_ACCESS_CHANGED' })
    const wrapper = mountDialog()
    await wrapper.get('input[value="2"]').setValue()
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()

    expect(showError).toHaveBeenCalled()
    expect(wrapper.emitted('refresh')).toHaveLength(1)
    expect(wrapper.emitted('close')).toHaveLength(1)
  })
})
