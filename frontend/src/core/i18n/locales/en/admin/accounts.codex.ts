export default {
  flattenNamespaces: 'Flatten Codex namespace tools',
  flattenNamespacesDesc:
    'OAuth compatibility switch for relays that reject namespace tools. Disabled by default so native Codex requests preserve namespace declarations; compact requests always use flattened tools.',
  codexFingerprintMode: 'Codex fingerprint convergence',
  codexFingerprintModeDesc:
    'Applies to OpenAI OAuth accounts. Newly created accounts default to Off; existing accounts keep their saved mode.',
  codexFingerprintModeOff: 'Off (standard session isolation)',
  codexFingerprintModeDevice: 'Device only',
  codexFingerprintModeSession: 'Device and session',
  codexFingerprintModeFull: 'Device, session, and thread',
  codexPrewarmContinuation: 'Codex account prewarm',
  codexPrewarmContinuationDesc:
    'Sends a prewarm frame before supported WebSocket requests; 429 rate limits and 5h/7d quota pauses still apply.',
  codexThinkingTagNormalization: 'Normalize Codex thinking tags',
  codexThinkingTagNormalizationDesc:
    'For OpenAI API-key Responses fallback, convert a leading <thinking>...</thinking> block into a Codex reasoning item. Disabled by default.',
}
