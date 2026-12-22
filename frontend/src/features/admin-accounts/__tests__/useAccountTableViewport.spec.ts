import { effectScope, nextTick, shallowRef } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { useAccountTableViewport } from '../presentation/composables/useAccountTableViewport'

describe('useAccountTableViewport', () => {
  it('still reads the initial offset if ResizeObserver is unavailable', async () => {
    vi.stubGlobal('ResizeObserver', undefined)
    const scope = effectScope()
    try {
      const grid = shallowRef<HTMLElement | null>(null)
      const viewport = scope.run(() => useAccountTableViewport(() => grid.value))!
      viewport.controls.value = document.createElement('div')
      grid.value = document.createElement('div')
      grid.value.getBoundingClientRect = () => new DOMRect(0, 240, 390, 6000)
      await nextTick()
      expect(viewport.scrollMargin.value).toBe(240 + window.scrollY)
    } finally {
      scope.stop()
      vi.unstubAllGlobals()
    }
  })

  it('measures the document offset only when the mobile controls reflow', async () => {
    const scope = effectScope()
    const controls = document.createElement('div')
    const grid = document.createElement('div')
    const mobileGrid = shallowRef<HTMLElement | null>(null)
    const top = vi.spyOn(grid, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 200, 390, 6000))
    const scrollY = vi.spyOn(window, 'scrollY', 'get').mockReturnValue(100)
    const observe = vi.fn()
    const disconnect = vi.fn()
    let measure: () => void
    vi.stubGlobal('ResizeObserver', class {
      constructor(callback: () => void) { measure = callback }
      observe = observe
      disconnect = disconnect
    })

    try {
      const viewport = scope.run(() => useAccountTableViewport(() => mobileGrid.value))!
      viewport.controls.value = controls
      await nextTick()
      expect(observe).not.toHaveBeenCalled()

      mobileGrid.value = grid
      await nextTick()
      expect(observe.mock.calls[0][0]).toBe(controls)
      expect(viewport.scrollMargin.value).toBe(300)
      scrollY.mockReturnValue(700)
      window.dispatchEvent(new Event('scroll'))
      expect(top).toHaveBeenCalledTimes(1)

      top.mockReturnValue(new DOMRect(0, -350, 390, 6000))
      measure!()
      expect(viewport.scrollMargin.value).toBe(350)
      mobileGrid.value = null
      await nextTick()
      expect(disconnect).toHaveBeenCalledOnce()
    } finally {
      scope.stop()
      vi.restoreAllMocks()
      vi.unstubAllGlobals()
    }
  })
})
