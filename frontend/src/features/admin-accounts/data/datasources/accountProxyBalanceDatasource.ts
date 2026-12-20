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
  targets: Array<{ id: number; name: string; protocol: string; host: string; port: number }>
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
    {
      headers: { 'Idempotency-Key': idempotencyKey },
      // 后端事务最多 2 分钟，另有 30 秒幂等结果持久化窗口。
      timeout: 155_000
    }
  )
  return data
}
