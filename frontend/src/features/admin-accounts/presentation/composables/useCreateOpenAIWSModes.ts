import { computed, ref, type Ref } from 'vue'
import {
  OPENAI_WS_MODE_CTX_POOL,
  OPENAI_WS_MODE_OFF,
  resolveOpenAIWSModeConcurrencyHintKey,
  type OpenAIWSMode,
} from '@/core/utils/openaiWsMode'
import type { OpenAIHTTPWSMode } from '../openAIHTTPWSMode'

export function useCreateOpenAIWSModes(category: Ref<string>, inputMethod: () => string | undefined) {
  // 区分未操作和显式选择（包括关闭），避免重复导入覆盖已有账号。
  const oauth = ref<OpenAIWSMode>()
  const apiKey = ref<OpenAIWSMode>()
  const http = ref<OpenAIHTTPWSMode>()
  const clientMode = computed({
    get: () => {
      if (category.value === 'apikey') return apiKey.value ?? OPENAI_WS_MODE_CTX_POOL
      const method = inputMethod()
      const special = method === 'siwc' || method === 'agent_identity' || method === 'codex_pat'
      return oauth.value ?? (special ? OPENAI_WS_MODE_OFF : OPENAI_WS_MODE_CTX_POOL)
    },
    set: (mode: OpenAIWSMode) => {
      if (category.value === 'apikey') apiKey.value = mode
      else oauth.value = mode
    },
  })
  const httpMode = computed({
    get: () => http.value ?? 'off',
    set: (mode: OpenAIHTTPWSMode) => { http.value = mode },
  })

  function keepExplicitOverrides(extra: Record<string, unknown>) {
    if (inputMethod() === 'codex_pat') return // PAT 走单独创建接口，不更新存量账号。
    if (oauth.value === undefined) {
      delete extra.openai_oauth_responses_websockets_v2_mode
      delete extra.openai_oauth_responses_websockets_v2_enabled
    }
    if (http.value === undefined) delete extra.openai_http_ws_session_mode
  }

  function reset() {
    oauth.value = undefined
    apiKey.value = undefined
    http.value = undefined
  }

  return {
    openaiResponsesWebSocketV2Mode: clientMode,
    openaiHTTPWSMode: httpMode,
    openAIWSModeConcurrencyHintKey: computed(() => resolveOpenAIWSModeConcurrencyHintKey(clientMode.value)),
    keepExplicitOverrides,
    reset,
  }
}
