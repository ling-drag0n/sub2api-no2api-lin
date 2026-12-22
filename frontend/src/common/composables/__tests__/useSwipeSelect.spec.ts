import { ref } from 'vue'
import { mount } from '@vue/test-utils'
import { afterEach, describe, it, expect, vi } from 'vitest'

import { findRowIndexByDomPosition, useSwipeSelect } from '../useSwipeSelect'

/**
 * Build a fake scroll element whose `tbody tr[data-index]` rows expose stubbed
 * vertical rects, so we can exercise findRowIndexByDomPosition without a real DOM.
 * `index` is the value placed in the row's data-index attribute (its absolute
 * position in the sorted data), which need not equal the array position.
 */
function makeScrollEl(rows: Array<{ index: number; top: number; bottom: number }>): Element {
  const trs = rows.map((r) => ({
    getAttribute: (name: string) => (name === 'data-index' ? String(r.index) : null),
    getBoundingClientRect: () => ({
      top: r.top,
      bottom: r.bottom,
      left: 0,
      right: 0,
      width: 0,
      height: r.bottom - r.top,
      x: 0,
      y: r.top,
      toJSON: () => ({})
    })
  })) as unknown as HTMLElement[]

  return {
    querySelectorAll: (sel: string) =>
      (sel === 'tbody tr[data-index]' ? trs : []) as unknown as NodeListOf<Element>
  } as unknown as Element
}

describe('findRowIndexByDomPosition', () => {
  // Variable row heights on purpose — the third row is taller.
  const rows = [
    { index: 0, top: 100, bottom: 200 },
    { index: 1, top: 200, bottom: 300 },
    { index: 2, top: 300, bottom: 450 }
  ]
  const el = makeScrollEl(rows)

  it('returns -1 when no rows are rendered', () => {
    expect(findRowIndexByDomPosition(makeScrollEl([]), 250)).toBe(-1)
  })

  it('locates the row whose rect contains the Y coordinate', () => {
    expect(findRowIndexByDomPosition(el, 150)).toBe(0)
    expect(findRowIndexByDomPosition(el, 250)).toBe(1)
    expect(findRowIndexByDomPosition(el, 400)).toBe(2) // inside the tall row
  })

  it('clamps to the first/last row when Y is outside the rendered range', () => {
    expect(findRowIndexByDomPosition(el, 50)).toBe(0) // above the first row
    expect(findRowIndexByDomPosition(el, 999)).toBe(2) // below the last row
  })

  it('picks the closer row when Y falls in a gap between rows', () => {
    const gapped = makeScrollEl([
      { index: 0, top: 100, bottom: 180 },
      { index: 1, top: 220, bottom: 300 }
    ])
    expect(findRowIndexByDomPosition(gapped, 190)).toBe(0) // 10px from row0.bottom vs 30px from row1.top
    expect(findRowIndexByDomPosition(gapped, 215)).toBe(1) // 35px from row0.bottom vs 5px from row1.top
  })

  it('returns the data-index attribute value, not the array position', () => {
    const remapped = makeScrollEl([
      { index: 5, top: 100, bottom: 200 },
      { index: 9, top: 200, bottom: 300 }
    ])
    expect(findRowIndexByDomPosition(remapped, 150)).toBe(5)
    expect(findRowIndexByDomPosition(remapped, 250)).toBe(9)
  })
})

describe('useSwipeSelect', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('uses absolute virtual indices and scrolls only the table when dragging near its edge', () => {
    const frames: FrameRequestCallback[] = []
    vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => frames.push(callback))
    vi.stubGlobal('cancelAnimationFrame', vi.fn())
    vi.spyOn(document.documentElement, 'clientWidth', 'get').mockReturnValue(1200)
    vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800)

    const selected = new Set<number>()
    const rows = Array.from({ length: 200 }, (_, index) => ({ id: index + 1 }))
    const wrapper = mount({
      setup() {
        const root = ref<HTMLElement | null>(null)
        const scroller = ref<HTMLElement | null>(null)
        useSwipeSelect(root, {
          isSelected: id => selected.has(id),
          select: id => selected.add(id),
          deselect: id => selected.delete(id)
        }, {
          getScrollElement: () => scroller.value,
          getSortedData: () => rows,
          getRowId: row => row.id
        })
        return { root, scroller }
      },
      template: `
        <div ref="root"><div ref="scroller" class="table-wrapper"><table><tbody>
          <tr data-index="80" data-row-id="81"><td>one</td></tr>
          <tr data-index="81" data-row-id="82"><td>two</td></tr>
        </tbody></table></div></div>
      `
    }, { attachTo: document.body })
    try {
      const scroller = wrapper.get<HTMLElement>('.table-wrapper').element
      vi.spyOn(scroller, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 100, 300, 200))
      wrapper.findAll('tr').forEach(({ element }, i) => {
        vi.spyOn(element, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 100 + i * 100, 300, 100))
      })
      wrapper.element.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, clientX: 10, clientY: 150 }))
      document.dispatchEvent(new MouseEvent('mousemove', { clientX: 10, clientY: 295 }))
      frames[0](0)
      expect([...selected]).toEqual([81, 82])
      expect(scroller.scrollTop).toBeGreaterThan(0)
      expect(wrapper.element.scrollTop).toBe(0)
      document.dispatchEvent(new MouseEvent('mouseup'))
    } finally {
      wrapper.unmount()
    }
  })
})
