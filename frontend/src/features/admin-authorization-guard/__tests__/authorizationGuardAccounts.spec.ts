import { describe, expect, it, vi } from 'vitest'
import { isAuthorizationGuardAccount, listAuthorizationGuardAccounts } from '../authorizationGuardAccountSupport'
import { listAuthorizationGuardRegistrations } from '../data/datasources/authorizationGuardQueries'

vi.mock('../data/datasources/authorizationGuardQueries', () => ({
  listAuthorizationGuardRegistrations: vi.fn(),
}))

const mockedList = vi.mocked(listAuthorizationGuardRegistrations)

describe('authorization guard account helpers', () => {
  it('accepts supported OpenAI OAuth parent accounts, including SIWC', () => {
    const base = { id: 1, name: 'account', platform: 'openai', type: 'oauth' }
    expect(isAuthorizationGuardAccount(base)).toBe(true)
    expect(isAuthorizationGuardAccount({ ...base, credentials: { auth_mode: 'siwc' } })).toBe(true)
    expect(isAuthorizationGuardAccount({ ...base, parent_account_id: 42 })).toBe(false)
    expect(isAuthorizationGuardAccount({ ...base, credentials: { auth_mode: 'personalAccessToken' } })).toBe(false)
    expect(isAuthorizationGuardAccount({ ...base, credentials: { auth_mode: 'agentIdentity' } })).toBe(false)
    expect(isAuthorizationGuardAccount({ ...base, platform: 'anthropic' })).toBe(false)
  })

  it('does not query all registrations for an empty account list', async () => {
    mockedList.mockReset()
    await expect(listAuthorizationGuardAccounts([])).resolves.toEqual([])
    expect(mockedList).not.toHaveBeenCalled()
  })

  it('deduplicates and chunks account IDs into filtered requests', async () => {
    mockedList.mockReset().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 100, pages: 0 })
    const ids = Array.from({ length: 101 }, (_, index) => index + 1)
    ids.push(1, 0, -1, Number.NaN)
    await listAuthorizationGuardAccounts(ids)
    expect(mockedList).toHaveBeenCalledTimes(2)
    expect(mockedList.mock.calls[0][0]).toMatchObject({ page: 1, page_size: 100 })
    expect(mockedList.mock.calls[0][0].account_ids?.split(',')).toHaveLength(100)
    expect(mockedList.mock.calls[1][0].account_ids).toBe('101')
  })
})
