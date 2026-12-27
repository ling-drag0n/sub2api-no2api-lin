<template>
  <div class="space-y-4">
    <div>
      <label class="input-label" for="authorization-guard-import-text">{{ t('admin.authorizationGuard.importText') }}</label>
      <textarea
        id="authorization-guard-import-text"
        v-model="rawText"
        rows="7"
        class="input min-h-36 font-mono text-xs"
        :placeholder="t('admin.authorizationGuard.importPlaceholder')"
        autocomplete="off"
        spellcheck="false"
        :disabled="submitting"
      />
      <p class="input-hint">{{ t('admin.authorizationGuard.importHint') }}</p>
    </div>

    <div v-if="parseResult.entries.length || parseResult.errors.length" class="rounded-lg border p-3 text-xs">
      <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
        <span class="font-medium text-emerald-700 dark:text-emerald-300">
          {{ t('admin.authorizationGuard.validLines', { count: parseResult.entries.length }) }}
        </span>
        <span v-if="parseResult.errors.length" class="font-medium text-red-700 dark:text-red-300">
          {{ t('admin.authorizationGuard.invalidLines', { count: parseResult.errors.length }) }}
        </span>
      </div>
      <p v-if="parseResult.errors.length" class="mt-1 text-red-600 dark:text-red-400">
        {{ t('admin.authorizationGuard.invalidLineHint', { lines: parseResult.errors.map(item => item.line).join(', ') }) }}
      </p>
    </div>

    <div class="grid gap-3 sm:grid-cols-2">
      <div>
        <label class="input-label" for="authorization-guard-import-name">{{ t('admin.authorizationGuard.importName') }}</label>
        <input id="authorization-guard-import-name" v-model="name" class="input" :placeholder="t('admin.authorizationGuard.importNamePlaceholder')" autocomplete="off" :disabled="submitting" />
      </div>
      <div>
        <label class="input-label" for="authorization-guard-import-account-id">{{ t('admin.authorizationGuard.bindAccount') }}</label>
        <input id="authorization-guard-import-account-id" v-model="accountID" class="input" inputmode="numeric" :placeholder="t('admin.authorizationGuard.bindAccountPlaceholder')" autocomplete="off" :disabled="submitting" />
      </div>
      <div class="sm:col-span-2">
        <label class="input-label" for="authorization-guard-import-workspace">{{ t('admin.authorizationGuard.workspace') }}</label>
        <input id="authorization-guard-import-workspace" v-model="workspaceID" class="input font-mono" :placeholder="t('admin.authorizationGuard.workspacePlaceholder')" autocomplete="off" :disabled="submitting" />
      </div>
      <p v-if="isBindingAccount" class="input-hint sm:col-span-2" role="status">
        {{ t('admin.authorizationGuard.boundAccountProfileHint') }}
      </p>
      <fieldset v-else class="sm:col-span-2" :class="{ 'opacity-60': submitting }">
        <legend class="input-label">{{ t('admin.accounts.oauth.openai.passwordTotpProfileLabel') }}</legend>
        <div class="mt-2 grid gap-2 sm:grid-cols-2">
          <label
            v-for="option in profileOptions"
            :key="option.value"
            class="cursor-pointer rounded-lg border px-3 py-2 transition-colors focus-within:ring-2 focus-within:ring-primary-400"
            :class="oauthProfile === option.value ? 'border-primary-500 bg-primary-50 dark:border-primary-400 dark:bg-primary-900/20' : 'border-gray-200 hover:border-gray-400 dark:border-dark-600'"
          >
            <input v-model="oauthProfile" type="radio" name="authorization-guard-oauth-profile" :value="option.value" class="sr-only" :disabled="submitting" />
            <span class="block text-sm font-medium text-gray-900 dark:text-white">{{ option.label }}</span>
            <span class="mt-0.5 block text-xs text-gray-500 dark:text-gray-400">{{ option.detail }}</span>
          </label>
        </div>
      </fieldset>
    </div>

    <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
    <button
      type="button"
      class="btn btn-primary"
      :disabled="disabled || submitting || !parseResult.entries.length || parseResult.errors.length > 0"
      @click="submit"
    >
      {{ submitting ? t('admin.authorizationGuard.importing') : t('admin.authorizationGuard.startImport') }}
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  createAuthorizationGuardImportRequest,
  parseAuthorizationGuardImportText,
  type AuthorizationGuardImportEntry,
} from '../../authorizationGuardImport'
import type { AuthorizationGuardAccountDraft, AuthorizationGuardImportRequest, AuthorizationProfile } from '../../data/datasources/authorizationGuardQueries'

const props = withDefaults(defineProps<{
  options?: AuthorizationGuardAccountDraft
  submitting?: boolean
  disabled?: boolean
  error?: string
  resetKey?: string | number
}>(), { submitting: false, disabled: false, error: '' })
const emit = defineEmits<{ submit: [request: AuthorizationGuardImportRequest] }>()
const { t } = useI18n()

const rawText = ref('')
const name = ref('')
const accountID = ref('')
const isBindingAccount = computed(() => accountID.value.trim() !== '')
const workspaceID = ref('')
const oauthProfile = ref<AuthorizationProfile>('codex')
const profileOptions = computed(() => [
  {
    value: 'codex' as const,
    label: t('admin.accounts.oauth.openai.codexProfile'),
    detail: t('admin.accounts.oauth.openai.codexProfileDesc'),
  },
  {
    value: 'siwc' as const,
    label: t('admin.accounts.oauth.openai.siwcAuth'),
    detail: t('admin.accounts.oauth.openai.siwcProfileDesc'),
  },
])
const parseResult = computed(() => parseAuthorizationGuardImportText(rawText.value))
let clientRequestID: string | undefined

function reset() {
  rawText.value = ''
  name.value = ''
  accountID.value = ''
  workspaceID.value = ''
  oauthProfile.value = 'codex'
  clientRequestID = undefined
}

function keepEntries(indexes: number[]) {
  const wanted = new Set(indexes)
  const lines = rawText.value.replace(/\r\n?/g, '\n').split('\n')
  const keptLines = new Set(
    parseResult.value.entries
      .filter((_, index) => wanted.has(index))
      .map(entry => entry.line),
  )
  for (const error of parseResult.value.errors) keptLines.add(error.line)
  rawText.value = lines.filter((_, index) => keptLines.has(index + 1)).join('\n')
}

defineExpose({ keepEntries })

watch(() => props.resetKey, reset)
watch([rawText, name, accountID, workspaceID, oauthProfile, () => props.options], () => {
  clientRequestID = undefined
}, { deep: true, flush: 'sync' })

function submit() {
  if (props.disabled || props.submitting || !parseResult.value.entries.length || parseResult.value.errors.length) return
  const parsedAccountID = accountID.value.trim() ? Number(accountID.value.trim()) : undefined
  if (parsedAccountID !== undefined && (!Number.isSafeInteger(parsedAccountID) || parsedAccountID <= 0)) return
  const entries: AuthorizationGuardImportEntry[] = parseResult.value.entries.map(entry => ({
    email: entry.email,
    // The parser deliberately preserves password whitespace.
    password: entry.password,
    totp_secret: entry.totp_secret,
    name: name.value.trim() || undefined,
    account_id: parsedAccountID,
    expected_workspace_id: workspaceID.value.trim() || undefined,
    ...(parsedAccountID === undefined ? { oauth_profile: oauthProfile.value } : {}),
  }))
  const request = createAuthorizationGuardImportRequest(
    entries,
    { concurrency: 20, priority: 1, ...(props.options ?? { name: name.value.trim() }) },
    clientRequestID,
  )
  clientRequestID = request.client_request_id
  emit('submit', request)
}
</script>
