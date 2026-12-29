import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getUserApiKeys } from '@/features/admin-users/data/datasources/adminUsersDatasource'
import { updateApiKeyGroup } from '@/features/admin-usage/data/datasources/apiKeysDatasource'

const { get, put } = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }))
vi.mock('@/core/networks/client', () => ({ apiClient: { get, put } }))

describe('admin API key requests', () => {
  beforeEach(() => {
    get.mockReset().mockResolvedValue({ data: { items: [] } })
    put.mockReset().mockResolvedValue({ data: { api_key: { group_version: 'v2' } } })
  })

  it('requests the selected page of the selected user', async () => {
    await getUserApiKeys(7, 2)
    expect(get).toHaveBeenCalledWith('/admin/users/7/api-keys', { params: { page: 2, page_size: 20 } })
  })

  it('preserves the version check when unbinding and returns the new version', async () => {
    const result = await updateApiKeyGroup(11, null, 'v1')
    expect(put).toHaveBeenCalledWith('/admin/api-keys/11', { group_id: 0, expected_group_version: 'v1' })
    expect(result.api_key.group_version).toBe('v2')
  })

  it('omits the version for older responses that did not contain one', async () => {
    await updateApiKeyGroup(11, 6)
    expect(put).toHaveBeenCalledWith('/admin/api-keys/11', { group_id: 6 })
  })
})
