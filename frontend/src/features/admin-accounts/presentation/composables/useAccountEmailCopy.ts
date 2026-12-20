import { getCurrentScope, onScopeDispose, ref, watch } from 'vue'
import { useClipboard } from '@/common/composables/useClipboard'
import { getAccountEmails } from '@/features/admin-accounts/data/datasources/accountEmailsDatasource'
import type { UseAccountsBulkActionsOptions } from './useAccountsBulkActions'

type EmailCopyOptions = Pick<UseAccountsBulkActionsOptions, 'selIds' | 'showWarning' | 'showError' | 't'>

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
    const ids = [...selIds.value]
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
        // 邮箱格式由后端校验，剪贴板只保留一行一个地址。
        if (!email || /[\r\n\u2028\u2029]/u.test(email)) {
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
