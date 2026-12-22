<template>
  <button
    type="button"
    class="inline-flex items-center rounded-md px-2 py-1 text-xs font-medium text-primary-700 hover:bg-primary-50 dark:text-primary-300 dark:hover:bg-primary-950/30"
    data-testid="guard-account-badge"
    @click="emit('authorize')"
  >
    {{ t('admin.authorizationGuard.accountGuardStatus') }} · {{ label }}
  </button>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AuthorizationGuardRegistration } from '../../data/datasources/authorizationGuardQueries'

const props = defineProps<{ registration?: AuthorizationGuardRegistration | null }>()
const emit = defineEmits<{ authorize: [] }>()
const { t } = useI18n()

const label = computed(() => {
  const registration = props.registration
  if (!registration) return t('admin.authorizationGuard.accountNotRegistered')
  if (!registration.enabled && !registration.last_job?.can_cancel) return t('admin.authorizationGuard.registrationDisabled')
  const reason = registration.last_job?.reason || registration.last_reason
  if (reason && !['queued', 'running', 'completed'].includes(reason)) {
    const key = `admin.authorizationGuard.reasonCodes.${reason}`
    if (t(key) !== key) return t(key)
  }
  const status = registration.last_job?.status
  if (status) {
    const key = `admin.authorizationGuard.jobStatus.${status}`
    const translated = t(key)
    if (translated !== key) return translated
  }
  if (registration.last_reason) {
    const key = `admin.authorizationGuard.reasonCodes.${registration.last_reason}`
    return t(key) === key ? t('admin.authorizationGuard.reasonCodes.authorization_failed') : t(key)
  }
  return t('admin.authorizationGuard.accountReady')
})
</script>
