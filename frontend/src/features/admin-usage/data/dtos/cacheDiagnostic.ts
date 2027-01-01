export type CacheRoute = 'native_chat' | 'native_responses' | 'siwc_chat' | 'siwc_responses'
export type CacheTransport = 'http_http' | 'http_ws' | 'ws_ws' | 'ws_http'
type CacheState = 'hit' | 'zero' | 'absent'
export type CacheField = 'account' | 'session' | 'key' | 'model' | 'tools' | 'prefix' | 'transport'

export interface CacheDiagnostic {
  state: CacheState
  route: CacheRoute
  transport?: CacheTransport
  completed_at?: string
  previous?: {
    completed_at: string
    account_id: number
    total_input: number
    cache_read: number
    state: CacheState
    model: string
    transport?: CacheTransport
  }
  changed?: CacheField[]
  unchanged?: CacheField[]
}
