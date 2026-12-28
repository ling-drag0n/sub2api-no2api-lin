import { describe, expect, it } from 'vitest'
import { readOpenAIHTTPWSMode } from '../presentation/openAIHTTPWSMode'

describe('readOpenAIHTTPWSMode', () => {
  it('keeps existing accounts off or first-turn only', () => {
    expect(readOpenAIHTTPWSMode(undefined)).toBe('off')
    expect(readOpenAIHTTPWSMode({ openai_oauth_ws_sse_acceleration: true })).toBe('first_turn')
  })

  it('uses the explicit mode before the legacy flag', () => {
    expect(readOpenAIHTTPWSMode({ openai_http_ws_session_mode: 'full_session' })).toBe('full_session')
    expect(readOpenAIHTTPWSMode({ openai_http_ws_session_mode: 'off', openai_oauth_ws_sse_acceleration: true })).toBe('off')
    expect(readOpenAIHTTPWSMode({ openai_http_ws_session_mode: ' FULL_SESSION ' })).toBe('full_session')
    expect(readOpenAIHTTPWSMode({ openai_http_ws_session_mode: 'invalid', openai_oauth_ws_sse_acceleration: true })).toBe('off')
    expect(readOpenAIHTTPWSMode({ openai_http_ws_session_mode: true, openai_oauth_ws_sse_acceleration: true })).toBe('off')
  })
})
