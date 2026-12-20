import { beforeEach, describe, expect, it, vi } from 'vitest'
import { computed, effectScope, ref } from 'vue'
import { useAccountEmailCopy } from '../presentation/composables/useAccountEmailCopy'

const { post, copy } = vi.hoisted(() => ({ post: vi.fn(), copy: vi.fn() }))
vi.mock('@/core/networks/client', () => ({ apiClient: { post } }))
vi.mock('@/common/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: copy }) }))

function setup(ids: number[]) {
  const selected = ref(ids)
  const showWarning = vi.fn()
  const showError = vi.fn()
  const t = vi.fn((key: string, params?: Record<string, unknown>) =>
    params ? `${key}:${JSON.stringify(params)}` : key
  )
  const state = useAccountEmailCopy({ selIds: computed(() => selected.value), showWarning, showError, t })
  return { ...state, selected, showError, showWarning, t }
}

const largeSelection = Array.from({ length: 501 }, (_, index) => index + 1)

describe('selected account email copy', () => {
  beforeEach(() => {
    post.mockReset()
    copy.mockReset().mockResolvedValue(true)
  })

  it('keeps selection order, removes duplicates and skips empty, multiline or missing addresses', async () => {
    const state = setup([5, 1, 4, 3, 2, 6, 7])
    post.mockResolvedValueOnce({ data: { items: [
      { id: 1, email: 'second@example.com' },
      { id: 2, email: 'first+Work@example.com' },
      { id: 3, email: '' },
      { id: 4, email: ' ' },
      { id: 5, email: ' First+Work@Example.com ' },
      { id: 6, email: 'foo@example.org\nbar@example.org' },
      { id: 98, email: 'not-selected@example.com' }
    ] } })
    await state.handleCopyEmails()
    expect(post).toHaveBeenCalledWith('/admin/accounts/emails/batch', {
      account_ids: [5, 1, 4, 3, 2, 6, 7]
    }, { signal: expect.any(AbortSignal) })
    expect(state.t).toHaveBeenCalledWith('admin.accounts.bulkActions.copyEmailsSuccess',
      { count: 2, skipped: 4, duplicates: 1 })
    expect(copy).toHaveBeenCalledWith('First+Work@Example.com\nsecond@example.com',
      expect.stringContaining('admin.accounts.bulkActions.copyEmailsSuccess'))
    expect(state.selected.value).toEqual([5, 1, 4, 3, 2, 6, 7])
  })

  it('batches cross-page selections and only writes the clipboard once all requests succeed', async () => {
    const state = setup(largeSelection)
    post.mockImplementation(async (_, body: { account_ids: number[] }) => ({
      data: { items: body.account_ids.map(id => ({ id, email: `account${id}@example.org` })) }
    }))
    const running = state.handleCopyEmails()
    await state.handleCopyEmails()
    expect(state.copyingEmails.value).toBe(true)
    await running
    expect(post.mock.calls.map(call => call[1].account_ids)).toEqual([largeSelection.slice(0, 500), [501]])
    expect(copy).toHaveBeenCalledTimes(1)
    expect(copy.mock.calls[0][0]).toBe(largeSelection.map(id => `account${id}@example.org`).join('\n'))
    expect(state.copyingEmails.value).toBe(false)
  })

  it('does not replace the clipboard for an empty selection or when no single-line value remains', async () => {
    const state = setup([])
    await state.handleCopyEmails()
    expect(post).not.toHaveBeenCalled()
    state.selected.value = [1, 2, 3, 4, 5]
    post.mockResolvedValueOnce({ data: { items: [
      { id: 1, email: '' },
      { id: 2, email: 'a@example.org\rb@example.org' },
      { id: 3, email: 'a@example.org\r\nb@example.org' },
      { id: 4, email: 'a@example.org\u2028b@example.org' },
      { id: 5, email: 'a@example.org\u2029b@example.org' }
    ] } })
    await state.handleCopyEmails()
    expect(copy).not.toHaveBeenCalled()
    expect(state.showWarning).toHaveBeenCalledWith('admin.accounts.bulkActions.copyEmailsEmpty')
  })

  it('does not copy partial results or expose request errors when the last batch fails', async () => {
    const state = setup(largeSelection)
    post.mockResolvedValueOnce({ data: { items: [{ id: 1, email: 'first@example.org' }] } })
      .mockRejectedValueOnce(new Error('private@example.org'))
    await state.handleCopyEmails()
    expect(copy).not.toHaveBeenCalled()
    expect(state.showError).toHaveBeenCalledExactlyOnceWith('admin.accounts.bulkActions.copyEmailsFailed')
    expect(state.copyingEmails.value).toBe(false)
  })

  it('rejects a malformed response rather than treating it as an empty batch', async () => {
    const state = setup([9])
    post.mockResolvedValueOnce({ data: {} })
    await state.handleCopyEmails()
    expect(copy).not.toHaveBeenCalled()
    expect(state.showError).toHaveBeenCalledWith('admin.accounts.bulkActions.copyEmailsFailed')
  })

  it('discards stale responses even if the original selection is immediately restored', async () => {
    const state = setup(largeSelection)
    post.mockResolvedValueOnce({ data: { items: [{ id: 1, email: 'old@example.org' }] } })
    const running = state.handleCopyEmails()
    state.selected.value = [4, 3]
    state.selected.value = largeSelection
    await running
    expect(post.mock.calls[0][2].signal.aborted).toBe(true)
    expect(post).toHaveBeenCalledTimes(1)
    expect(copy).not.toHaveBeenCalled()
    expect(state.showWarning).toHaveBeenCalledExactlyOnceWith('admin.accounts.bulkActions.copyEmailsChanged')
    expect(state.showError).not.toHaveBeenCalled()
  })

  it('cancels outstanding work without notifications when leaving the page', async () => {
    const scope = effectScope()
    const state = scope.run(() => setup(largeSelection))!
    post.mockResolvedValueOnce({ data: { items: [{ id: 1, email: 'old@example.org' }] } })
    const running = state.handleCopyEmails()
    scope.stop()
    await running
    expect(post.mock.calls[0][2].signal.aborted).toBe(true)
    expect(post).toHaveBeenCalledTimes(1)
    expect(copy).not.toHaveBeenCalled()
    expect(state.showError).not.toHaveBeenCalled()
    expect(state.showWarning).not.toHaveBeenCalled()
  })

  it('leaves clipboard rejection feedback to the shared helper and allows retry', async () => {
    const state = setup([1])
    post.mockResolvedValue({ data: { items: [{ id: 1, email: 'new@example.org' }] } })
    copy.mockResolvedValueOnce(false)
    await state.handleCopyEmails()
    expect(state.copyingEmails.value).toBe(false)
    expect(state.showError).not.toHaveBeenCalled()
    await state.handleCopyEmails()
    expect(copy).toHaveBeenCalledTimes(2)
  })
})
