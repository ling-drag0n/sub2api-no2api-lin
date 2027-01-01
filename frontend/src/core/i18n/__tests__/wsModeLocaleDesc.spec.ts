import { describe, expect, it } from 'vitest'

import en from '../locales/en/admin/accounts'
import zh from '../locales/zh/admin/accounts'

describe('OpenAI WS mode locale descriptions', () => {
  it('documents the global v2 router requirement for account WS modes', () => {
    expect(zh.accounts.openai.wsModeDesc).toContain('mode_router_v2_enabled')
    expect(zh.accounts.openai.wsModeDesc).toContain('http_bridge')
    expect(en.accounts.openai.wsModeDesc).toContain('mode_router_v2_enabled')
    expect(en.accounts.openai.wsModeDesc).toContain('http_bridge')
  })

  it('keeps the Codex prewarm label concise and explains the WebSocket quota limits', () => {
    expect(zh.accounts.openai.codexPrewarmContinuation).toBe('Codex 账号预热')
    expect(en.accounts.openai.codexPrewarmContinuation).toBe('Codex account prewarm')
    for (const locale of [zh, en]) {
      const description = locale.accounts.openai.codexPrewarmContinuationDesc
      expect(description).toContain('WebSocket')
      expect(description).toContain('429')
      expect(description).toContain('5h/7d')
    }
  })
})
