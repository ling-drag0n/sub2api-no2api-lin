<template>
  <div class="space-y-4">
    <div class="grid gap-4 sm:grid-cols-2">
      <label class="flex items-center gap-2 text-sm">
        <input v-model="draft.enabled" type="checkbox" class="checkbox" />
        {{ t('admin.authorizationGuard.enabled') }}
      </label>
      <label class="flex items-center gap-2 text-sm">
        <input v-model="draft.auto_recover" type="checkbox" class="checkbox" />
        {{ t('admin.authorizationGuard.autoRecover') }}
      </label>
      <label class="flex items-center gap-2 text-sm sm:col-span-2">
        <input v-model="draft.inspection_enabled" type="checkbox" class="checkbox" />
        {{ t('admin.authorizationGuard.inspectionEnabled') }}
      </label>
    </div>

    <div>
      <label class="input-label" for="authorization-guard-endpoint-url">{{ t('admin.authorizationGuard.endpointURL') }}</label>
      <input id="authorization-guard-endpoint-url" v-model="draft.endpoint_url" class="input font-mono" placeholder="https://subconvert.example.com/api/v1/relogin" autocomplete="off" />
      <p class="input-hint">{{ t('admin.authorizationGuard.endpointURLHint') }}</p>
    </div>
    <div>
      <label class="input-label" for="authorization-guard-service-key">{{ t('admin.authorizationGuard.serviceKey') }}</label>
      <input id="authorization-guard-service-key" v-model="key" type="password" class="input font-mono" :placeholder="settings?.has_key ? t('admin.authorizationGuard.keyPreserved') : t('admin.authorizationGuard.serviceKeyPlaceholder')" autocomplete="new-password" />
      <label class="mt-2 flex items-center gap-2 text-xs">
        <input v-model="clearKey" type="checkbox" class="checkbox" />
        {{ t('admin.authorizationGuard.clearKey') }}
      </label>
    </div>
    <div class="grid gap-4 sm:grid-cols-3">
      <label>
        <span class="input-label">{{ t('admin.authorizationGuard.intervalMinutes') }}</span>
        <input v-model.number="draft.interval_minutes" type="number" min="1" max="1440" class="input" />
      </label>
      <label>
        <span class="input-label">{{ t('admin.authorizationGuard.concurrency') }}</span>
        <input v-model.number="draft.concurrency" type="number" min="1" max="5" class="input" />
      </label>
      <label>
        <span class="input-label">{{ t('admin.authorizationGuard.maxAttempts') }}</span>
        <input v-model.number="draft.max_attempts" type="number" min="1" max="5" class="input" />
      </label>
    </div>

    <div class="flex flex-wrap gap-2">
      <button type="button" class="btn btn-primary" :disabled="saving" @click="save">
        {{ saving ? t('common.saving') : t('common.save') }}
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type {
  AuthorizationGuardSettings,
  AuthorizationGuardSettingsUpdate,
} from '../../data/datasources/authorizationGuardQueries'

const props = defineProps<{
  settings: AuthorizationGuardSettings | null
  saving: boolean
}>()
const emit = defineEmits<{
  save: [input: AuthorizationGuardSettingsUpdate]
}>()
const { t } = useI18n()
const key = ref('')
const clearKey = ref(false)
const draft = reactive<AuthorizationGuardSettings>({
  version: 1, enabled: false, endpoint_url: '', allow_private: false,
  auto_recover: true, inspection_enabled: false, interval_minutes: 30, concurrency: 2,
  max_attempts: 3, has_key: false, encryption_ready: false,
})

watch(() => props.settings, value => {
  if (!value) return
  Object.assign(draft, value)
  key.value = ''
  clearKey.value = false
}, { immediate: true })

function save() {
  emit('save', {
    ...draft,
    key: key.value || undefined,
    clear_key: clearKey.value,
  })
}
</script>
