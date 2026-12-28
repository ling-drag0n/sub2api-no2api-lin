import { mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import AuthorizationGuardImportPanel from '../presentation/widgets/AuthorizationGuardImportPanel.vue'
import { createAuthorizationGuardImportRequest, parseAuthorizationGuardImportText } from '../authorizationGuardImport'

vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))

describe('AuthorizationGuardImportPanel', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('reuses the request ID until input changes or the parent confirms success', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue('user@example.com\t password \tJBSWY3DPEHPK3PXP')
    await wrapper.get('button').trigger('click')
    await wrapper.get('button').trigger('click')
    const requests = wrapper.emitted('submit')!.map(([request]) => request as ReturnType<typeof createAuthorizationGuardImportRequest>)
    expect(requests[0].client_request_id).toBe(requests[1].client_request_id)
    expect(requests[0].entries[0].password).toBe(' password ')
    expect(requests[0].options.concurrency).toBe(20)
    expect(requests[0].options.priority).toBe(1)
    expect(requests[0].entries[0].name).toBeUndefined()
    expect(requests[0].options.name).toBe('')
    await wrapper.get('textarea').setValue('user@example.com\tnew password\tJBSWY3DPEHPK3PXP')
    await wrapper.get('button').trigger('click')
    const changed = wrapper.emitted('submit')![2][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(changed.client_request_id).not.toBe(requests[0].client_request_id)
    await wrapper.setProps({ resetKey: 1 })
    expect(wrapper.get<HTMLTextAreaElement>('textarea').element.value).toBe('')
    expect(wrapper.get<HTMLInputElement>('input[value="codex"]').element.checked).toBe(true)
    expect(wrapper.get<HTMLButtonElement>('button').element.disabled).toBe(true)
    wrapper.unmount()
  })

  it('uses a new request for changed account options', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel, { props: { options: { name: 'first' } } })
    await wrapper.get('textarea').setValue('user@example.com\tpassword\tJBSWY3DPEHPK3PXP')
    await wrapper.get('button').trigger('click')
    await wrapper.setProps({ options: { name: 'second', concurrency: 7 } })
    await wrapper.get('button').trigger('click')
    const requests = wrapper.emitted('submit')!.map(([request]) => request as ReturnType<typeof createAuthorizationGuardImportRequest>)
    expect(requests[1].client_request_id).not.toBe(requests[0].client_request_id)
    expect(requests[1].options.name).toBe('second')
    expect(requests[0].options.concurrency).toBe(20)
    expect(requests[1].options.concurrency).toBe(7)
    wrapper.unmount()
  })

  it('keeps an explicitly entered batch name while leaving the default to the backend', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue('user@example.com\tpassword\tJBSWY3DPEHPK3PXP')
    await wrapper.get('#authorization-guard-import-name').setValue('Custom OAuth')
    await wrapper.get('button').trigger('click')

    const request = wrapper.emitted('submit')![0][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(request.entries[0].name).toBe('Custom OAuth')
    expect(request.options.name).toBe('Custom OAuth')
    wrapper.unmount()
  })

  it('submits Codex by default and carries an explicit SIWC profile for the whole batch', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue('user@example.com\tpassword\tJBSWY3DPEHPK3PXP')
    await wrapper.get('button').trigger('click')
    let request = wrapper.emitted('submit')![0][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(request.entries[0].oauth_profile).toBe('codex')

    await wrapper.get('input[value="siwc"]').setValue(true)
    await wrapper.get('button').trigger('click')
    request = wrapper.emitted('submit')![1][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(request.entries[0].oauth_profile).toBe('siwc')
    expect(request.client_request_id).not.toBe((wrapper.emitted('submit')![0][0] as typeof request).client_request_id)
    wrapper.unmount()
  })

  it('preserves reordered inbox, password and TOTP fields from text input', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue(
      'https://mail.example.test/inbox|JBSWY3DPEHPK3PXP|fixture-password|user@example.com',
    )
    await wrapper.get('button').trigger('click')

    const request = wrapper.emitted('submit')![0][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(request.entries[0]).toMatchObject({
      email: 'user@example.com',
      password: 'fixture-password',
      totp_secret: 'JBSWY3DPEHPK3PXP',
      inbox_url: 'https://mail.example.test/inbox',
    })
    wrapper.unmount()
  })

  it('keeps per-entry JSON name, workspace and profile ahead of batch defaults', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue(JSON.stringify([
      {
        email: 'first@example.com', password: 'first-password', totp_secret: 'JBSWY3DPEHPK3PXP',
        name: 'First account', account_id: 'workspace-first', oauth_profile: 'siwc',
      },
      {
        email: 'second@example.com', password: 'second-password', totp_secret: 'JBSWY3DPEHPK3PXP',
        name: 'Second account', expected_workspace_id: 'workspace-second', oauth_profile: 'codex',
      },
    ]))
    await wrapper.get('#authorization-guard-import-name').setValue('Batch default')
    await wrapper.get('#authorization-guard-import-workspace').setValue('workspace-default')
    await wrapper.get('input[value="siwc"]').setValue(true)
    await wrapper.get('button').trigger('click')

    const request = wrapper.emitted('submit')![0][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(request.entries).toMatchObject([
      {
        name: 'First account', expected_workspace_id: 'workspace-first', oauth_profile: 'siwc',
      },
      {
        name: 'Second account', expected_workspace_id: 'workspace-second', oauth_profile: 'codex',
      },
    ])
    wrapper.unmount()
  })

  it('uses only the UI binding ID and removes the profile for a bound JSON entry', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue(JSON.stringify({
      email: 'bound@example.com', password: 'bound-password', totp_secret: 'JBSWY3DPEHPK3PXP',
      account_id: 'remote-workspace', oauth_profile: 'siwc',
    }))
    await wrapper.get('#authorization-guard-import-account-id').setValue('42')
    await wrapper.get('button').trigger('click')

    const request = wrapper.emitted('submit')![0][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(request.entries[0]).toMatchObject({ account_id: 42, expected_workspace_id: 'remote-workspace' })
    expect(request.entries[0]).not.toHaveProperty('oauth_profile')
    wrapper.unmount()
  })

  it('keeps a failed JSON-array entry as reparsable JSONL', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue(JSON.stringify([
      { email: 'accepted@example.com', password: 'accepted-password', totp_secret: 'JBSWY3DPEHPK3PXP' },
      { email: 'failed@example.com', password: 'failed-password', totp_secret: 'JBSWY3DPEHPK3PXP' },
    ]))
    await wrapper.vm.$nextTick()

    const exposed = wrapper.vm as unknown as { keepEntries: (indexes: number[]) => void }
    exposed.keepEntries([1])
    await wrapper.vm.$nextTick()
    const retained = wrapper.get<HTMLTextAreaElement>('textarea').element.value
    expect(retained.trim().split(/\r?\n/)).toHaveLength(1)
    expect(parseAuthorizationGuardImportText(retained).entries).toMatchObject([
      { email: 'failed@example.com', password: 'failed-password' },
    ])
    wrapper.unmount()
  })

  it('derives the protocol from a bound account instead of sending the new-account selection', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue('user@example.com\tpassword\tJBSWY3DPEHPK3PXP')
    await wrapper.get('input[value="siwc"]').setValue(true)
    await wrapper.get('#authorization-guard-import-account-id').setValue('42')
    expect(wrapper.find('input[value="siwc"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.authorizationGuard.boundAccountProfileHint')
    await wrapper.get('button').trigger('click')
    const bound = wrapper.emitted('submit')![0][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(bound.entries[0].account_id).toBe(42)
    expect(bound.entries[0]).not.toHaveProperty('oauth_profile')

    await wrapper.get('#authorization-guard-import-account-id').setValue('')
    expect(wrapper.get<HTMLInputElement>('input[value="siwc"]').element.checked).toBe(true)
    await wrapper.get('button').trigger('click')
    const unbound = wrapper.emitted('submit')![1][0] as typeof bound
    expect(unbound.entries[0].oauth_profile).toBe('siwc')
    expect(unbound.client_request_id).not.toBe(bound.client_request_id)
    await wrapper.setProps({ resetKey: 1 })
    expect(wrapper.get<HTMLInputElement>('input[value="codex"]').element.checked).toBe(true)
    wrapper.unmount()
  })

  it('does not replace separate email-based names with a shared default for a batch', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue(
      'first@example.com\tpassword\tJBSWY3DPEHPK3PXP\nsecond@example.com\tpassword\tJBSWY3DPEHPK3PXP',
    )
    await wrapper.get('button').trigger('click')
    const request = wrapper.emitted('submit')![0][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(request.entries.map(entry => entry.email)).toEqual(['first@example.com', 'second@example.com'])
    expect(request.entries.every(entry => !entry.name)).toBe(true)
    expect(request.options.name).toBe('')
    expect(request.options.concurrency).toBe(20)
    wrapper.unmount()
  })

  it('keeps only the failed record when a text row is followed by a JSON array', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue('text@example.com----password\n' + JSON.stringify([
      { email: 'accepted@example.com', password: 'accepted-password' },
      { email: 'failed@example.com', password: 'failed-password', inbox_url: 'https://mail.example.test/inbox' },
    ]))
    const exposed = wrapper.vm as unknown as { keepEntries: (indexes: number[]) => void }
    exposed.keepEntries([2])
    await wrapper.vm.$nextTick()
    await wrapper.get('button').trigger('click')
    const request = wrapper.emitted('submit')![0][0] as ReturnType<typeof createAuthorizationGuardImportRequest>
    expect(request.entries).toHaveLength(1)
    expect(request.entries[0]).toMatchObject({ email: 'failed@example.com', password: 'failed-password', inbox_url: 'https://mail.example.test/inbox' })
    wrapper.unmount()
  })

  it('requires invalid lines to be corrected before submitting any entry', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel)
    await wrapper.get('textarea').setValue('user@example.com\tpassword\tJBSWY3DPEHPK3PXP\nbroken line')
    expect(wrapper.get<HTMLButtonElement>('button').element.disabled).toBe(true)
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('submit')).toBeUndefined()
    wrapper.unmount()
  })

  it('locks input while a submitted batch is pending', async () => {
    const wrapper = mount(AuthorizationGuardImportPanel, { props: { submitting: true } })
    for (const input of wrapper.findAll('input, textarea')) {
      expect((input.element as HTMLInputElement).disabled).toBe(true)
    }
    await wrapper.setProps({ submitting: false })
    expect(wrapper.get<HTMLTextAreaElement>('textarea').element.disabled).toBe(false)
    wrapper.unmount()
  })

  it('generates a valid UUID without depending on secure-context randomUUID', () => {
    const getRandomValues = crypto.getRandomValues.bind(crypto)
    vi.stubGlobal('crypto', { getRandomValues })
    const request = createAuthorizationGuardImportRequest([], { name: 'import' })
    expect(request.client_request_id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
  })
})
