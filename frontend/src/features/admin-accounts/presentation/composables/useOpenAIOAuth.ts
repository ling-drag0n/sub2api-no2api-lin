import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/core/stores/appStore'
import {
  exchangeOpenAICode,
  generateOpenAIAuthUrl,
  refreshOpenAIToken
} from '@/features/admin-accounts/data/datasources/adminAccountOAuthActions'
import type {
  OpenAIAuthUrlRequest,
  OpenAITokenInfo
} from '@/features/admin-accounts/data/datasources/adminAccountOAuthActions'
import { extractApiErrorMessage, extractI18nErrorMessage } from '@/core/utils/apiError'

export type { OpenAITokenInfo } from '@/features/admin-accounts/data/datasources/adminAccountOAuthActions'

export type OpenAIOAuthPlatform = 'openai'

export function useOpenAIOAuth() {
  const appStore = useAppStore()
  const { t } = useI18n()
  // State
  const authUrl = ref('')
  const sessionId = ref('')
  const registrationId = ref('')
  const sessionProxyId = ref<number | null>(null)
  const oauthState = ref('')
  const loading = ref(false)
  const error = ref('')
  // 重置或重新申请授权链接后，上一次手动授权的异步响应不再属于当前页面。
  let manualVersion = 0

  // Reset state
  const resetState = () => {
    manualVersion++
    authUrl.value = ''
    sessionId.value = ''
    registrationId.value = ''
    sessionProxyId.value = null
    oauthState.value = ''
    loading.value = false
    error.value = ''
  }

  // Generate auth URL for OpenAI OAuth
  const generateAuthUrl = async (
    proxyId?: number | null,
    redirectUri?: string,
    flow?: 'codex' | 'siwc',
    accountId?: number | null,
    issuedRegistrationId?: string | null
  ): Promise<boolean> => {
    const version = ++manualVersion
    // SIWC exchange failures can be retried against the same server-owned
    // pending registration. Capture it before clearing the visible request.
    const retryRegistrationId = registrationId.value
    loading.value = true
    authUrl.value = ''
    sessionId.value = ''
    registrationId.value = ''
    oauthState.value = ''
    error.value = ''

    try {
      const payload: OpenAIAuthUrlRequest = {}
      if (flow) payload.flow = flow
      if (proxyId) {
        payload.proxy_id = proxyId
      }
      if (redirectUri) {
        payload.redirect_uri = redirectUri
      }
      if (flow === 'siwc') {
        if (accountId) {
          payload.account_id = accountId
        }
        const registration = issuedRegistrationId ?? retryRegistrationId
        if (registration) {
          payload.registration_id = registration
        }
      }

      const response = await generateOpenAIAuthUrl(payload)
      if (version !== manualVersion) return false
      authUrl.value = response.auth_url
      sessionId.value = response.session_id
      registrationId.value = flow === 'siwc'
        ? (response.registration_id || retryRegistrationId)
        : ''
      sessionProxyId.value = proxyId ?? null
      try {
        const parsed = new URL(response.auth_url)
        oauthState.value = parsed.searchParams.get('state') || ''
      } catch {
        oauthState.value = ''
      }
      return true
    } catch (err: any) {
      if (version !== manualVersion) return false
      // Keep a failed SIWC URL request retryable. The registration belongs to
      // this still-current request; resetState() or a newer request has
      // already returned above and must never be resurrected here.
      if (flow === 'siwc') {
        registrationId.value = issuedRegistrationId ?? retryRegistrationId ?? ''
      }
      error.value = extractApiErrorMessage(err, t('admin.accounts.oauth.openai.failedToGenerateUrl'))
      appStore.showError(error.value)
      return false
    } finally {
      if (version === manualVersion) loading.value = false
    }
  }

  // Exchange auth code for tokens
  const exchangeAuthCode = async (
    code: string,
    currentSessionId: string,
    state: string,
    proxyId?: number | null
  ): Promise<OpenAITokenInfo | null> => {
    if (!code.trim() || !currentSessionId || !state.trim()) {
      error.value = 'Missing auth code, session ID, or state'
      return null
    }

    const version = ++manualVersion
    if ((proxyId ?? null) !== sessionProxyId.value) {
      error.value = t('admin.accounts.oauth.openai.proxyChanged')
      appStore.showError(error.value)
      return null
    }
    loading.value = true
    error.value = ''

    try {
      const payload: { session_id: string; code: string; state: string; proxy_id?: number } = {
        session_id: currentSessionId,
        code: code.trim(),
        state: state.trim()
      }
      if (proxyId) {
        payload.proxy_id = proxyId
      }

      const tokenInfo = await exchangeOpenAICode(payload)
      if (version !== manualVersion) return null
      // Keep the server-owned registration until the caller resets after the
      // account is successfully created. A failed create can then retry the
      // same issued client binding instead of starting a new registration.
      return tokenInfo
    } catch (err: any) {
      if (version !== manualVersion) return null
      error.value = extractI18nErrorMessage(
        err,
        t,
        'admin.accounts.oauth.openai.errors',
        t('admin.accounts.oauth.openai.failedToExchangeCode')
      )
      appStore.showError(error.value)
      return null
    } finally {
      if (version === manualVersion) loading.value = false
    }
  }

  // Validate refresh token and get full token info
  // clientId: 指定 OAuth client_id（用于第三方渠道获取的 RT，如 app_LlGpXReQgckcGGUo2JrYvtJK）
  const validateRefreshToken = async (
    refreshToken: string,
    proxyId?: number | null,
    clientId?: string
  ): Promise<OpenAITokenInfo | null> => {
    if (!refreshToken.trim()) {
      error.value = 'Missing refresh token'
      return null
    }

    loading.value = true
    error.value = ''

    try {
      // Use dedicated refresh-token endpoint
      const tokenInfo = await refreshOpenAIToken(
        refreshToken.trim(),
        proxyId,
        '/admin/openai/refresh-token',
        clientId
      )
      return tokenInfo as OpenAITokenInfo
    } catch (err: any) {
      error.value = extractI18nErrorMessage(
        err,
        t,
        'admin.accounts.oauth.openai.errors',
        t('admin.accounts.oauth.openai.failedToValidateRT')
      )
      appStore.showError(error.value)
      return null
    } finally {
      loading.value = false
    }
  }

  // Build credentials for OpenAI OAuth account (aligned with backend BuildAccountCredentials)
  const buildCredentials = (tokenInfo: OpenAITokenInfo): Record<string, unknown> => {
    const creds: Record<string, unknown> = {
      access_token: tokenInfo.access_token,
      expires_at: tokenInfo.expires_at
    }

    // 仅在返回了新的 refresh_token 时才写入，防止用空值覆盖已有令牌
    if (tokenInfo.refresh_token) {
      creds.refresh_token = tokenInfo.refresh_token
    }
    if (tokenInfo.id_token) {
      creds.id_token = tokenInfo.id_token
    }
    if (tokenInfo.email) {
      creds.email = tokenInfo.email
    }
    if (tokenInfo.chatgpt_account_id) {
      creds.chatgpt_account_id = tokenInfo.chatgpt_account_id
    }
    if (tokenInfo.chatgpt_user_id) {
      creds.chatgpt_user_id = tokenInfo.chatgpt_user_id
    }
    if (tokenInfo.organization_id) {
      creds.organization_id = tokenInfo.organization_id
    }
    if (tokenInfo.plan_type) {
      creds.plan_type = tokenInfo.plan_type
    }
    if (tokenInfo.subscription_expires_at) {
      creds.subscription_expires_at = tokenInfo.subscription_expires_at
    }
    if (tokenInfo.client_id) {
      creds.client_id = tokenInfo.client_id
    }
    if (tokenInfo.auth_mode === 'siwc') {
      creds.auth_mode = tokenInfo.auth_mode
      if (tokenInfo.scope) creds.scope = tokenInfo.scope
      if (tokenInfo.device_id) creds.device_id = tokenInfo.device_id
      if (tokenInfo.siwc_subject) creds.siwc_subject = tokenInfo.siwc_subject
      if (tokenInfo.host_id) creds.siwc_host_id = tokenInfo.host_id
      if (tokenInfo.earliest_refresh_at) creds.earliest_refresh_at = tokenInfo.earliest_refresh_at
      if (tokenInfo.siwc_registration_id) creds.siwc_registration_id = tokenInfo.siwc_registration_id
    }

    return creds
  }

  // Build extra info from token response
  const buildExtraInfo = (tokenInfo: OpenAITokenInfo): Record<string, string> | undefined => {
    const extra: Record<string, string> = {}
    if (tokenInfo.email) {
      extra.email = tokenInfo.email
    }
    if (tokenInfo.name) {
      extra.name = tokenInfo.name
    }
    if (tokenInfo.privacy_mode) {
      extra.privacy_mode = tokenInfo.privacy_mode
    }
    return Object.keys(extra).length > 0 ? extra : undefined
  }

  return {
    // State
    authUrl,
    sessionId,
    registrationId,
    sessionProxyId,
    oauthState,
    loading,
    error,
    // Methods
    resetState,
    generateAuthUrl,
    exchangeAuthCode,
    validateRefreshToken,
    buildCredentials,
    buildExtraInfo
  }
}
