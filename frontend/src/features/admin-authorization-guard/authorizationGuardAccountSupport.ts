import {
  listAuthorizationGuardRegistrations,
  type AuthorizationGuardRegistration,
} from './data/datasources/authorizationGuardQueries'

export type AuthorizationGuardAccount = {
  id: number
  name: string
  platform?: string
  type?: string
  parent_account_id?: number | null
  credentials?: Record<string, unknown> | null
}

// 账号页也能重授权。复查结果可取代旧的自动任务，保留待确认的操作。
export function visibleGuardReason(registration?: AuthorizationGuardRegistration | null) {
  const reason = registration?.last_reason
  const job = registration?.last_job
  if (!job) return reason
  if (job.can_cancel) return
  if (job.status === 'action_required' && job.kind === 'automatic' && registration.last_checked_at &&
      Date.parse(registration.last_checked_at) > Date.parse(job.updated_at)) return reason
  if (reason !== 'no_issue' && ['succeeded', 'cancelled', 'superseded'].includes(job.status)) return reason
}

export function credentialString(account: AuthorizationGuardAccount, ...keys: string[]): string {
  const credentials = account.credentials
  if (!credentials) return ''
  for (const key of keys) {
    const value = credentials[key]
    if (typeof value === 'string' && value.trim()) return value.trim()
  }
  return ''
}

export function isAuthorizationGuardAccount(account: AuthorizationGuardAccount | null | undefined): boolean {
  if (!account || account.id <= 0 || account.parent_account_id != null) return false
  if (account.platform !== 'openai' || account.type !== 'oauth') return false
  const authMode = credentialString(account, 'auth_mode', 'openai_auth_mode').toLowerCase()
  // SIWC is a supported OpenAI OAuth profile. For an existing bound account,
  // the backend derives and locks the profile from the account credentials;
  // the external panel must not silently hide this reauthorization path.
  return !['personalaccesstoken', 'personal_access_token', 'agentidentity'].includes(authMode)
}

export async function listAuthorizationGuardAccounts(
  accountIDs: number[],
  signal?: AbortSignal,
): Promise<AuthorizationGuardRegistration[]> {
  const ids = [...new Set(accountIDs.filter(id => Number.isSafeInteger(id) && id > 0))]
  if (!ids.length) return []

  const registrations: AuthorizationGuardRegistration[] = []
  for (let offset = 0; offset < ids.length; offset += 100) {
    const chunk = ids.slice(offset, offset + 100)
    const result = await listAuthorizationGuardRegistrations(
      { page: 1, page_size: 100, account_ids: chunk.join(',') },
      signal,
    )
    registrations.push(...result.items)
  }
  return registrations
}
