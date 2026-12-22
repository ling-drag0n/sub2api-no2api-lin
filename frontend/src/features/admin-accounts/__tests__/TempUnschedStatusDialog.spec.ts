import { afterEach, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'
import TempUnschedStatusDialog from '../presentation/widgets/TempUnschedStatusDialog.vue'

const { loadStatus } = vi.hoisted(() => ({ loadStatus: vi.fn() }))
vi.mock('../data/datasources/adminAccountQueries', () => ({ getTempUnschedulableStatus: loadStatus }))
vi.mock('../data/datasources/adminAccountActions', () => ({ recoverState: vi.fn() }))
vi.mock('@/core/stores/appStore', () => ({ useAppStore: () => ({}) }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key })
}))

enableAutoUnmount(afterEach)
afterEach(() => { vi.useRealTimers() })

it('expires an open cooldown detail without a new request or a stale recovery button', async () => {
  vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
  vi.setSystemTime(new Date('2026-12-21T12:00:00Z'))
  const now = Date.now() / 1000
  loadStatus.mockResolvedValueOnce({
    active: true,
    state: { until_unix: now + 2, triggered_at_unix: now, status_code: 401, rule_index: -1 }
  })
  const wrapper = mount(TempUnschedStatusDialog, {
    props: { show: true, account: { id: 7, name: 'test' } as Account },
    global: { stubs: { BaseDialog: { template: '<div><slot/><slot name="footer"/></div>' } } }
  })
  await flushPromises()
  expect(wrapper.text()).toContain('401')
  expect(wrapper.text()).toContain('2s')
  await vi.advanceTimersByTimeAsync(1000)
  expect(wrapper.text()).toContain('1s')
  await vi.advanceTimersByTimeAsync(1000)
  expect(wrapper.text()).toContain('admin.accounts.tempUnschedulable.notActive')
  expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
  expect(loadStatus).toHaveBeenCalledTimes(1)
})
