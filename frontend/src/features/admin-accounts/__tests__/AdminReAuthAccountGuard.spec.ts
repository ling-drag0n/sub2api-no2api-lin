import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { reactive, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'

const mocks = vi.hoisted(() => ({
  apply: vi.fn(),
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
  clearAccountError: vi.fn(),
  updateAccount: vi.fn(),
}))
vi.mock('@/features/admin-accounts/data/datasources/adminAccountOAuthActions', () => ({
  authenticateAccountWithCookie: vi.fn(),
  exchangeAccountAuthCode: mocks.exchange,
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
vi.mock('@/features/admin-authorization-guard/authorizationGuardAccounts', () => ({
  isAuthorizationGuardAccount: (value: {
    platform?: string
    type?: string
    parent_account_id?: number | null
    credentials?: Record<string, unknown>
  }) =>
    value.platform === 'openai' &&
    value.type === 'oauth' &&
    !value.parent_account_id &&
    !['pat', 'agent_identity'].includes(String(value.credentials?.auth_mode ?? '')),
  AuthorizationGuardAccountPanel: {
    props: { account: { type: Object, required: true } },
    emits: ['changed', 'completed'],
    template: `
      <div data-testid="authorization-guard-panel">
        <button type="button" data-testid="guard-changed" @click="$emit('changed')">changed</button>
        <button type="button" data-testid="guard-completed" @click="$emit('completed')">completed</button>
      </div>
    `,
  },
}))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))

import AdminReAuthAccountDialog from '../presentation/widgets/AdminReAuthAccountDialog.vue'
import { AuthorizationGuardAccountPanel } from '@/features/admin-authorization-guard/authorizationGuardAccounts'

type DialogAccount = Pick<
  Account,
  'id' | 'name' | 'platform' | 'type' | 'proxy_id' | 'credentials' | 'parent_account_id'
>

const account: DialogAccount = {
  id: 17,
  name: 'Fixture account',
  platform: 'openai',
  type: 'oauth',
  proxy_id: 4,
}
const token = { access_token: 'fixture-access', refresh_token: 'fixture-refresh' }
const updated = { id: account.id, schedulable: false }
const actor = reactive({ user: { id: 42 } })
let wrapper: VueWrapper

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}

function oauthState() {
  return {
    authUrl: ref(''), sessionId: ref('fixture-session'), state: ref('fixture-state'),
    oauthState: ref('fixture-state'), loading: ref(false), error: ref(''),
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

async function manualInput() {
  const code = wrapper.find('[data-testid="oauth-flow-code"]')
  if (!code.exists()) return
  await code.setValue('fixture-code')
  await wrapper.get('[data-testid="oauth-flow-state"]').setValue('fixture-state')
}

async function selectManual() {
  await wrapper.get('[data-testid="reauth-mode-manual"]').trigger('click')
  await manualInput()
}

function completionButton() {
  const buttons = wrapper.findAll('button.btn-primary')
  return buttons[buttons.length - 1]
}

afterEach(() => wrapper?.unmount())

describe('AdminReAuthAccountDialog authorization guard mode', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    actor.user.id = 42
    mocks.useAuthStore.mockReturnValue(actor)
    mocks.useOpenAI.mockImplementation(oauthState)
    mocks.useGeneric.mockImplementation(oauthState)
    mocks.exchange.mockResolvedValue(token)
    mocks.apply.mockResolvedValue(updated)
  })

  it('defaults to external authorization and passes the account to the panel', async () => {
    await render()
    expect(wrapper.get('[data-testid="reauth-mode-external"]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.find('[data-testid="authorization-guard-panel"]').exists()).toBe(true)
    expect(wrapper.findComponent(AuthorizationGuardAccountPanel).props('account')).toEqual(account)
  })

  it('switches between external and manual modes without changing the account event contract', async () => {
    await render()
    await selectManual()
    expect(wrapper.find('[data-testid="authorization-guard-panel"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="oauth-flow-code"]').exists()).toBe(true)
    await wrapper.get('[data-testid="reauth-mode-external"]').trigger('click')
    expect(wrapper.find('[data-testid="authorization-guard-panel"]').exists()).toBe(true)
    expect(wrapper.emitted('reauthorized')).toBeUndefined()
  })

  it.each([
    ['PAT', { type: 'pat' }],
    ['agent identity', { credentials: { auth_mode: 'agent_identity' } }],
    ['shadow', { parent_account_id: 3 }],
    ['non-OpenAI', { platform: 'gemini' }],
  ] as const)('does not offer external authorization for %s accounts', async (_label, patch) => {
    await render({ ...account, ...patch } as DialogAccount)
    expect(wrapper.find('[data-testid="reauth-mode-external"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="authorization-guard-panel"]').exists()).toBe(false)
  })

  it('offers external authorization for an existing SIWC account', async () => {
    const siwcAccount = { ...account, credentials: { auth_mode: 'siwc' } }
    await render(siwcAccount)
    expect(wrapper.get('[data-testid="reauth-mode-external"]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.find('[data-testid="authorization-guard-panel"]').exists()).toBe(true)
    expect(wrapper.findComponent(AuthorizationGuardAccountPanel).props('account')).toEqual(siwcAccount)
  })

  it('forwards panel changed and completed separately', async () => {
    await render()
    await wrapper.get('[data-testid="guard-changed"]').trigger('click')
    expect(wrapper.emitted('authorizationChanged')).toHaveLength(1)
    expect(wrapper.emitted('authorizationCompleted')).toBeUndefined()
    await wrapper.get('[data-testid="guard-completed"]').trigger('click')
    expect(wrapper.emitted('authorizationCompleted')).toHaveLength(1)
    expect(wrapper.emitted('reauthorized')).toBeUndefined()
  })

  it('does not announce queued panel work as a completed reauthorization', async () => {
    await render()
    await wrapper.get('[data-testid="guard-changed"]').trigger('click')
    expect(wrapper.emitted('authorizationChanged')).toHaveLength(1)
    expect(wrapper.emitted('authorizationCompleted')).toBeUndefined()
    expect(wrapper.emitted('reauthorized')).toBeUndefined()
  })

  it('ignores a late manual exchange after switching to external authorization', async () => {
    const pending = deferred<typeof token>()
    mocks.exchange.mockReturnValueOnce(pending.promise)
    await render()
    await selectManual()
    await completionButton().trigger('click')
    await wrapper.get('[data-testid="reauth-mode-external"]').trigger('click')
    pending.resolve(token)
    await flushPromises()
    expect(mocks.apply).not.toHaveBeenCalled()
    expect(wrapper.emitted('reauthorized')).toBeUndefined()
  })
})
