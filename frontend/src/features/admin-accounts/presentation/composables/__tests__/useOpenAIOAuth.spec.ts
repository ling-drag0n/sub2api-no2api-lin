import { beforeEach, describe, expect, it, vi } from 'vitest'

const showError = vi.hoisted(() => vi.fn())
vi.mock('@/core/stores/appStore', () => ({
  useAppStore: () => ({
    showError
  })
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => {
      const messages: Record<string, string> = {
        'admin.accounts.oauth.openai.failedToExchangeCode': 'OpenAI 授权码兑换失败',
        'admin.accounts.oauth.openai.proxyChanged': '授权代理已变更，请重新生成授权链接。',
        'admin.accounts.oauth.openai.errors.OPENAI_OAUTH_PROXY_REQUIRED':
          '未设置代理，当前服务器无法直连 OpenAI，导致 OpenAI OAuth 请求失败。请先选择可访问 OpenAI 的代理后重试；如果授权码已失效，请重新生成授权链接。'
      }
      return messages[key] ?? key
    }
  })
}))

vi.mock('@/features/admin-accounts/data/datasources/adminAccountOAuthActions', () => ({
  generateOpenAIAuthUrl: vi.fn(),
  exchangeOpenAICode: vi.fn(),
  refreshOpenAIToken: vi.fn()
}))

import { useOpenAIOAuth } from '@/features/admin-accounts/presentation/composables/useOpenAIOAuth'
import { exchangeOpenAICode, generateOpenAIAuthUrl } from '@/features/admin-accounts/data/datasources/adminAccountOAuthActions'

describe('manual OpenAI OAuth lifetime', () => {
  it('ignores an obsolete URL response without unlocking the current request', async () => {
    const oauth = useOpenAIOAuth()
    let first!: (value: { auth_url: string; session_id: string }) => void
    let next!: typeof first
    vi.mocked(generateOpenAIAuthUrl)
      .mockReturnValueOnce(new Promise(resolve => { first = resolve }))
      .mockReturnValueOnce(new Promise(resolve => { next = resolve }))
    const obsolete = oauth.generateAuthUrl()
    oauth.resetState()
    const current = oauth.generateAuthUrl()
    first({ auth_url: 'https://example.invalid/?state=old', session_id: 'old' })
    await expect(obsolete).resolves.toBe(false)
    expect(oauth.authUrl.value).toBe('')
    expect(oauth.sessionId.value).toBe('')
    expect(oauth.loading.value).toBe(true)
    next({ auth_url: 'https://example.invalid/?state=current', session_id: 'current' })
    await expect(current).resolves.toBe(true)
    expect(oauth.sessionId.value).toBe('current')
    expect(oauth.oauthState.value).toBe('current')
    expect(oauth.loading.value).toBe(false)
  })

  it('does not surface old errors or results after reset', async () => {
    showError.mockClear()
    const oauth = useOpenAIOAuth()
    vi.mocked(generateOpenAIAuthUrl).mockRejectedValueOnce(new Error('obsolete'))
    const generating = oauth.generateAuthUrl()
    oauth.resetState()
    await expect(generating).resolves.toBe(false)
    vi.mocked(exchangeOpenAICode).mockRejectedValueOnce(new Error('obsolete'))
    const failing = oauth.exchangeAuthCode('code', 'session', 'state')
    oauth.resetState()
    await expect(failing).resolves.toBeNull()
    vi.mocked(exchangeOpenAICode).mockResolvedValueOnce({ access_token: 'test-result' })
    const exchanging = oauth.exchangeAuthCode('code', 'session', 'state')
    oauth.resetState()
    await expect(exchanging).resolves.toBeNull()
    expect(showError).not.toHaveBeenCalled()
    expect(oauth.error.value).toBe('')
  })
})

describe('SIWC authorization', () => {
  beforeEach(() => {
    vi.mocked(generateOpenAIAuthUrl).mockReset()
    vi.mocked(exchangeOpenAICode).mockReset()
  })

  it('passes the selected protocol and preserves the dynamic credentials', async () => {
    vi.mocked(generateOpenAIAuthUrl).mockResolvedValueOnce({ auth_url: 'https://auth.openai.com/api/accounts/authorize?state=siwc-state', session_id: 'siwc-session', registration_id: 'registration-1' })
    const oauth = useOpenAIOAuth()
    await expect(oauth.generateAuthUrl(7, undefined, 'siwc', 123)).resolves.toBe(true)
    expect(generateOpenAIAuthUrl).toHaveBeenCalledWith({ proxy_id: 7, flow: 'siwc', account_id: 123 })
    expect(oauth.registrationId.value).toBe('registration-1')
    const callback = 'http://127.0.0.1:1455/auth/callback?code=code&state=siwc-state&client_id=oaiapp_issued'
    vi.mocked(exchangeOpenAICode).mockResolvedValueOnce({ access_token: 'at', refresh_token: 'rt', auth_mode: 'siwc', client_id: 'oaiapp_issued', scope: 'chatgpt.tokens.use.direct', device_id: 'device', siwc_subject: 'subject-1', host_id: 'host-1', earliest_refresh_at: '2026-12-24T20:00:00Z' })
    const token = await oauth.exchangeAuthCode(callback, oauth.sessionId.value, oauth.oauthState.value, 7)
    expect(exchangeOpenAICode).toHaveBeenLastCalledWith({ session_id: 'siwc-session', code: callback, state: 'siwc-state', proxy_id: 7 })
    expect(oauth.registrationId.value).toBe('registration-1')
    expect(oauth.buildCredentials(token!)).toMatchObject({ auth_mode: 'siwc', client_id: 'oaiapp_issued', device_id: 'device', scope: 'chatgpt.tokens.use.direct', siwc_subject: 'subject-1', siwc_host_id: 'host-1', earliest_refresh_at: '2026-12-24T20:00:00Z' })
  })

  it('reuses a pending registration only for the next SIWC URL request', async () => {
    vi.mocked(generateOpenAIAuthUrl)
      .mockResolvedValueOnce({ auth_url: 'https://auth.openai.com/siwc?state=first', session_id: 'first', registration_id: 'registration-retry' })
      .mockResolvedValueOnce({ auth_url: 'https://auth.openai.com/siwc?state=second', session_id: 'second' })
    const oauth = useOpenAIOAuth()

    await expect(oauth.generateAuthUrl(undefined, undefined, 'siwc')).resolves.toBe(true)
    await expect(oauth.generateAuthUrl(undefined, undefined, 'siwc')).resolves.toBe(true)

    expect(generateOpenAIAuthUrl).toHaveBeenNthCalledWith(1, { flow: 'siwc' })
    expect(generateOpenAIAuthUrl).toHaveBeenNthCalledWith(2, { flow: 'siwc', registration_id: 'registration-retry' })
    expect(oauth.registrationId.value).toBe('registration-retry')
  })

  it('keeps the same registration after exchange and URL failures', async () => {
    vi.mocked(generateOpenAIAuthUrl)
      .mockResolvedValueOnce({ auth_url: 'https://auth.openai.com/siwc?state=first', session_id: 'first', registration_id: 'registration-stable' })
      .mockRejectedValueOnce(new Error('temporary URL failure'))
      .mockResolvedValueOnce({ auth_url: 'https://auth.openai.com/siwc?state=third', session_id: 'third' })
    vi.mocked(exchangeOpenAICode).mockRejectedValueOnce(new Error('temporary exchange failure'))
    const oauth = useOpenAIOAuth()

    await expect(oauth.generateAuthUrl(undefined, undefined, 'siwc')).resolves.toBe(true)
    await expect(oauth.exchangeAuthCode('callback', 'first', 'first-state')).resolves.toBeNull()
    expect(oauth.registrationId.value).toBe('registration-stable')

    await expect(oauth.generateAuthUrl(undefined, undefined, 'siwc')).resolves.toBe(false)
    expect(oauth.registrationId.value).toBe('registration-stable')
    await expect(oauth.generateAuthUrl(undefined, undefined, 'siwc')).resolves.toBe(true)

    expect(generateOpenAIAuthUrl).toHaveBeenNthCalledWith(1, { flow: 'siwc' })
    expect(generateOpenAIAuthUrl).toHaveBeenNthCalledWith(2, { flow: 'siwc', registration_id: 'registration-stable' })
    expect(generateOpenAIAuthUrl).toHaveBeenNthCalledWith(3, { flow: 'siwc', registration_id: 'registration-stable' })
  })

  it('does not restore a registration after reset invalidates a late URL error', async () => {
    vi.mocked(generateOpenAIAuthUrl)
      .mockResolvedValueOnce({ auth_url: 'https://auth.openai.com/siwc?state=first', session_id: 'first', registration_id: 'registration-stale' })
    const oauth = useOpenAIOAuth()
    await expect(oauth.generateAuthUrl(undefined, undefined, 'siwc')).resolves.toBe(true)

    let rejectLate!: (reason?: unknown) => void
    vi.mocked(generateOpenAIAuthUrl).mockReturnValueOnce(new Promise((_resolve, reject) => { rejectLate = reject }))
    const pending = oauth.generateAuthUrl(undefined, undefined, 'siwc')
    oauth.resetState()
    rejectLate(new Error('late URL failure'))

    await expect(pending).resolves.toBe(false)
    expect(oauth.registrationId.value).toBe('')
    expect(oauth.error.value).toBe('')
  })
})

describe('useOpenAIOAuth.buildCredentials', () => {
  it('should keep client_id when token response contains it', () => {
    const oauth = useOpenAIOAuth()
    const creds = oauth.buildCredentials({
      access_token: 'at',
      refresh_token: 'rt',
      client_id: 'app_test_client',
      expires_at: 1700000000
    })

    expect(creds.client_id).toBe('app_test_client')
    expect(creds.access_token).toBe('at')
    expect(creds.refresh_token).toBe('rt')
  })

  it('should keep legacy behavior when client_id is missing', () => {
    const oauth = useOpenAIOAuth()
    const creds = oauth.buildCredentials({
      access_token: 'at',
      refresh_token: 'rt',
      expires_at: 1700000000
    })

    expect(Object.prototype.hasOwnProperty.call(creds, 'client_id')).toBe(false)
    expect(creds.access_token).toBe('at')
    expect(creds.refresh_token).toBe('rt')
  })

  it('should keep ChatGPT subscription expiration from token response', () => {
    const oauth = useOpenAIOAuth()
    const creds = oauth.buildCredentials({
      access_token: 'at',
      refresh_token: 'rt',
      expires_at: 1700000000,
      plan_type: 'team',
      subscription_expires_at: '2026-07-20T19:22:48+00:00'
    })

    expect(creds.plan_type).toBe('team')
    expect(creds.subscription_expires_at).toBe('2026-07-20T19:22:48+00:00')
  })
})

describe('useOpenAIOAuth.exchangeAuthCode', () => {
  it('rejects exchange when the selected proxy differs from the URL session', async () => {
    vi.mocked(generateOpenAIAuthUrl).mockResolvedValueOnce({
      auth_url: 'https://auth.openai.com/?state=state',
      session_id: 'session-id'
    })
    const oauth = useOpenAIOAuth()
    await expect(oauth.generateAuthUrl(7)).resolves.toBe(true)

    await expect(oauth.exchangeAuthCode('code', 'session-id', 'state', 8)).resolves.toBeNull()
    expect(exchangeOpenAICode).not.toHaveBeenCalled()
    expect(oauth.error.value).toBe('授权代理已变更，请重新生成授权链接。')
  })

  it('shows a clear proxy hint when code exchange fails without a proxy', async () => {
    vi.mocked(exchangeOpenAICode).mockRejectedValueOnce({
      status: 502,
      reason: 'OPENAI_OAUTH_PROXY_REQUIRED',
      message: 'OpenAI OAuth token exchange failed: no proxy is configured.'
    })
    const oauth = useOpenAIOAuth()

    const tokenInfo = await oauth.exchangeAuthCode('code', 'session-id', 'state')

    expect(tokenInfo).toBeNull()
    expect(oauth.error.value).toBe(
      '未设置代理，当前服务器无法直连 OpenAI，导致 OpenAI OAuth 请求失败。请先选择可访问 OpenAI 的代理后重试；如果授权码已失效，请重新生成授权链接。'
    )
  })
})
