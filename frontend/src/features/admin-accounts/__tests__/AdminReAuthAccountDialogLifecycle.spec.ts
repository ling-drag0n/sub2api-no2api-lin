import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { reactive, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'

const mocks = vi.hoisted(() => ({
  apply: vi.fn(),
  clearError: vi.fn(),
  update: vi.fn(),
  exchange: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
  useAuthStore: vi.fn(),
  useOpenAI: vi.fn(),
  useGeneric: vi.fn(),
}))

vi.mock('@/features/auth', () => ({ useAuthStore: mocks.useAuthStore }))
vi.mock('@/core/stores/appStore', () => ({
  useAppStore: () => ({ showSuccess: mocks.showSuccess, showError: mocks.showError }),
}))
vi.mock('@/features/admin-accounts/data/datasources/adminAccountActions', () => ({
  applyOAuthCredentials: mocks.apply,
  clearAccountError: mocks.clearError,
  updateAccount: mocks.update,
}))
vi.mock('@/features/admin-accounts/data/datasources/adminAccountOAuthActions', () => ({
  authenticateAccountWithCookie: vi.fn(),
  exchangeAccountAuthCode: vi.fn(),
}))
vi.mock('@/features/admin-accounts/presentation/composables/useAccountOAuth', () => ({
  useAccountOAuth: mocks.useGeneric,
}))
vi.mock('@/features/admin-accounts/presentation/composables/useOpenAIOAuth', () => ({
  useOpenAIOAuth: mocks.useOpenAI,
}))
vi.mock('@/features/admin-accounts/presentation/composables/useGeminiOAuth', () => ({
  useGeminiOAuth: mocks.useGeneric,
}))
vi.mock('@/features/admin-accounts/presentation/composables/useAntigravityOAuth', () => ({
  useAntigravityOAuth: mocks.useGeneric,
}))
vi.mock('@/features/admin-accounts/presentation/composables/useGrokOAuth', () => ({
  useGrokOAuth: mocks.useGeneric,
}))
vi.mock('@/features/admin-accounts/presentation/widgets/OAuthAuthorizationFlow.vue', async () => {
  const { defineComponent, h, ref } = await import('vue')
  return {
    default: defineComponent({
      props: { initialInputMethod: String },
      setup(props, { expose }) {
        const authCode = ref('')
        const oauthState = ref('')
        expose({
          authCode,
          oauthState,
          inputMethod: props.initialInputMethod,
          reset: () => {
            authCode.value = ''
            oauthState.value = ''
          },
        })
        return () => h('div', [
          h('input', {
            'data-testid': 'oauth-flow-code',
            value: authCode.value,
            onInput: (event: Event) => { authCode.value = (event.target as HTMLInputElement).value },
          }),
          h('input', {
            'data-testid': 'oauth-flow-state',
            value: oauthState.value,
            onInput: (event: Event) => { oauthState.value = (event.target as HTMLInputElement).value },
          }),
        ])
      },
    }),
  }
})
vi.mock('@/features/admin-authorization-guard/authorizationGuardAccounts', async () => {
  const { defineComponent } = await import('vue')
  return {
    isAuthorizationGuardAccount: (value: { platform?: string; type?: string; parent_account_id?: number | null; credentials?: Record<string, unknown> }) =>
      value.platform === 'openai' &&
      value.type === 'oauth' &&
      !value.parent_account_id &&
      !['pat', 'agent_identity'].includes(String(value.credentials?.auth_mode ?? '')),
    AuthorizationGuardAccountPanel: defineComponent({
      props: { account: { type: Object, required: true } },
      emits: ['changed', 'completed'],
      template: '<div data-testid="authorization-guard-panel" />',
    }),
  }
})
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))

import AdminReAuthAccountDialog from '../presentation/widgets/AdminReAuthAccountDialog.vue'

type DialogAccount = Pick<Account, 'id' | 'name' | 'platform' | 'type' | 'proxy_id' | 'credentials'>
const account: DialogAccount = {
  id: 17, name: 'Fixture account', platform: 'openai', type: 'oauth', proxy_id: 4,
}
const token = { access_token: 'fixture-access', refresh_token: 'fixture-refresh' }
const updated = { id: account.id, schedulable: false }
const actor = reactive({ user: { id: 42 } })
let wrapper: VueWrapper

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((done, fail) => { resolve = done; reject = fail })
  return { promise, resolve, reject }
}

function oauthState() {
  return {
    authUrl: ref(''), sessionId: ref('fixture-session'), state: ref('fixture-state'),
    loading: ref(false), error: ref(''),
    generateAuthUrl: vi.fn().mockResolvedValue(true),
    resetState: vi.fn(),
    buildCredentials: vi.fn((value: unknown) => value),
    buildExtraInfo: vi.fn(() => ({ email_address: 'fixture@example.test' })),
    exchangeAuthCode: mocks.exchange,
  }
}

async function render(value: DialogAccount = account) {
  wrapper = mount(AdminReAuthAccountDialog, {
    props: { show: true, account: value },
    global: {
      stubs: {
        BaseDialog: {
          props: ['show'],
          template: '<section v-if="show"><slot /><slot name="footer" /></section>',
        },
        Icon: true,
      },
    },
  })
  await flushPromises()
}

async function submit() {
  const manualMode = wrapper.find('[data-testid="reauth-mode-manual"]')
  if (manualMode.exists()) {
    await manualMode.trigger('click')
  }
  await setFixtureInput()
  const buttons = wrapper.findAll('button.btn-primary')
  await buttons[buttons.length - 1].trigger('click')
  await flushPromises()
}

function completionButton() {
  const buttons = wrapper.findAll('button.btn-primary')
  return buttons[buttons.length - 1]
}

async function setFixtureInput() {
  const code = wrapper.find('[data-testid="oauth-flow-code"]')
  if (!code.exists()) return
  await code.setValue('fixture-code')
  await wrapper.get('[data-testid="oauth-flow-state"]').setValue('fixture-state')
}

function cancelButton() {
  const buttons = wrapper.findAll('button.btn-secondary')
  return buttons[buttons.length - 1]
}

describe('AdminReAuthAccountDialog OpenAI operation lifetime', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    actor.user.id = 42
    mocks.useAuthStore.mockReturnValue(actor)
    mocks.useOpenAI.mockImplementation(oauthState)
    mocks.useGeneric.mockImplementation(oauthState)
    mocks.exchange.mockResolvedValue(token)
    mocks.apply.mockResolvedValue(updated)
  })

  afterEach(() => {
    wrapper?.unmount()
  })

  it.each([false, true])('keeps normal and SIWC manual authorization behavior (siwc=%s)', async siwc => {
    await render({ ...account, ...(siwc ? { credentials: { auth_mode: 'siwc' } } : {}) })
    await submit()
    expect(mocks.exchange).toHaveBeenCalledExactlyOnceWith('fixture-code', 'fixture-session', 'fixture-state', 4)
    expect(mocks.apply).toHaveBeenCalledExactlyOnceWith(17, {
      type: 'oauth', credentials: token, extra: { email_address: 'fixture@example.test' },
    })
    expect(mocks.showSuccess).toHaveBeenCalledExactlyOnceWith('admin.accounts.reAuthorizedSuccess')
    expect(wrapper.emitted('reauthorized')).toEqual([[updated]])
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it.each(['close', 'hide', 'unmount', 'account', 'actor'] as const)(
    'does not apply an exchange result after %s',
    async change => {
      const pending = deferred<typeof token>()
      mocks.exchange.mockReturnValueOnce(pending.promise)
      await render()
      await submit()
      if (change === 'close') await cancelButton().trigger('click')
      if (change === 'hide') await wrapper.setProps({ show: false })
      if (change === 'unmount') wrapper.unmount()
      if (change === 'account') await wrapper.setProps({ account: { ...account, id: 18 } })
      if (change === 'actor') actor.user.id = 43
      await flushPromises()
      pending.resolve(token)
      await flushPromises()
      expect(mocks.apply).not.toHaveBeenCalled()
      expect(mocks.showSuccess).not.toHaveBeenCalled()
      expect(wrapper.emitted('reauthorized')).toBeUndefined()
    },
  )

  it('invalidates a closed operation even if the same account is immediately reopened', async () => {
    const pending = deferred<typeof token>()
    mocks.exchange.mockReturnValueOnce(pending.promise)
    await render()
    await submit()
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    pending.resolve(token)
    await flushPromises()
    expect(mocks.apply).not.toHaveBeenCalled()
    await submit()
    expect(mocks.apply).toHaveBeenCalledExactlyOnceWith(17, expect.any(Object))
  })

  it('does not revive an old operation after switching away and back to the same actor', async () => {
    const pending = deferred<typeof token>()
    mocks.exchange.mockReturnValueOnce(pending.promise)
    await render()
    await submit()
    actor.user.id = 43
    actor.user.id = 42
    pending.resolve(token)
    await flushPromises()
    expect(mocks.apply).not.toHaveBeenCalled()
  })

  it.each(['account', 'actor', 'proxy', 'mode', 'platform'] as const)(
    'clears previously entered authorization input on %s change while open',
    async change => {
      await render()
      await wrapper.get('[data-testid="reauth-mode-manual"]').trigger('click')
      await setFixtureInput()
      expect(completionButton().attributes('disabled')).toBeUndefined()
      if (change === 'account') await wrapper.setProps({ account: { ...account, id: 18 } })
      if (change === 'actor') actor.user.id = 43
      if (change === 'proxy') await wrapper.setProps({ account: { ...account, proxy_id: 7 } })
      if (change === 'mode') await wrapper.setProps({ account: { ...account, credentials: { auth_mode: 'siwc' } } })
      if (change === 'platform') await wrapper.setProps({ account: { ...account, platform: 'gemini' } })
      await flushPromises()
      const manualMode = wrapper.find('[data-testid="reauth-mode-manual"]')
      if (manualMode.exists()) {
        await manualMode.trigger('click')
        await flushPromises()
      }
      // 此处模拟会话字段仍有值，验证清空的是表单本身，而不只是在途请求。
      expect(completionButton().attributes('disabled')).toBeDefined()
      await completionButton().trigger('click')
      expect(mocks.exchange).not.toHaveBeenCalled()
    },
  )

  it('does not let an obsolete completion unlock a newer credential write', async () => {
    const oldExchange = deferred<typeof token>()
    const newWrite = deferred<typeof updated>()
    mocks.exchange.mockReturnValueOnce(oldExchange.promise)
    mocks.apply.mockReturnValueOnce(newWrite.promise)
    await render()
    await submit()
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await submit()
    oldExchange.resolve(token)
    await flushPromises()
    expect(mocks.apply).toHaveBeenCalledTimes(1)
    expect(completionButton().attributes('disabled')).toBeDefined()
    newWrite.resolve(updated)
    await flushPromises()
    expect(wrapper.emitted('reauthorized')).toEqual([[updated]])
  })

  it.each(['actor', 'account', 'hide', 'unmount'] as const)(
    'does not announce a committed result after %s',
    async change => {
      const pending = deferred<typeof updated>()
      mocks.apply.mockReturnValueOnce(pending.promise)
      await render()
      await submit()
      expect(mocks.apply).toHaveBeenCalledTimes(1)
      if (change === 'actor') actor.user.id = 43
      if (change === 'account') await wrapper.setProps({ account: { ...account, id: 18 } })
      if (change === 'hide') await wrapper.setProps({ show: false })
      if (change === 'unmount') wrapper.unmount()
      await flushPromises()
      pending.resolve(updated)
      await flushPromises()
      expect(mocks.showSuccess).not.toHaveBeenCalled()
      expect(wrapper.emitted('reauthorized')).toBeUndefined()
      expect(wrapper.emitted('close')).toBeUndefined()
    },
  )

  it('ignores a late write failure after the dialog is closed', async () => {
    const pending = deferred<typeof updated>()
    mocks.apply.mockReturnValueOnce(pending.promise)
    await render()
    await submit()
    await cancelButton().trigger('click')
    pending.reject(new Error('fixture-write-failure'))
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(mocks.showSuccess).not.toHaveBeenCalled()
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it('keeps completion disabled during the credential write', async () => {
    const pending = deferred<typeof updated>()
    mocks.apply.mockReturnValueOnce(pending.promise)
    await render()
    await submit()
    expect(completionButton().attributes('disabled')).toBeDefined()
    await completionButton().trigger('click')
    expect(mocks.apply).toHaveBeenCalledTimes(1)
    pending.resolve(updated)
    await flushPromises()
    expect(wrapper.emitted('reauthorized')).toEqual([[updated]])
  })

  it.each(['gemini', 'antigravity'] as const)(
    'submits %s through the dedicated reauthorization action only',
    async platform => {
      await render({ ...account, platform })
      await submit()
      const expectedCredentials = platform === 'antigravity'
        ? { ...token, project_id: '', email: '', plan_type: '' }
        : token
      expect(mocks.apply).toHaveBeenCalledExactlyOnceWith(17, { type: 'oauth', credentials: expectedCredentials })
      expect(mocks.update).not.toHaveBeenCalled()
      expect(mocks.clearError).not.toHaveBeenCalled()
      expect(wrapper.emitted('reauthorized')).toEqual([[updated]])
      expect(wrapper.emitted('close')).toHaveLength(1)
    },
  )
})
