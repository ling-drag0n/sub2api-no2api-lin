import { computed } from 'vue'
import { createSharedComposable, useTimestamp } from '@vueuse/core'
import type { Account } from '@/types'
import { accountCooldownWindows } from '../accountFailureDisplay'

// 列表、菜单和详情共用一个时钟，最后一个使用者卸载时自动释放。
export const useAccountStatusNow = createSharedComposable(() => useTimestamp({ interval: 1000 }))

export function useAccountRecoverableState(getAccount: () => Account | null) {
  const now = useAccountStatusNow()
  const active = (until: string | null) => !!until && Date.parse(until) > now.value
  return computed(() => {
    const account = getAccount()
    if (account?.status !== 'active') return account?.status === 'error'
    const windows = accountCooldownWindows(account)
    return active(windows.rateLimit) || active(windows.overload) || active(windows.temporary) ||
      Object.values(windows.models ?? {}).some(limit => active(limit.rate_limit_reset_at))
  })
}
