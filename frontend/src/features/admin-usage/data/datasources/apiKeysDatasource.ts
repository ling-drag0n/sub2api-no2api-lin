/**
 * Admin API Keys API endpoints
 * Handles API key management for administrators
 */

import { apiClient } from '@/core/networks/client'
import type { ApiKey } from '@/types'

export interface UpdateApiKeyGroupResult {
  api_key: ApiKey
  auto_granted_group_access: boolean
  granted_group_id?: number
  granted_group_name?: string
}

/**
 * Update an API key's group binding
 * @param id - API Key ID
 * @param groupId - Group ID (0 or null to unbind, positive to bind)
 * @param expectedGroupVersion - Group version returned with this key
 * @returns Updated API key with auto-grant info
 */
export async function updateApiKeyGroup(
  id: number,
  groupId: number | null,
  expectedGroupVersion?: string
): Promise<UpdateApiKeyGroupResult> {
  const { data } = await apiClient.put<UpdateApiKeyGroupResult>(`/admin/api-keys/${id}`, {
    group_id: groupId ?? 0,
    ...(expectedGroupVersion ? { expected_group_version: expectedGroupVersion } : {}),
  })
  return data
}

export const apiKeysAPI = {
  updateApiKeyGroup
}

export default apiKeysAPI
