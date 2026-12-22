import { ref, watch } from 'vue'

// 只有手机大列表按文档虚拟滚动。观察上方控件的换行，不随滚动或卡片测高反复读取布局。
export function useAccountTableViewport(getMobileGrid: () => HTMLElement | null) {
  const controls = ref<HTMLElement | null>(null)
  const scrollMargin = ref(0)
  watch(getMobileGrid, (grid, _, onCleanup) => {
    if (!grid || !controls.value) return
    const measure = () => { scrollMargin.value = grid.getBoundingClientRect().top + window.scrollY }
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    observer.observe(controls.value)
    onCleanup(() => observer.disconnect())
  }, { flush: 'post' })
  return { controls, scrollMargin }
}
