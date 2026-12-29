import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/core/stores/appStore'
import { userGroupsAPI } from '@/features/groups-user/data/datasources/groupsUserDatasource'
import type { Group } from '@/types'

export function useKeyGroupCatalog() {
  const { t } = useI18n()
  const appStore = useAppStore()
  const groups = ref<Group[]>([])
  const userGroupRates = ref<Record<number, number>>({})

  // 目录和倍率独立刷新。每个接口仅接受最新一次返回，失败时保留上次有效值并提示重试。
  function latestLoader<T>(fetchData: () => Promise<T>, apply: (data: T) => void, message: string) {
    const failed = ref(false)
    let generation = 0
    const load = async () => {
      const current = ++generation
      failed.value = false
      try {
        const data = await fetchData()
        if (current === generation) apply(data)
      } catch {
        if (current !== generation) return
        failed.value = true
        appStore.showError(t(message))
      }
    }
    return { failed, load }
  }

  const catalog = latestLoader(
    () => userGroupsAPI.getAvailable(),
    data => {
      if (!Array.isArray(data)) throw new TypeError('Invalid group list')
      groups.value = data
    },
    'keys.failedToLoadGroups'
  )
  const rates = latestLoader(
    () => userGroupsAPI.getUserGroupRates(),
    data => { userGroupRates.value = data ?? {} },
    'keys.failedToLoadGroupRates'
  )

  return {
    groups, userGroupRates,
    groupsLoadError: catalog.failed, ratesLoadError: rates.failed,
    loadGroups: catalog.load, loadUserGroupRates: rates.load
  }
}
