import { computed, ref, type Ref } from 'vue'
import type { ApiKey } from '@/types'

export type SelectedKey = Pick<ApiKey, 'id' | 'name' | 'group_version'>

export function useKeySelection(rows: Ref<ApiKey[]>, isManaged: (key: ApiKey) => boolean) {
  const selectedKeysForBulkEdit = ref<SelectedKey[]>([])
  const selectedKeyIds = computed(() => selectedKeysForBulkEdit.value.map(key => key.id))

  const updateSelectedKeyIds = (keys: Array<string | number>) => {
    // 已勾选的密钥保留当时的版本，翻页或后台刷新不得替换批量编辑的依据。
    const previous = new Map(selectedKeysForBulkEdit.value.map(key => [key.id, key]))
    const current = new Map(rows.value.map(key => [key.id, key]))
    const next: SelectedKey[] = []
    for (const id of new Set(keys.map(Number))) {
      const row = current.get(id)
      if (!Number.isInteger(id) || id <= 0 || (row && isManaged(row))) continue
      const selected = previous.get(id)
      if (selected) next.push(selected)
      else if (row) next.push({ id, name: row.name, group_version: row.group_version })
    }
    selectedKeysForBulkEdit.value = next
  }

  const deselectKeys = (ids: number[]) => {
    const remove = new Set(ids)
    selectedKeysForBulkEdit.value = selectedKeysForBulkEdit.value.filter(key => !remove.has(key.id))
  }

  return { selectedKeysForBulkEdit, selectedKeyIds, updateSelectedKeyIds, deselectKeys }
}
