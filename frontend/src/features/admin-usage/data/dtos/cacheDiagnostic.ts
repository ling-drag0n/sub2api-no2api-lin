export type CacheRoute = 'native_chat' | 'native_responses' | 'siwc_chat' | 'siwc_responses'
export type CacheTransport = 'http_http' | 'http_ws' | 'ws_ws' | 'ws_http'
export type CacheKeySource = 'client' | 'derived' | 'none' | 'empty' | 'unknown'
export type CacheMode = 'full' | 'delta' | 'explicit' | 'prewarm'
export type CacheConversation = 'identified' | 'unidentified'
type CacheState = 'hit' | 'zero' | 'absent'
export type CacheField =
  | 'account' | 'route' | 'session' | 'key' | 'model' | 'tools' | 'prefix' | 'transport'
  | 'client_key' | 'client_prefix' | 'client_tools' | 'client_instructions'
  | 'instructions' | 'mode' | 'key_source' | 'service_tier' | 'reasoning_effort' | 'format'

export interface CacheDiagnostic {
  state: CacheState
  route: CacheRoute
  transport?: CacheTransport
  completed_at?: string
  identified?: boolean
  client_key_present?: boolean
  key_source?: CacheKeySource
  session_present?: boolean
  affinity_source?: 'header' | 'codex_conversation' | 'claude_metadata' | 'prompt_cache_key' | 'content' | 'none'
  sticky_hit?: 'session' | 'previous' | 'none'
  account_switches?: number
  dispatch_attempts?: number
  mode?: CacheMode
  plan?: string
  ws_fallback?: 'size' | 'handshake' | 'transport' | 'other'
  connection_reused?: boolean
  upstream?: {
    type: 'cache_hit' | 'cache_miss' | 'comparison_response_not_found' | 'unavailable'
    reason?: string
    cache_missed_tokens?: number
    comparison_reusable_tokens?: number
  }
  previous?: {
    completed_at: string
    account_id: number
    total_input: number
    cache_read: number
    state: CacheState
    model: string
    route?: CacheRoute
    transport?: CacheTransport
    mode?: CacheMode
    key_source?: CacheKeySource
    service_tier?: string
    reasoning_effort?: string
  }
  changed?: CacheField[]
  unchanged?: CacheField[]
}
