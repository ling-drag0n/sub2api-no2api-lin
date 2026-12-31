<template>
  <section class="card" data-settings-section="gateway-openai-ws-ingress" data-testid="openai-ws-ingress-settings">
    <div class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <h2 id="openai-ws-ingress-title" class="text-lg font-semibold text-gray-900 dark:text-white">
        {{ t('admin.settings.gatewayForwarding.wsIngress.title') }}
      </h2>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        {{ t('admin.settings.gatewayForwarding.wsIngress.description') }}
      </p>
    </div>
    <div class="space-y-5 p-6">
      <p v-if="state === 'loading'" class="text-sm text-gray-500" data-testid="openai-ws-ingress-loading">
        {{ t('common.loading') }}
      </p>
      <div v-else-if="state === 'loadFailed'" class="space-y-3" role="alert">
        <p class="text-sm text-red-600 dark:text-red-400">{{ t('admin.settings.gatewayForwarding.wsIngress.loadFailed') }}</p>
        <button type="button" class="btn btn-secondary btn-sm" data-testid="openai-ws-ingress-retry" @click="load">
          {{ t('common.refresh') }}
        </button>
      </div>
      <template v-else>
        <fieldset aria-labelledby="openai-ws-ingress-title" class="grid gap-3 lg:grid-cols-3" :disabled="state === 'saving'">
          <label
            v-for="mode in modes"
            :key="mode"
            :data-testid="`openai-ws-ingress-mode-${mode}`"
            class="cursor-pointer rounded-lg border p-4 transition-colors focus-within:ring-2 focus-within:ring-primary-500"
            :class="selected === mode
              ? 'border-primary-500 bg-primary-50 dark:border-primary-400 dark:bg-primary-900/20'
              : 'border-gray-200 hover:border-primary-300 dark:border-dark-700 dark:hover:border-primary-500'"
          >
            <input v-model="selected" class="sr-only" type="radio" name="openai-ws-ingress-mode" :value="mode" @change="state = 'ready'" />
            <span class="block text-sm font-medium text-gray-900 dark:text-white">{{ t(`admin.settings.gatewayForwarding.wsIngress.${mode}.title`) }}</span>
            <span class="mt-1 block text-sm text-gray-500 dark:text-gray-400">{{ t(`admin.settings.gatewayForwarding.wsIngress.${mode}.description`) }}</span>
          </label>
        </fieldset>
        <p v-if="state === 'mismatch'" role="status" class="text-sm text-amber-600 dark:text-amber-400">
          {{ t('admin.settings.gatewayForwarding.wsIngress.mismatch') }}
        </p>
        <p v-else-if="state === 'saved'" role="status" class="text-sm text-green-600 dark:text-green-400">
          {{ t('admin.settings.gatewayForwarding.wsIngress.saved') }}
        </p>
        <p v-else-if="state === 'saveFailed'" role="alert" class="text-sm text-red-600 dark:text-red-400">
          {{ t('admin.settings.gatewayForwarding.wsIngress.saveFailed') }}
        </p>
        <div class="flex justify-end border-t border-gray-100 pt-4 dark:border-dark-700">
          <button
            type="button"
            class="btn btn-primary btn-sm"
            data-testid="openai-ws-ingress-save"
            :disabled="state === 'saving' || selected === loaded"
            @click="save"
          >
            {{ state === 'saving' ? t('common.saving') : t('common.save') }}
          </button>
        </div>
      </template>
    </div>
  </section>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getOpenAIWebSocketIngressSettings } from '@/features/admin-settings/data/datasources/adminSettingsQueries'
import { updateOpenAIWebSocketIngressSettings } from '@/features/admin-settings/data/datasources/adminSettingsActions'
import type { OpenAIWebSocketIngressMode, OpenAIWebSocketIngressSettings } from '@/features/admin-settings/data/dtos/adminSettingsDtos'

const { t } = useI18n()
const modes = ['auto', 'enabled', 'disabled'] as const
const state = ref<'loading' | 'loadFailed' | 'ready' | 'saving' | 'saved' | 'mismatch' | 'saveFailed'>('loading')
const selected = ref<OpenAIWebSocketIngressMode>('auto')
const loaded = ref<OpenAIWebSocketIngressMode>('auto')

function apply({ mode, enabled }: OpenAIWebSocketIngressSettings) {
  loaded.value = mode && modes.includes(mode) ? mode : enabled === false ? 'disabled' : 'auto'
  selected.value = loaded.value
}

async function load() {
  state.value = 'loading'
  try {
    apply(await getOpenAIWebSocketIngressSettings())
    state.value = 'ready'
  } catch {
    state.value = 'loadFailed'
  }
}

async function save() {
  if (state.value === 'saving' || selected.value === loaded.value) return
  const mode = selected.value
  state.value = 'saving'
  try {
    apply(await updateOpenAIWebSocketIngressSettings({ mode }))
    state.value = loaded.value === mode ? 'saved' : 'mismatch'
  } catch {
    state.value = 'saveFailed'
  }
}

onMounted(load)
</script>
