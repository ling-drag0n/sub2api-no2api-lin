import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import zh from '@/core/i18n/locales/zh/common'
import en from '@/core/i18n/locales/en/common'
import zhBalance from '@/core/i18n/locales/zh/admin/accounts.proxy-balance'
import enBalance from '@/core/i18n/locales/en/admin/accounts.proxy-balance'
import type { ProxyBalancePreview } from '../data/datasources/accountProxyBalanceDatasource'
import AccountProxyBalanceDialog from '../presentation/widgets/AccountProxyBalanceDialog.vue'

const { getAll, getAutoAssignmentSettings, previewProxyBalance, applyProxyBalance } = vi.hoisted(() => ({
  getAll: vi.fn(),
  getAutoAssignmentSettings: vi.fn(),
  previewProxyBalance: vi.fn(),
  applyProxyBalance: vi.fn()
}))
vi.mock('@/features/admin-proxies/data/datasources/adminProxiesDatasource', () => ({ getAssignmentOptions: getAll, getAutoAssignmentSettings }))
vi.mock('../data/datasources/accountProxyBalanceDatasource', () => ({ previewProxyBalance, applyProxyBalance }))

enableAutoUnmount(afterEach)

const proxy = (id: number) => ({
  id, name: `Proxy ${id}`, protocol: 'https', host: `edge-${id}.test`, port: 443,
  status: 'active', health_status: 'healthy', expires_at: null, username: 'private-user', password: 'private-key'
})
const plan: ProxyBalancePreview = {
  plan_token: 'plan-A', changed: 2, unchanged: 1, skipped_bound: 1, skipped_shadows: 1, cleared_fallbacks: 0, overridden_egress: 0,
  loads: [{ proxy_id: 1, before: 5, after: 5 }, { proxy_id: 3, before: 1, after: 3 }]
}
const preview = '[data-test="balance-preview"]'
const apply = '[data-test="balance-apply"]'
const reload = '[data-test="balance-reload"]'
const checkboxes = 'input[type="checkbox"]'

async function render(accountIds = [10, 9, 8, 7, 6], locale = 'zh') {
  const i18n = createI18n({
    legacy: false, locale,
    messages: {
      zh: { ...zh, admin: { accounts: { proxyBalance: zhBalance } } },
      en: { ...en, admin: { accounts: { proxyBalance: enBalance } } }
    }
  })
  const wrapper = mount(AccountProxyBalanceDialog, {
    props: { accountIds },
    global: { plugins: [i18n], stubs: { teleport: true, Icon: true } }
  })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  getAutoAssignmentSettings.mockReset().mockResolvedValue({ enabled: false })
  getAll.mockReset().mockResolvedValue([
    { ...proxy(3), health_status: 'unknown' }, { ...proxy(2), status: 'inactive' },
    proxy(1), { ...proxy(4), expires_at: '2001-01-01T00:00:00Z' },
    { ...proxy(5), health_status: 'unhealthy' }, { ...proxy(6), health_status: 'degraded' },
    { ...proxy(7), expires_at: 'invalid' }, { ...proxy(8), health_status: undefined }, proxy(-1)
  ])
  previewProxyBalance.mockReset().mockResolvedValue(plan)
  applyProxyBalance.mockReset().mockResolvedValue({ changed: 2 })
})

describe('AccountProxyBalanceDialog', () => {
  it('only offers eligible proxies, previews full selection and applies exactly the confirmed snapshot', async () => {
    const wrapper = await render()
    expect(wrapper.findAll<HTMLInputElement>(checkboxes).map(row => [row.element.value, row.element.checked]))
      .toEqual([['1', true], ['3', true]])
    expect(wrapper.html()).not.toContain('private-')
    expect(wrapper.get('input[value="unbound"]').element).toHaveProperty('checked', true)
    expect(previewProxyBalance).not.toHaveBeenCalled()
    const input = { account_ids: [10, 9, 8, 7, 6], proxy_ids: [1, 3], mode: 'unbound' }
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    expect(previewProxyBalance).toHaveBeenCalledWith(input, expect.any(AbortSignal))
    expect(applyProxyBalance).not.toHaveBeenCalled()
    expect(wrapper.findAll('tbody tr').map(row => row.findAll('td').map(cell => cell.text()))).toEqual([['5', '5'], ['1', '3']])
    expect(wrapper.text()).toContain('将更新 2 个主账号')
    expect(wrapper.text()).toContain('保留原绑定 1')
    expect(wrapper.text()).toContain('跳过影子账号 1')
    await wrapper.get(apply).trigger('click')
    await flushPromises()
    expect(applyProxyBalance).toHaveBeenCalledWith(input, 'plan-A', expect.stringMatching(/^account-proxy-balance-/))
    expect(wrapper.emitted('applied')).toEqual([[2]])
  })

  it('searches by ID, name and address, and explicitly replaces the selection with matches', async () => {
    const wrapper = await render()
    await wrapper.get('[data-test="balance-clear"]').trigger('click')
    expect(wrapper.get(preview).attributes('disabled')).toBeDefined()
    const search = wrapper.get('input[type="search"]')
    for (const term of ['#3', 'PROXY 3', 'edge-3.test:443']) {
      await search.setValue(term)
      expect(wrapper.findAll(checkboxes)).toHaveLength(1)
    }
    await wrapper.get('[data-test="balance-select"]').trigger('click')
    await search.setValue('')
    expect(wrapper.findAll<HTMLInputElement>(checkboxes).map(row => row.element.checked)).toEqual([false, true])
    await wrapper.get('input[value="rebalance"]').setValue()
    previewProxyBalance.mockResolvedValueOnce({ ...plan, loads: [plan.loads[1]], cleared_fallbacks: 1, overridden_egress: 2 })
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    expect(previewProxyBalance.mock.calls[0][0]).toMatchObject({ proxy_ids: [3], mode: 'rebalance' })
    expect(wrapper.text()).toContain('清除 1 个主账号')
    expect(wrapper.text()).toContain('2 个主账号从直连或 IPv6 切换到代理')
    await wrapper.get('[data-test="balance-back"]').trigger('click')
    expect(wrapper.find(apply).exists()).toBe(false)
    expect(wrapper.get('input[value="rebalance"]').element).toHaveProperty('checked', true)
  })

  it('invalidates stale in-flight and completed previews when the selection or mode changes', async () => {
    let resolve!: (value: ProxyBalancePreview) => void
    previewProxyBalance.mockImplementationOnce(() => new Promise(done => { resolve = done }))
    const wrapper = await render()
    await wrapper.get(preview).trigger('click')
    expect(wrapper.get(preview).attributes('disabled')).toBeDefined()
    await wrapper.get('input[value="rebalance"]').setValue()
    expect(previewProxyBalance.mock.calls[0][1].aborted).toBe(true)
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    resolve({ ...plan, changed: 4, plan_token: 'old' })
    await flushPromises()
    expect(wrapper.text()).toContain('将更新 2 个主账号')
    await wrapper.setProps({ accountIds: [20, 19, 18, 17, 16] })
    expect(wrapper.find(apply).exists()).toBe(false)
    expect(applyProxyBalance).not.toHaveBeenCalled()
  })

  it('blocks double submission, cancellation and Escape while applying, and retries an ambiguous result with the same key', async () => {
    let reject!: (error: Error) => void
    applyProxyBalance.mockImplementationOnce(() => new Promise((_, fail) => { reject = fail }))
    const wrapper = await render()
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    await wrapper.get(apply).trigger('click')
    await wrapper.get(apply).trigger('click')
    await wrapper.get('[data-test="balance-cancel"]').trigger('click')
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(applyProxyBalance).toHaveBeenCalledTimes(1)
    reject(new Error('private-error'))
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.applyFailed)
    await wrapper.get(apply).trigger('click')
    await flushPromises()
    expect(applyProxyBalance.mock.calls[1]).toEqual(applyProxyBalance.mock.calls[0])
    expect(wrapper.emitted('applied')).toEqual([[2]])
  })

  it('requires another preview after a conflict and gives it a new key', async () => {
    applyProxyBalance.mockRejectedValueOnce({ status: 409, reason: 'PROXY_BALANCE_STALE' })
    const wrapper = await render()
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    await wrapper.get(apply).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.stale)
    expect(wrapper.find(apply).exists()).toBe(false)
    previewProxyBalance.mockResolvedValueOnce({ ...plan, plan_token: 'plan-B' })
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    await wrapper.get(apply).trigger('click')
    await flushPromises()
    expect(applyProxyBalance.mock.calls[1][1]).toBe('plan-B')
    expect(applyProxyBalance.mock.calls[1][2]).not.toBe(applyProxyBalance.mock.calls[0][2])
  })

  it('retains the confirmed plan and idempotency key until the changed count is confirmed', async () => {
    const wrapper = await render()
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    for (const response of [undefined, {}, { changed: 1 }, { changed: '2' }]) {
      applyProxyBalance.mockResolvedValueOnce(response)
      await wrapper.get(apply).trigger('click')
      await flushPromises()
      expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.applyFailed)
      expect(wrapper.emitted('applied')).toBeUndefined()
    }
    await wrapper.get(apply).trigger('click')
    await flushPromises()
    expect(new Set(applyProxyBalance.mock.calls.map(call => call[2])).size).toBe(1)
    expect(wrapper.emitted('applied')).toEqual([[2]])
  })

  it('does not confirm incomplete, invalid or unexpectedly destructive unbound previews', async () => {
    const wrapper = await render()
    for (const fields of [
      { skipped_bound: 0 }, { changed: -1 }, { overridden_egress: undefined },
      { overridden_egress: 1 }, { cleared_fallbacks: 1 },
      { loads: [{ ...plan.loads[0], before: -1 }, plan.loads[1]] }
    ]) {
      previewProxyBalance.mockResolvedValueOnce({ ...plan, ...fields })
      await wrapper.get(preview).trigger('click')
      await flushPromises()
      expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.previewFailed)
      expect(wrapper.find(apply).exists()).toBe(false)
    }
    expect(applyProxyBalance).not.toHaveBeenCalled()
  })

  it('requires refresh after proxy loss and never silently adds newly available proxies', async () => {
    previewProxyBalance.mockRejectedValueOnce({ reason: 'PROXY_BALANCE_PROXY_UNAVAILABLE' })
    const wrapper = await render()
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.unavailable)
    getAll.mockResolvedValueOnce([proxy(1), proxy(2)])
    await wrapper.get(reload).trigger('click')
    await flushPromises()
    expect(wrapper.findAll<HTMLInputElement>(checkboxes).map(row => row.element.checked)).toEqual([true, false])
  })

  it('fails closed on settings errors, enforced global mode, and an empty pool', async () => {
    getAutoAssignmentSettings.mockRejectedValueOnce(new Error('private-error')).mockResolvedValueOnce({}).mockResolvedValueOnce({ enabled: true })
    const wrapper = await render()
    expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.loadFailed)
    await wrapper.get(reload).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.loadFailed)
    await wrapper.get(reload).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.forced)
    expect(wrapper.find(preview).exists()).toBe(false)
    getAll.mockResolvedValueOnce([])
    await wrapper.get(reload).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.empty)
    expect(wrapper.find(preview).exists()).toBe(false)
  })

  it('rejects duplicate or unrelated load rows, and cancels outstanding previews when dismissed', async () => {
    previewProxyBalance.mockResolvedValueOnce({ ...plan, loads: [plan.loads[0], plan.loads[0]] })
    const wrapper = await render()
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe(zhBalance.previewFailed)
    expect(wrapper.find(apply).exists()).toBe(false)
    previewProxyBalance.mockImplementationOnce(() => new Promise(() => {}))
    await wrapper.get(preview).trigger('click')
    wrapper.unmount()
    expect(previewProxyBalance.mock.calls[1][1].aborted).toBe(true)
  })

  it.each([
    [{ status: 409, reason: 'PROXY_BALANCE_FORCED' }, enBalance.forced],
    [{ status: 401, message: 'private-error' }, enBalance.forbidden],
    [{ status: 403, message: 'private-error' }, enBalance.forbidden]
  ])('blocks changes if access or global policy changes after preview: %o', async (error, message) => {
    applyProxyBalance.mockRejectedValueOnce(error)
    const wrapper = await render([10, 9, 8, 7, 6], 'en')
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    await wrapper.get(apply).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe(message)
    expect(wrapper.find(apply).exists()).toBe(false)
    expect(wrapper.emitted('applied')).toBeUndefined()
  })

  it('prevents applying an empty plan or an oversized scope, and bounds the number of rows', async () => {
    const wrapper = await render()
    previewProxyBalance.mockResolvedValueOnce({ ...plan, changed: 0, skipped_bound: 3 })
    await wrapper.get(preview).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain(zhBalance.noChanges)
    expect(wrapper.get(apply).attributes('disabled')).toBeDefined()
    await wrapper.setProps({ accountIds: Array.from({ length: 20001 }, (_, i) => i + 1) })
    expect(wrapper.find(preview).exists()).toBe(false)
    expect(wrapper.get('[role="alert"]').text()).toContain('20000')
    getAll.mockResolvedValueOnce(Array.from({ length: 2001 }, (_, i) => proxy(i + 1)))
    const large = await render()
    expect(large.findAll(checkboxes)).toHaveLength(50)
    expect(large.get(preview).attributes('disabled')).toBeDefined()
    expect(large.get('[role="alert"]').text()).toContain('2000')
    await large.get(checkboxes).setValue(false)
    expect(large.get(preview).attributes('disabled')).toBeUndefined()
  })
})
