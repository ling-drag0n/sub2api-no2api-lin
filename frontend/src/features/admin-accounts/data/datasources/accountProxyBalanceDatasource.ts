import { apiClient } from '@/core/networks/client'

export interface ProxyBalanceInput {
  account_ids: number[]
  proxy_ids: number[]
  mode: 'unbound' | 'rebalance'
}

export interface ProxyBalancePreview {
  plan_token: string
  changed: number
  unchanged: number
  skipped_bound: number
  skipped_shadows: number
  cleared_fallbacks: number
  overridden_egress: number
  loads: Array<{ proxy_id: number; before: number; after: number }>
}

const endpoint = '/admin/accounts/proxy-balance'

export async function previewProxyBalance(
  input: ProxyBalanceInput,
  signal?: AbortSignal
): Promise<ProxyBalancePreview> {
  const { data } = await apiClient.post<ProxyBalancePreview>(`${endpoint}/preview`, input, { signal })
  return data
}

export async function applyProxyBalance(
  input: ProxyBalanceInput,
  token: string,
  idempotencyKey: string
): Promise<{ changed: number }> {
  const { data } = await apiClient.post<{ changed: number }>(
    `${endpoint}/apply`,
    { ...input, plan_token: token },
    { headers: { 'Idempotency-Key': idempotencyKey } }
  )
  return data
}
