import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'

import AccountBulkActionsBar from '@/features/admin-accounts/presentation/widgets/AccountBulkActionsBar.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key })
}))

enableAutoUnmount(afterEach)

const mountBar = (props: Record<string, unknown>) =>
  mount(AccountBulkActionsBar, {
    attachTo: document.body,
    props: {
      selectedIds: [],
      ...props
    },
    global: {
      stubs: { Icon: true }
    }
  })

describe('AccountBulkActionsBar', () => {
  it('stays completely hidden when no accounts are selected', () => {
    const wrapper = mountBar({ selectedIds: [], totalResults: 45 })
    expect(wrapper.find('[data-test="account-bulk-actions-dock"]').exists()).toBe(false)
  })

  it('preserves all seven actions in order and all nine actions in their original groups', async () => {
    const wrapper = mountBar({ selectedIds: [1] })
    const ids = (selector: string) => wrapper.findAll(selector).map(button => button.attributes('data-test'))
    expect(ids('[data-test="bulk-actions"] button')).toEqual([
      'bulk-action-edit', 'bulk-action-copy-emails', 'bulk-action-proxy-balance',
      'bulk-group-schedule', 'bulk-group-quota', 'bulk-group-sync', 'bulk-action-delete'
    ])

    const groups = {
      schedule: ['enable-scheduling', 'disable-scheduling', 'reset-status'],
      quota: ['query-upstream-quota', 'query-openai-quota', 'probe-upstream-billing', 'reset-openai-quota'],
      sync: ['refresh-token', 'sync-upstream-models']
    }
    for (const [group, actions] of Object.entries(groups)) {
      const trigger = wrapper.get(`[data-test="bulk-group-${group}"]`)
      await trigger.trigger('click')
      const menu = `[data-test="bulk-menu-${group}"]`
      expect(ids(`${menu} button`)).toEqual(actions.map(action => `bulk-action-${action}`))
      const first = wrapper.get(`${menu} button`)
      expect(document.activeElement).toBe(first.element)
      await first.trigger('keydown', { key: 'Escape' })
      expect(wrapper.find(menu).exists()).toBe(false)
      expect(document.activeElement).toBe(trigger.element)
    }
  })

  it('keeps replace, add and clear distinct and allows cancelling a pending select-all', async () => {
    const wrapper = mountBar({ selectedIds: [1, 3], pageSelected: 1, pageCount: 2, totalResults: 12 })
    const scope = wrapper.get('[data-test="bulk-scope"]')
    await scope.trigger('click')
    await wrapper.get('[data-test="bulk-select-only-page"]').trigger('click')
    expect(wrapper.emitted('select-only-page')).toHaveLength(1)
    await scope.trigger('click')
    await wrapper.get('[data-test="bulk-select-page"]').trigger('click')
    expect(wrapper.emitted('select-page')).toHaveLength(1)
    await wrapper.setProps({ selectingAll: true })
    expect(wrapper.findAll('[data-test="bulk-actions"] button:disabled')).toHaveLength(7)
    await wrapper.get('[data-test="bulk-clear-selection"]').trigger('click')
    expect(wrapper.emitted('clear')).toHaveLength(1)
  })

  it('allows selecting all matching results from the scope menu', async () => {
    const wrapper = mountBar({
      selectedIds: [1],
      totalResults: 45,
      selectingAll: false,
      allResultsSelected: false
    })

    await wrapper.get('[data-test="bulk-scope"]').trigger('click')
    const selectAllBtn = wrapper.get('[data-test="bulk-select-all-results"]')
    await selectAllBtn.trigger('click')
    expect(wrapper.emitted('select-all-results')).toHaveLength(1)
  })

  it('offers email copy and proxy balancing directly, but never acts on a partial select-all', async () => {
    const wrapper = mountBar({ selectedIds: [9, 4], selectingAll: true })
    const copy = wrapper.get('[data-test="bulk-action-copy-emails"]')
    const balance = wrapper.get('[data-test="bulk-action-proxy-balance"]')
    expect(copy.attributes('disabled')).toBeDefined()
    expect(balance.attributes('disabled')).toBeDefined()
    await wrapper.setProps({ selectingAll: false })
    await wrapper.get('[data-test="bulk-group-schedule"]').trigger('click')
    await copy.trigger('click')
    expect(wrapper.emitted('copy-emails')).toHaveLength(1)
    expect(wrapper.find('[data-test="bulk-menu-schedule"]').exists()).toBe(false)
    await wrapper.setProps({ copyingEmails: true })
    expect(copy.attributes('disabled')).toBeDefined()
    expect(copy.attributes('aria-busy')).toBe('true')
    await balance.trigger('click')
    expect(wrapper.emitted('proxy-balance')).toHaveLength(1)
    expect(wrapper.emitted('clear')).toBeUndefined()
  })

  it('syncs selected accounts from Sync & Refresh group and blocks duplicate clicks while running', async () => {
    const wrapper = mountBar({ selectedIds: [1, 2] })
    await wrapper.get('[data-test="bulk-group-sync"]').trigger('click')
    const button = wrapper.get('[data-test="bulk-action-sync-upstream-models"]')
    await button.trigger('click')
    expect(wrapper.emitted('sync-upstream-models')).toHaveLength(1)

    await wrapper.setProps({ syncingUpstreamModels: true })
    await wrapper.get('[data-test="bulk-group-sync"]').trigger('click')
    const runningBtn = wrapper.get('[data-test="bulk-action-sync-upstream-models"]')
    expect(runningBtn.attributes('disabled')).toBeDefined()
    expect(runningBtn.text()).toBe('admin.accounts.bulkActions.modelSyncRunning')
  })

  it('exposes upstream billing probe, OpenAI quota query, and reset-credit actions in Quota & Probe group', async () => {
    const wrapper = mountBar({
      selectedIds: [1, 2],
      totalResults: 45,
      queryingOpenaiQuota: false,
      resettingOpenaiQuota: false
    })

    await wrapper.get('[data-test="bulk-group-quota"]').trigger('click')
    await wrapper.get('[data-test="bulk-action-probe-upstream-billing"]').trigger('click')
    expect(wrapper.emitted('probe-upstream-billing')).toHaveLength(1)

    await wrapper.get('[data-test="bulk-group-quota"]').trigger('click')
    await wrapper.get('[data-test="bulk-action-query-openai-quota"]').trigger('click')
    expect(wrapper.emitted('query-openai-quota')).toHaveLength(1)

    await wrapper.get('[data-test="bulk-group-quota"]').trigger('click')
    await wrapper.get('[data-test="bulk-action-reset-openai-quota"]').trigger('click')
    expect(wrapper.emitted('reset-openai-quota')).toHaveLength(1)

    await wrapper.setProps({ queryingOpenaiQuota: true, resettingOpenaiQuota: true })
    await wrapper.get('[data-test="bulk-group-quota"]').trigger('click')
    expect(wrapper.get('[data-test="bulk-action-query-openai-quota"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-test="bulk-action-reset-openai-quota"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-test="bulk-action-reset-openai-quota"]').text()).toBe(
      'admin.accounts.bulkActions.resetOpenAIQuotaRunning'
    )
  })

  it('triggers bulk edit, scheduling group actions, and delete', async () => {
    const wrapper = mountBar({ selectedIds: [1, 2] })
    await wrapper.get('[data-test="bulk-action-edit"]').trigger('click')
    expect(wrapper.emitted('edit-selected')).toHaveLength(1)

    await wrapper.get('[data-test="bulk-group-schedule"]').trigger('click')
    await wrapper.get('[data-test="bulk-action-enable-scheduling"]').trigger('click')
    expect(wrapper.emitted('toggle-schedulable')?.[0]).toEqual([true])

    await wrapper.get('[data-test="bulk-group-schedule"]').trigger('click')
    await wrapper.get('[data-test="bulk-action-reset-status"]').trigger('click')
    expect(wrapper.emitted('reset-status')).toHaveLength(1)

    await wrapper.get('[data-test="bulk-action-delete"]').trigger('click')
    expect(wrapper.emitted('delete')).toHaveLength(1)
  })
})
