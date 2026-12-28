<template>
  <div v-if="props.enabled" class="space-y-4 rounded-lg border border-primary-200 bg-primary-50/50 p-4 dark:border-primary-800/50 dark:bg-primary-900/10">
    <div>
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.authorizationGuard.passwordTotpTitle') }}</h3>
      <p class="mt-1 text-xs leading-5 text-gray-600 dark:text-gray-300">{{ t('admin.authorizationGuard.passwordTotpHint') }}</p>
    </div>
    <fieldset :class="{ 'opacity-60': submitting }">
      <legend class="input-label">{{ t('admin.accounts.oauth.openai.passwordTotpProfileLabel') }}</legend>
      <div class="mt-2 grid gap-2 sm:grid-cols-2">
        <label
          v-for="option in profileOptions"
          :key="option.value"
          class="cursor-pointer rounded-lg border px-3 py-2 transition-colors focus-within:ring-2 focus-within:ring-primary-400"
          :class="profile === option.value ? 'border-primary-500 bg-primary-50 dark:border-primary-400 dark:bg-primary-900/20' : 'border-gray-200 hover:border-gray-400 dark:border-dark-600'"
        >
          <input v-model="profile" type="radio" name="create-openai-password-totp-profile" :value="option.value" class="sr-only" :disabled="submitting" />
          <span class="block text-sm font-medium text-gray-900 dark:text-white">{{ option.label }}</span>
          <span class="mt-0.5 block text-xs text-gray-500 dark:text-gray-400">{{ option.detail }}</span>
        </label>
      </div>
    </fieldset>
    <div>
      <label for="create-openai-login-email" class="input-label">{{ t('admin.authorizationGuard.email') }}</label>
      <input
        id="create-openai-login-email"
        :value="fields.email"
        type="email"
        class="input"
        autocomplete="username"
        :disabled="submitting"
        required
        @input="update('email', $event)"
      />
    </div>
    <div>
      <label for="create-openai-login-password" class="input-label">{{ t('admin.authorizationGuard.password') }}</label>
      <input
        id="create-openai-login-password"
        :value="fields.password"
        type="password"
        class="input"
        autocomplete="current-password"
        :disabled="submitting"
        @input="update('password', $event)"
      />
      <p class="input-hint">{{ t('admin.authorizationGuard.passwordWhitespaceHint') }}</p>
    </div>
    <div>
      <label for="create-openai-login-totp" class="input-label">{{ t('admin.authorizationGuard.totpSecret') }}</label>
      <input
        id="create-openai-login-totp"
        :value="fields.totpSecret"
        type="password"
        class="input font-mono"
        autocomplete="off"
        :disabled="submitting"
        @input="update('totpSecret', $event)"
      />
      <p class="input-hint">{{ t('admin.authorizationGuard.totpSecretHint') }}</p>
    </div>
    <div>
      <label for="create-openai-login-inbox-url" class="input-label">{{ t('admin.authorizationGuard.inboxURL') }}</label>
      <input
        id="create-openai-login-inbox-url"
        :value="fields.inboxUrl"
        type="url"
        class="input"
        autocomplete="off"
        :disabled="submitting"
        @input="update('inboxUrl', $event)"
      />
      <p class="input-hint">{{ t('admin.authorizationGuard.inboxURLHint') }}</p>
    </div>
    <div>
      <label for="create-openai-login-workspace" class="input-label">{{ t('admin.authorizationGuard.workspace') }}</label>
      <input
        id="create-openai-login-workspace"
        :value="fields.workspace"
        type="text"
        class="input font-mono"
        autocomplete="off"
        :disabled="submitting"
        @input="update('workspace', $event)"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AuthorizationProfile } from '@/features/admin-authorization-guard/authorizationGuardImport'

interface PasswordTotpFields {
  email: string
  password: string
  totpSecret: string
  inboxUrl: string
  workspace: string
}

const props = withDefaults(defineProps<{ enabled: boolean; fields: PasswordTotpFields; submitting?: boolean }>(), { submitting: false })
const profile = defineModel<AuthorizationProfile>('profile', { required: true })
const fields = props.fields

function update(field: keyof PasswordTotpFields, event: Event) {
  fields[field] = (event.target as HTMLInputElement).value
}

const { t } = useI18n()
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
</script>
