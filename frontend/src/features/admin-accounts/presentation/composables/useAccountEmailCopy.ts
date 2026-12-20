import { getCurrentScope, onScopeDispose, ref, watch } from 'vue'
import { useClipboard } from '@/common/composables/useClipboard'
import { getAccountEmails } from '@/features/admin-accounts/data/datasources/accountEmailsDatasource'
import type { UseAccountsBulkActionsOptions } from './useAccountsBulkActions'

type EmailCopyOptions = Pick<UseAccountsBulkActionsOptions, 'selIds' | 'showWarning' | 'showError' | 't'>

// 后端已解析邮箱，这里再限制为单个地址，避免多行或显示名混入剪贴板。
const SINGLE_EMAIL = /^[^\s@.,;<>]+(?:\.[^\s@.,;<>]+)*@[^\s@.,;<>]+(?:\.[^\s@.,;<>]+)+$/u

export function useAccountEmailCopy(options: EmailCopyOptions) {
  const { copyToClipboard } = useClipboard()
  const { t, selIds, showWarning, showError } = options
  const copyingEmails = ref(false)
  let active = true
  let pending: AbortController | undefined
  if (getCurrentScope()) onScopeDispose(() => {
    active = false
    pending?.abort()
  })

  async function handleCopyEmails() {
    if (!active || copyingEmails.value || !selIds.value.length) return
    const ids = [...new Set(selIds.value)]
    const controller = new AbortController()
    pending = controller
    copyingEmails.value = true
    // 同步失效，避免快速取消后重新勾选时旧请求覆盖剪贴板。
    const stop = watch(() => [...selIds.value], () => controller.abort(), { flush: 'sync', once: true })
    try {
      const byId = await getAccountEmails(ids, controller.signal)
      stop()
      controller.signal.throwIfAborted()
      const emails = new Map<string, string>()
      let skipped = 0
      for (const id of ids) {
        const email = byId.get(id)
        if (!email || email.length > 254 || !SINGLE_EMAIL.test(email)) {
          skipped++
          continue
        }
        const key = email.toLowerCase()
        if (!emails.has(key)) emails.set(key, email)
      }
      if (!emails.size) {
        showWarning(t('admin.accounts.bulkActions.copyEmailsEmpty'))
        return
      }
      await copyToClipboard([...emails.values()].join('\n'), t('admin.accounts.bulkActions.copyEmailsSuccess', {
        count: emails.size,
        skipped,
        duplicates: ids.length - skipped - emails.size
      }))
    } catch {
      if (!active) return
      if (controller.signal.aborted) showWarning(t('admin.accounts.bulkActions.copyEmailsChanged'))
      else showError(t('admin.accounts.bulkActions.copyEmailsFailed'))
    } finally {
      stop()
      pending = undefined
      copyingEmails.value = false
    }
  }

  return { copyingEmails, handleCopyEmails }
}
