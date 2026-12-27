<template>
  <!-- OpenAI OAuth WS mode -->
  <div v-if="props.showWs" class="border-t border-gray-200 pt-4 dark:border-dark-600">
    <div class="mb-3 flex items-center justify-between">
      <label
        id="bulk-edit-openai-ws-mode-label"
        class="input-label mb-0"
        for="bulk-edit-openai-ws-mode-enabled"
      >
        {{ t('admin.accounts.openai.wsMode') }}
      </label>
      <input
        v-model="enableWS"
        id="bulk-edit-openai-ws-mode-enabled"
        type="checkbox"
        aria-controls="bulk-edit-openai-ws-mode"
        class="rounded border-gray-300 text-primary-600 focus:ring-primary-500"
      />
    </div>
    <div
      id="bulk-edit-openai-ws-mode"
      :class="!enableWS && 'pointer-events-none opacity-50'"
    >
      <p class="mb-3 text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.accounts.openai.wsModeDesc') }}
      </p>
      <p class="mb-3 text-xs text-gray-500 dark:text-gray-400">
        {{ t(props.wsModeConcurrencyHintKey) }}
      </p>
      <Select
        v-model="wsMode"
        data-testid="bulk-edit-openai-ws-mode-select"
        :options="props.wsModeOptions"
        aria-labelledby="bulk-edit-openai-ws-mode-label"
      />
    </div>
  </div>

  <!-- SIWC subagent plaintext compatibility (only effective for auth_mode=siwc) -->
  <div v-if="props.siwcEligible" class="border-t border-gray-200 pt-4 dark:border-dark-600">
    <div class="mb-3 flex items-center justify-between gap-4">
      <div class="flex-1">
        <label
          id="bulk-edit-openai-siwc-agent-plaintext-compat-label"
          class="input-label mb-0"
          for="bulk-edit-openai-siwc-agent-plaintext-compat-enabled"
        >
          {{ t('admin.accounts.openai.siwcAgentPlaintextCompat') }}
        </label>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.openai.siwcAgentPlaintextCompatDesc') }}
        </p>
      </div>
      <input
        v-model="enableSIWC"
        id="bulk-edit-openai-siwc-agent-plaintext-compat-enabled"
        type="checkbox"
        aria-controls="bulk-edit-openai-siwc-agent-plaintext-compat"
        class="rounded border-gray-300 text-primary-600 focus:ring-primary-500"
      />
    </div>
    <label
      v-if="enableSIWC"
      id="bulk-edit-openai-siwc-agent-plaintext-compat"
      class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-200"
    >
      <input
        v-model="siwcEnabled"
        type="checkbox"
        data-testid="bulk-edit-openai-siwc-agent-plaintext-compat-toggle"
        class="rounded border-gray-300 text-primary-600 focus:ring-primary-500"
      />
      {{ t('admin.accounts.openai.siwcAgentPlaintextCompat') }}
    </label>
  </div>
</template>

<script setup lang="ts">
import { watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/common/widgets/forms/Select.vue'
import type { OpenAIWSMode } from '@/core/utils/openaiWsMode'

const enableWS = defineModel<boolean>('enableWs', { required: true })
const wsMode = defineModel<OpenAIWSMode>('wsMode', { required: true })
const enableSIWC = defineModel<boolean>('enableSiwc', { required: true })
const siwcEnabled = defineModel<boolean>('siwcEnabled', { required: true })
const { t } = useI18n()
const props = defineProps<{
  showWs: boolean
  wsModeOptions: Array<{ value: string; label: string }>
  wsModeConcurrencyHintKey: string
  siwcEligible: boolean
  show: boolean
}>()

watch(
  () => [props.show, props.siwcEligible] as const,
  ([show, eligible]) => {
    if (!show || !eligible) {
      enableSIWC.value = false
      siwcEnabled.value = false
    }
  },
)
</script>
