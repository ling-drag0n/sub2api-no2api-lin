import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import AccountActionMenu from '../presentation/widgets/AccountActionMenu.vue'
import type { Account } from '@/types'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key })
}))

const account = {
  id: 1,
  platform: 'openai',
  type: 'oauth',
  status: 'active',
  rate_limit_reset_at: '2099-01-01T00:00:00Z'
} as Account

let menuHeight: number
let resizeMenu: ResizeObserverCallback

const getMenu = () => document.body.querySelector<HTMLElement>('.action-menu-content')!
const getTop = () => Number.parseFloat(getMenu().style.top)
const getLeft = () => Number.parseFloat(getMenu().style.left)

function setViewport(width: number, height: number) {
  vi.stubGlobal('innerWidth', width)
  vi.stubGlobal('innerHeight', height)
  window.dispatchEvent(new Event('resize'))
}

async function mountMenu(anchorRect = new DOMRect(950, 720, 32, 24)) {
  const wrapper = mount(AccountActionMenu, {
    props: { show: true, account, anchorRect },
    global: { stubs: { Icon: true } }
  })
  await flushPromises()
  return wrapper
}

enableAutoUnmount(afterEach)

describe('AccountActionMenu viewport positioning', () => {
  beforeEach(() => {
    menuHeight = 305
    setViewport(1024, 768)
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      if (!this.classList.contains('action-menu-content')) return new DOMRect()
      return new DOMRect(0, 0, Math.min(208, window.innerWidth - 16), Math.min(menuHeight, window.innerHeight - 16))
    })
    vi.stubGlobal('ResizeObserver', class {
      constructor(callback: ResizeObserverCallback) { resizeMenu = callback }
      observe = vi.fn()
      disconnect = vi.fn()
      unobserve = vi.fn()
    })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('measures a long OAuth menu and opens above the last row', async () => {
    await mountMenu()

    expect(getTop()).toBe(720 - 305 - 4)
    expect(getLeft()).toBe(982 - 208)
    expect(getTop() + menuHeight).toBeLessThanOrEqual(window.innerHeight - 8)
    expect(getMenu().textContent).toContain('admin.accounts.recoverState')
  })

  it('removes the recovery action when the last active cooldown expires while open', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
    const wrapper = await mountMenu()
    const until = (seconds: number) => new Date(Date.now() + seconds * 1000).toISOString()
    await wrapper.setProps({ account: {
      ...account, rate_limit_reset_at: null, temp_unschedulable_until: until(1),
      extra: { model_rate_limits: { model: { rate_limited_at: until(0), rate_limit_reset_at: until(2) } } }
    } })
    await vi.advanceTimersByTimeAsync(1000)
    expect(getMenu().textContent).toContain('admin.accounts.recoverState')
    await vi.advanceTimersByTimeAsync(1000)
    expect(getMenu().textContent).not.toContain('admin.accounts.recoverState')
  })

  it('不为已忽略的模型限流显示恢复操作', async () => {
    const wrapper = await mountMenu()
    await wrapper.setProps({ account: {
      ...account, rate_limit_reset_at: null, ignored_model_rate_limits: ['gpt-5.4'],
      extra: { model_rate_limits: { 'gpt-5.4': {
        rate_limited_at: '2026-01-01T00:00:00Z', rate_limit_reset_at: '2099-01-01T00:00:00Z',
      } } },
    } })
    expect(getMenu().textContent).not.toContain('admin.accounts.recoverState')
  })

  it('opens below the trigger when the complete menu fits', async () => {
    await mountMenu(new DOMRect(500, 100, 32, 24))

    expect(getTop()).toBe(128)
    expect(getLeft()).toBe(324)
  })

  it('centers a mobile menu on its trigger and flips above the last row', async () => {
    setViewport(390, 600)
    await mountMenu(new DOMRect(179, 550, 32, 24))

    expect(getTop()).toBe(241)
    expect(getLeft()).toBe(91)
  })

  it.each([0, 370])('keeps mobile menus within the horizontal margins at x=%i', async (x) => {
    setViewport(390, 600)
    await mountMenu(new DOMRect(x, 100, 24, 24))

    expect(getLeft()).toBeGreaterThanOrEqual(8)
    expect(getLeft() + 208).toBeLessThanOrEqual(382)
  })

  it('constrains an oversized menu and preserves the recover-state action', async () => {
    setViewport(180, 220)
    const wrapper = await mountMenu(new DOMRect(150, 180, 24, 24))

    expect(getTop()).toBe(8)
    expect(getLeft()).toBe(8)
    expect(getMenu().style.maxHeight).toBe('204px')
    expect(getMenu().style.maxWidth).toBe('164px')
    expect(getMenu().classList.contains('overflow-y-auto')).toBe(true)
    expect(getMenu().classList.contains('overscroll-contain')).toBe(true)

    const recover = Array.from(getMenu().querySelectorAll('button'))
      .find(button => button.textContent?.includes('admin.accounts.recoverState'))!
    recover.click()
    expect(wrapper.emitted('recover-state')).toEqual([[account]])
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it('repositions when menu content grows', async () => {
    await mountMenu()
    menuHeight = 420
    resizeMenu([], {} as ResizeObserver)
    await flushPromises()

    expect(getTop()).toBe(296)
  })

  it('repositions and updates size limits after a viewport resize', async () => {
    await mountMenu()
    setViewport(320, 240)
    await flushPromises()

    expect(getTop()).toBe(8)
    expect(getLeft()).toBe(104)
    expect(getMenu().style.maxHeight).toBe('224px')
    expect(getMenu().style.maxWidth).toBe('304px')
  })

  it('remeasures after reopening on another row', async () => {
    const wrapper = await mountMenu()
    await wrapper.setProps({ show: false })
    expect(getMenu()).toBeNull()
    await wrapper.setProps({ show: true, anchorRect: new DOMRect(400, 100, 32, 24) })
    await flushPromises()

    expect(getTop()).toBe(128)
    expect(getLeft()).toBe(224)
  })

  it('still closes on Escape and backdrop clicks', async () => {
    const wrapper = await mountMenu()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    const backdrop = getMenu().previousElementSibling as HTMLElement
    backdrop.click()

    expect(wrapper.emitted('close')).toHaveLength(2)
  })
})
