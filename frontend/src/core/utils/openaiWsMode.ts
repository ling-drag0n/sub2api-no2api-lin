export const OPENAI_WS_MODE_OFF = 'off'
export const OPENAI_WS_MODE_CTX_POOL = 'ctx_pool'
export const OPENAI_WS_MODE_PASSTHROUGH = 'passthrough'
export const OPENAI_WS_MODE_HTTP_BRIDGE = 'http_bridge'

export type OpenAIWSMode =
  | typeof OPENAI_WS_MODE_OFF
  | typeof OPENAI_WS_MODE_CTX_POOL
  | typeof OPENAI_WS_MODE_PASSTHROUGH
  | typeof OPENAI_WS_MODE_HTTP_BRIDGE

const OPENAI_WS_MODES = new Set<OpenAIWSMode>([
  OPENAI_WS_MODE_OFF,
  OPENAI_WS_MODE_CTX_POOL,
  OPENAI_WS_MODE_PASSTHROUGH,
  OPENAI_WS_MODE_HTTP_BRIDGE
])

// 仅用于编辑已有账号；继承表示未覆盖网关设置，不是协议枚举值。
export type OpenAIWSModeSelection = OpenAIWSMode | 'inherit'

export const normalizeOpenAIWSMode = (mode: unknown): OpenAIWSMode | null => {
  if (typeof mode !== 'string') return null
  const normalized = mode.trim().toLowerCase()
  if (normalized === 'shared' || normalized === 'dedicated') {
    return OPENAI_WS_MODE_CTX_POOL
  }
  if (OPENAI_WS_MODES.has(normalized as OpenAIWSMode)) {
    return normalized as OpenAIWSMode
  }
  return null
}

export const openAIWSModeFromEnabled = (enabled: unknown): OpenAIWSMode | null => {
  if (typeof enabled !== 'boolean') return null
  return enabled ? OPENAI_WS_MODE_CTX_POOL : OPENAI_WS_MODE_OFF
}

export const isOpenAIWSModeEnabled = (mode: OpenAIWSMode): boolean => {
  return mode !== OPENAI_WS_MODE_OFF
}

export const resolveOpenAIWSModeConcurrencyHintKey = (
  mode: OpenAIWSModeSelection
) => {
  if (mode === OPENAI_WS_MODE_HTTP_BRIDGE) return 'admin.accounts.openai.wsModeHttpBridgeHint'
  if (mode === OPENAI_WS_MODE_PASSTHROUGH) {
    return 'admin.accounts.openai.wsModePassthroughHint'
  }
  return 'admin.accounts.openai.wsModeConcurrencyHint'
}

const wsModePrefix = (type: string) =>
  type === 'apikey' ? 'openai_apikey_responses_websockets_v2' : 'openai_oauth_responses_websockets_v2'

export const resolveOpenAIWSModeFromExtra = (
  extra: Record<string, unknown> | null | undefined,
  type: string
): OpenAIWSModeSelection => {
  const prefix = wsModePrefix(type)
  return normalizeOpenAIWSMode(extra?.[`${prefix}_mode`])
    ?? openAIWSModeFromEnabled(extra?.[`${prefix}_enabled`])
    ?? openAIWSModeFromEnabled(extra?.responses_websockets_v2_enabled)
    ?? openAIWSModeFromEnabled(extra?.openai_ws_enabled)
    ?? 'inherit'
}

export function updateOpenAIWSMode(
  extra: Record<string, unknown>, type: string, mode: OpenAIWSModeSelection
) {
  if (mode === resolveOpenAIWSModeFromExtra(extra, type)) return
  const prefix = wsModePrefix(type)
  if (mode === 'inherit') {
    delete extra[`${prefix}_mode`]
    delete extra[`${prefix}_enabled`]
  } else {
    extra[`${prefix}_mode`] = mode
    extra[`${prefix}_enabled`] = isOpenAIWSModeEnabled(mode)
  }
  delete extra.responses_websockets_v2_enabled
  delete extra.openai_ws_enabled
}
