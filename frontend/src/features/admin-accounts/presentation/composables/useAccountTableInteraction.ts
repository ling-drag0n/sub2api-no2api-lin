import { nextTick, ref, type Ref } from 'vue'
import { useSwipeSelect } from '@/common/composables/useSwipeSelect'
import type { useTableSelection } from '@/common/composables/useTableSelection'
import type DataTable from '@/common/widgets/data/DataTable.vue'
import type { Account } from '@/types'

export type AccountListChange = 'query' | 'page'

export function useAccountTableInteraction(
  accounts: Ref<Account[]>,
  selection: ReturnType<typeof useTableSelection<Account>>
) {
  const accountTableRef = ref<HTMLElement | null>(null)
  const dataTableRef = ref<InstanceType<typeof DataTable> | null>(null)
  const getScrollElement = () => dataTableRef.value?.tableWrapperEl ?? null

  useSwipeSelect(accountTableRef, selection, {
    getScrollElement,
    getSortedData: () => dataTableRef.value?.sortedData ?? accounts.value,
    getRowId: (row: Account) => row.id
  })

  function toggleSelectAllVisible(event: Event) {
    selection.toggleVisible((event.target as HTMLInputElement).checked)
  }

  async function resetListPosition(change: AccountListChange) {
    // 等虚拟行更新锚点后再定位。桌面仅重置表体纵向滚动，手机仅翻页时回到卡片区。
    await nextTick()
    const scroller = getScrollElement()
    if (scroller) {
      scroller.scrollTop = 0
    } else if (change === 'page') {
      const grid = accountTableRef.value
      grid?.focus({ preventScroll: true })
      grid?.scrollIntoView?.({ block: 'start', inline: 'nearest', behavior: 'instant' })
    }
  }

  return { accountTableRef, dataTableRef, toggleSelectAllVisible, resetListPosition }
}
