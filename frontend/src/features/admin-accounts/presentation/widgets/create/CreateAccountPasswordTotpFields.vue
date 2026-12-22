<template>
  <div v-if="props.enabled" class="space-y-4 rounded-lg border border-primary-200 bg-primary-50/50 p-4 dark:border-primary-800/50 dark:bg-primary-900/10">
    <div>
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.authorizationGuard.passwordTotpTitle') }}</h3>
      <p class="mt-1 text-xs leading-5 text-gray-600 dark:text-gray-300">{{ t('admin.authorizationGuard.passwordTotpHint') }}</p>
    </div>
    <div>
      <label for="create-openai-login-email" class="input-label">{{ t('admin.authorizationGuard.email') }}</label>
      <input
        id="create-openai-login-email"
        :value="fields.email"
        type="email"
        class="input"
        autocomplete="username"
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
        required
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
        autocomplete="one-time-code"
        required
        @input="update('totpSecret', $event)"
      />
      <p class="input-hint">{{ t('admin.authorizationGuard.totpSecretHint') }}</p>
    </div>
    <div>
      <label for="create-openai-login-workspace" class="input-label">{{ t('admin.authorizationGuard.workspace') }}</label>
      <input
        id="create-openai-login-workspace"
        :value="fields.workspace"
        type="text"
        class="input font-mono"
        autocomplete="off"
        @input="update('workspace', $event)"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'

interface PasswordTotpFields {
  email: string
  password: string
  totpSecret: string
  workspace: string
}

const props = defineProps<{ enabled: boolean; fields: PasswordTotpFields }>()
const fields = props.fields

function update(field: keyof PasswordTotpFields, event: Event) {
  fields[field] = (event.target as HTMLInputElement).value
}

const { t } = useI18n()
</script>
