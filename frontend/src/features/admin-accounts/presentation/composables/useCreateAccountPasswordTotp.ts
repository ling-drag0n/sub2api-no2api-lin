import { computed, reactive, watch, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/core/stores/appStore'
import {
  createAuthorizationGuardImportRequest,
  importAuthorizationGuard,
  parseAuthorizationGuardImportText,
  type AuthorizationGuardImportRequest,
} from '@/features/admin-authorization-guard/authorizationGuardImport'
import type { AccountPlatform } from '@/types'

interface PasswordTotpForm {
  platform: AccountPlatform
  name: string
  notes: string
  proxy_id: number | null
  group_ids: number[]
  concurrency: number
  priority: number
  rate_multiplier: number
  expires_at: number | null
}

interface Options {
  accountCategory: Ref<string>
  isShown: () => boolean
  form: PasswordTotpForm
  autoPauseOnExpired: Ref<boolean>
  submitting: Ref<boolean>
  onSuccess: () => void
}

export function useCreateAccountPasswordTotp(options: Options) {
  const { t } = useI18n()
  const appStore = useAppStore()
  const fields = reactive({ email: '', password: '', totpSecret: '', workspace: '' })
  let pendingRequest: AuthorizationGuardImportRequest | undefined

  const isPasswordTotpMode = computed(() =>
    options.form.platform === 'openai' && options.accountCategory.value === 'password_totp',
  )

  function clear() {
    fields.email = ''
    fields.password = ''
    fields.totpSecret = ''
    fields.workspace = ''
    pendingRequest = undefined
  }

  watch(options.accountCategory, category => {
    if (category !== 'password_totp') clear()
  })
  watch(options.isShown, shown => {
    if (!shown) clear()
  })

  async function submit(): Promise<void> {
    if (options.submitting.value) return
    const normalizedEmail = fields.email.trim().toLowerCase()
    const parsed = parseAuthorizationGuardImportText(
      `${normalizedEmail}\t${fields.password}\t${fields.totpSecret}`,
    )
    if (parsed.errors.length || parsed.entries.length !== 1) {
      appStore.showError(t('admin.authorizationGuard.invalidCredentials'))
      return
    }

    options.submitting.value = true
    try {
      const payload = {
        entries: [{
          email: normalizedEmail,
          password: fields.password,
          totp_secret: parsed.entries[0].totp_secret,
          name: options.form.name.trim() || normalizedEmail,
          expected_workspace_id: fields.workspace.trim() || undefined,
        }],
        options: {
          name: options.form.name.trim() || normalizedEmail,
          notes: options.form.notes || undefined,
          proxy_id: options.form.proxy_id,
          group_ids: [...options.form.group_ids],
          concurrency: options.form.concurrency,
          priority: options.form.priority,
          rate_multiplier: options.form.rate_multiplier,
          expires_at: options.form.expires_at,
          auto_pause_on_expired: options.autoPauseOnExpired.value,
        },
      }
      const request = pendingRequest &&
        JSON.stringify({ entries: pendingRequest.entries, options: pendingRequest.options }) === JSON.stringify(payload)
        ? pendingRequest
        : createAuthorizationGuardImportRequest(payload.entries, payload.options)
      pendingRequest = request
      const result = await importAuthorizationGuard(request)
      const item = result.items[0]
      if (!item?.registration || !item.job) {
        const key = `admin.authorizationGuard.reasonCodes.${item?.reason || 'authorization_failed'}`
        appStore.showError(t(key) === key ? t('admin.authorizationGuard.importFailed') : t(key))
        return
      }
      appStore.showSuccess(t('admin.authorizationGuard.importSubmitted'))
      options.onSuccess()
    } catch (error: any) {
      appStore.showError(error?.response?.data?.message || error?.response?.data?.detail || t('admin.authorizationGuard.importFailed'))
    } finally {
      options.submitting.value = false
    }
  }

  return { fields, isPasswordTotpMode, clear, submit }
}
