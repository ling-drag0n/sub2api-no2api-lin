import { apiClient } from '@/core/networks/client'
import type { Account, AccountUsageInfo } from '@/types'

export interface OpenAIQuotaSnapshotRow extends Pick<AccountUsageInfo, 'five_hour' | 'seven_day'> {
  id: number
  extra: Record<string, unknown>
  quota_pause?: Account['quota_pause']
}

export async function readOpenAIQuotaSnapshots(ids: number[], signal: AbortSignal) {
  const rows: OpenAIQuotaSnapshotRow[] = []
  const batchSize = 200
  for (let i = 0; i < ids.length; i += batchSize) {
    const { data } = await apiClient.post<OpenAIQuotaSnapshotRow[]>(
      '/admin/accounts/openai-quota-snapshots/batch',
      { account_ids: ids.slice(i, i + batchSize) },
      { signal }
    )
    rows.push(...data)
  }
  return rows
}
