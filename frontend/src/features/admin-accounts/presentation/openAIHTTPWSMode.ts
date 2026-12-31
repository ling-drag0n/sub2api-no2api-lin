export type OpenAIHTTPWSMode = 'off' | 'first_turn' | 'full_session'

export function readOpenAIHTTPWSMode(extra: Record<string, unknown> | null | undefined, allowLegacy = true): OpenAIHTTPWSMode {
  if (extra && Object.prototype.hasOwnProperty.call(extra, 'openai_http_ws_session_mode')) {
    const mode = typeof extra.openai_http_ws_session_mode === 'string'
      ? extra.openai_http_ws_session_mode.trim().toLowerCase()
      : ''
    return mode === 'first_turn' || mode === 'full_session' ? mode : 'off'
  }
  return allowLegacy && extra?.openai_oauth_ws_sse_acceleration === true ? 'first_turn' : 'off'
}

export function openAIHTTPWSModeOptions(t: (key: string) => string) {
  return [
    { value: 'off', label: t('admin.accounts.openai.httpWSModeOff') },
    { value: 'first_turn', label: t('admin.accounts.openai.httpWSModeFirstTurn') },
    { value: 'full_session', label: t('admin.accounts.openai.httpWSModeFullSession') },
  ]
}
