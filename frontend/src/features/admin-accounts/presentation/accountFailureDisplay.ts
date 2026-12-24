import type { LocaleTranslate } from '@/core/i18n/enumLocale'
import type { Account } from '@/types'

// 原始窗口保留用于诊断；筛选、状态和恢复操作只认调度策略实际采用的窗口。
export function accountCooldownWindows(account: Account) {
  const limits = account.extra?.model_rate_limits
  const ignored = account.ignored_model_rate_limits
  let models = limits
  if (limits && ignored?.length) {
    models = { ...limits }
    for (const key of ignored) delete models[key]
  }
  return {
    rateLimit: account.rate_limit_ignored ? null : account.rate_limit_reset_at,
    temporary: account.temp_unschedulable_ignored ? null : account.temp_unschedulable_until,
    overload: account.overload_until,
    models,
  }
}

/** 额度暂停只表示动态调度策略命中的窗口，其它状态始终优先展示。 */
export function accountQuotaPauseIsActive(account: Account, now = Date.now()): boolean {
  const pause = account.quota_pause
  if (account.status !== 'active' || !account.schedulable || !pause?.windows?.length) return false
  const windows = accountCooldownWindows(account)
  const active = (until: string | null) => !!until && Date.parse(until) > now
  if (active(windows.rateLimit) || active(windows.temporary) || active(windows.overload)) return false
  if (pause.until) {
    const until = Date.parse(pause.until)
    if (!Number.isNaN(until) && until <= now) return false
  }
  return true
}

// 账号状态只显示已知错误分类，不回显上游正文。
export function accountFailureDisplay(t: LocaleTranslate, error: string | null) {
  const text = (error ?? '').trimStart()
  const code = /^(?:(?:Authentication failed|Chat Completions authentication failed|Token revoked|Unauthorized|Workspace deactivated|Payment required)\s*\((?:HTTP\s+)?|(?:[A-Za-z][A-Za-z ]* )?API(?: \(\/v1\/chat\/completions\))? returned\s+|HTTP(?: status)?(?:\s*:\s*|\s+)|OAuth\s+)([45]\d{2})\b/i.exec(text)?.[1]
  return { code, reason: failureReason(t, code, text) }
}

// 临时状态保存的是 TempUnschedulableState，旧的 OAuth 冷却只保存了文字前缀。
export function cooldownStatusCode(reason: string | null): string | undefined {
  if (!reason) return
  if (!reason.trimStart().startsWith('{')) return /^\s*OAuth ([45]\d{2})\b/i.exec(reason)?.[1]
  try {
    const code = JSON.parse(reason).status_code
    if (Number.isInteger(code) && code >= 400 && code < 600) return String(code)
  } catch {
    // 旧的非结构化正文仍可在原详情弹窗查看，不作为状态码来源。
  }
}

function failureReason(t: LocaleTranslate, code: string | undefined, text: string): string {
  if (/insufficient_scope|missing_scope/i.test(text)) return t('admin.accounts.status.insufficientScope')
  if (/model_not_supported|unsupported_model|model.*not supported|unsupported model/i.test(text)) {
    return t('admin.accounts.status.unsupportedModel')
  }
  switch (code) {
    case '400': return t('admin.accounts.status.badRequest')
    case '401':
      if (/ip_not_authorized|validate_whitelist_failed/i.test(text)) return t('admin.accounts.status.ipDenied')
      if (/token revoked|token_revoked|token_invalidated/i.test(text)) return t('admin.accounts.status.tokenRevoked')
      if (/refresh_token missing|no refresh_token/i.test(text)) return t('admin.accounts.needsReauth')
      if (/token_expired/i.test(text)) return t('admin.accounts.status.tokenExpired')
      if (/invalid_api_key/i.test(text)) return t('admin.accounts.status.invalidApiKey')
      return t('admin.accounts.status.authFailed')
    case '402':
      return /deactivated_workspace|workspace deactivated/i.test(text)
        ? t('admin.accounts.status.workspaceDeactivated') : t('admin.accounts.status.paymentRequired')
    case '403': return t('admin.accounts.status.accessDenied')
    case '429':
      return /usage_limit_reached/i.test(text)
        ? t('admin.accounts.status.quotaExhausted') : t('admin.accounts.status.rateLimited')
    case '529': return t('admin.accounts.status.overloaded')
  }
  if (code === '408' || code === '504' || /\b(timeout|timed out|deadline exceeded)\b/i.test(text)) {
    return t('admin.accounts.status.requestTimeout')
  }
  if (code?.startsWith('5')) return t('admin.accounts.status.upstreamError')
  return ''
}
