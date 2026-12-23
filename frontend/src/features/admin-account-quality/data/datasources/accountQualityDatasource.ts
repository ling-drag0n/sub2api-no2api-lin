import { apiClient } from '@/core/networks/client'
import type { AccountQualityOverview, AccountQualitySettings } from '../dtos/accountQualityDtos'

export async function getOverview(query: Record<string, string | number> = {}, signal?: AbortSignal): Promise<AccountQualityOverview> {
  const { data } = await apiClient.get<AccountQualityOverview>('/admin/account-quality', { params: query, signal })
  return data
}

export async function updateSettings(settings: AccountQualitySettings): Promise<AccountQualitySettings> {
  const { data } = await apiClient.put<AccountQualitySettings>('/admin/account-quality/settings', settings)
  return data
}

export async function runQualityMonitoring(params: Record<string, string | number>): Promise<AccountQualityOverview> {
  const { data } = await apiClient.post<AccountQualityOverview>('/admin/account-quality/run', null, { params })
  return data
}
