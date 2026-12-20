import { apiClient } from '@/core/networks/client'

const BATCH_SIZE = 500

interface AccountEmail {
  id: number
  email: string
}

export async function getAccountEmails(ids: number[], signal: AbortSignal): Promise<Map<number, string>> {
  const emails = new Map<number, string>()
  for (let offset = 0; offset < ids.length; offset += BATCH_SIZE) {
    const batch = ids.slice(offset, offset + BATCH_SIZE)
    const { data } = await apiClient.post<{ items: AccountEmail[] }>(
      '/admin/accounts/emails/batch',
      { account_ids: batch },
      { signal }
    )
    signal.throwIfAborted()
    if (!Array.isArray(data?.items)) throw new Error('Invalid account emails response')
    const requested = new Set(batch)
    for (const item of data.items) {
      if (requested.has(item.id) && typeof item.email === 'string') emails.set(item.id, item.email.trim())
    }
  }
  return emails
}
