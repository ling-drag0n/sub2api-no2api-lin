import { apiClient } from '@/core/networks/client'
import type { PaginatedResponse } from '@/types'

export const AUTHORIZATION_GUARD_BASE = '/admin/accounts/authorization-guard'

export type AuthorizationGuardJobStatus =
  | 'queued'
  | 'running'
  | 'retry_wait'
  | 'succeeded'
  | 'action_required'
  | 'cancelled'
  | 'superseded'

export type AuthorizationGuardJobStage =
  | 'authorize'
  | 'sync'
  | 'done'

export type AuthorizationProfile = 'codex' | 'siwc'

export type AuthorizationGuardLoginMode = 'password' | 'password_2fa' | 'email_otp'

export interface AuthorizationGuardJob {
  id: string
  registration_id: string
  account_id: number | null
  kind: string
  trigger: string
  status: AuthorizationGuardJobStatus
  stage: AuthorizationGuardJobStage
  reason?: string
  attempt: number
  next_run_at: string
  resumed: boolean
  can_cancel: boolean
  created_at: string
  updated_at: string
}

export interface AuthorizationGuardRegistration {
  id: string
  account_id: number | null
  email: string
  name: string
  enabled: boolean
  auto_recover: boolean
  revision: number
  expected_workspace_id?: string
  auth_mode?: AuthorizationGuardLoginMode
  inbox_url?: string
  last_checked_at?: string
  last_reason?: string
  last_job?: AuthorizationGuardJob | null
  created_at: string
  updated_at: string
}

export interface AuthorizationGuardAccountDraft {
  name: string
  notes?: string | null
  proxy_id?: number | null
  group_ids?: number[]
  concurrency?: number
  priority?: number
  rate_multiplier?: number
  expires_at?: number | null
  auto_pause_on_expired?: boolean
  skip_mixed_channel_check?: boolean
}

export interface AuthorizationGuardImportEntry {
  email: string
  password: string
  totp_secret: string
  auth_mode?: AuthorizationGuardLoginMode
  inbox_url?: string
  name?: string
  account_id?: number | null
  expected_workspace_id?: string
  /** OAuth authorization path used after the external login completes. */
  oauth_profile?: AuthorizationProfile
}

export interface AuthorizationGuardImportRequest {
  client_request_id: string
  entries: AuthorizationGuardImportEntry[]
  options: AuthorizationGuardAccountDraft
}

export interface AuthorizationGuardImportResult {
  index: number
  registration?: AuthorizationGuardRegistration
  job?: AuthorizationGuardJob
  reason?: string
}

export interface AuthorizationGuardSettings {
  version: number
  enabled: boolean
  endpoint_url: string
  allow_private: boolean
  auto_recover: boolean
  inspection_enabled: boolean
  interval_minutes: number
  concurrency: number
  max_attempts: number
  has_key: boolean
  encryption_ready: boolean
}

export interface AuthorizationGuardSettingsUpdate extends AuthorizationGuardSettings {
  key?: string
  clear_key?: boolean
}

export async function listAuthorizationGuardRegistrations(
  params: {
    page: number
    page_size: number
    account_ids?: string
    search?: string
    job_status?: string
    binding?: string
    recovery?: string
    sort_by?: string
    sort_order?: string
  },
  signal?: AbortSignal,
): Promise<PaginatedResponse<AuthorizationGuardRegistration>> {
  const { data } = await apiClient.get<PaginatedResponse<AuthorizationGuardRegistration>>(
    `${AUTHORIZATION_GUARD_BASE}/registrations`,
    { params, signal },
  )
  return data
}

export async function importAuthorizationGuard(
  request: AuthorizationGuardImportRequest,
  signal?: AbortSignal,
): Promise<{ items: AuthorizationGuardImportResult[] }> {
  const { data } = await apiClient.post<{ items: AuthorizationGuardImportResult[] }>(
    `${AUTHORIZATION_GUARD_BASE}/imports`,
    request,
    { signal },
  )
  return data
}

export async function updateAuthorizationGuardRegistration(
  id: string,
  request: {
    revision: number
    enabled?: boolean
    auto_recover?: boolean
    password?: string
    totp_secret?: string
    auth_mode?: AuthorizationGuardLoginMode
    inbox_url?: string
  },
): Promise<AuthorizationGuardRegistration> {
  const { data } = await apiClient.put<AuthorizationGuardRegistration>(
    `${AUTHORIZATION_GUARD_BASE}/registrations/${encodeURIComponent(id)}`,
    request,
  )
  return data
}

export async function retryAuthorizationGuardRegistration(id: string): Promise<AuthorizationGuardJob> {
  const { data } = await apiClient.post<AuthorizationGuardJob>(
    `${AUTHORIZATION_GUARD_BASE}/registrations/${encodeURIComponent(id)}/retry`,
  )
  return data
}

export async function inspectAuthorizationGuardRegistration(id: string): Promise<{ accepted: boolean }> {
  const { data } = await apiClient.post<{ accepted: boolean }>(
    `${AUTHORIZATION_GUARD_BASE}/registrations/${encodeURIComponent(id)}/inspect`,
  )
  return data
}

export async function cancelAuthorizationGuardJob(id: string): Promise<AuthorizationGuardJob> {
  const { data } = await apiClient.post<AuthorizationGuardJob>(
    `${AUTHORIZATION_GUARD_BASE}/jobs/${encodeURIComponent(id)}/cancel`,
  )
  return data
}

export async function getAuthorizationGuardSettings(): Promise<AuthorizationGuardSettings> {
  const { data } = await apiClient.get<AuthorizationGuardSettings>(`${AUTHORIZATION_GUARD_BASE}/settings`)
  return data
}

export async function updateAuthorizationGuardSettings(
  request: AuthorizationGuardSettingsUpdate,
): Promise<AuthorizationGuardSettings> {
  const { data } = await apiClient.put<AuthorizationGuardSettings>(
    `${AUTHORIZATION_GUARD_BASE}/settings`,
    request,
  )
  return data
}
