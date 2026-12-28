<template>
  <div class="space-y-4" data-testid="guard-account-panel">
    <div class="flex items-start justify-between gap-3">
      <div class="min-w-0 flex-1">
        <h3 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('admin.authorizationGuard.accountAuthorization') }}</h3>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t(registration ? 'admin.authorizationGuard.accountAuthorizationHint' : 'admin.authorizationGuard.accountCredentialsHint') }}</p>
      </div>
      <span class="shrink-0 whitespace-nowrap rounded-md bg-gray-100 px-2 py-1 text-xs text-gray-600 dark:bg-dark-700 dark:text-gray-300">{{ statusLabel }}</span>
    </div>

    <p v-if="loading" role="status" class="text-sm text-gray-500 dark:text-gray-400">{{ t('common.loading') }}</p>
    <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t('admin.authorizationGuard.accountOperationFailed') }}</p>
    <button v-if="!loaded && !loading && error" type="button" class="btn btn-secondary" data-testid="guard-account-reload" @click="loadRegistration(account.id, requestVersion)">{{ t('common.retry') }}</button>
    <p v-if="reasonLabel" class="text-sm text-gray-600 dark:text-gray-300">{{ reasonLabel }}</p>
    <p v-if="registration && !registration.enabled" role="status" class="text-sm text-gray-600 dark:text-gray-300">{{ t('admin.authorizationGuard.registrationDisabled') }}</p>

    <template v-if="loaded && !registration">
      <label class="block">
        <span class="input-label">{{ t('admin.authorizationGuard.email') }}</span>
        <input v-model="email" type="email" class="input" autocomplete="username" data-testid="guard-account-email" :disabled="loading || submitting" />
      </label>
      <label class="block">
        <span class="input-label">{{ t('admin.authorizationGuard.password') }}</span>
        <input v-model="password" type="password" class="input" autocomplete="current-password" data-testid="guard-account-password" :disabled="loading || submitting" />
      </label>
      <label class="block">
        <span class="input-label">{{ t('admin.authorizationGuard.totpSecret') }}</span>
        <input v-model="totpSecret" type="password" class="input font-mono" autocomplete="off" data-testid="guard-account-totp" :disabled="loading || submitting" />
        <span class="input-hint">{{ t('admin.authorizationGuard.totpSecretHint') }}</span>
      </label>
      <label class="block">
        <span class="input-label">{{ t('admin.authorizationGuard.inboxURL') }}</span>
        <input v-model="inboxURL" type="url" class="input" autocomplete="off" data-testid="guard-account-inbox-url" :disabled="loading || submitting" />
        <span class="input-hint">{{ t('admin.authorizationGuard.inboxURLHint') }}</span>
      </label>
      <button type="button" class="btn btn-primary" data-testid="guard-account-submit" :disabled="!canSubmit || loading" @click="submit">
        {{ submitting ? t('admin.authorizationGuard.importing') : t('admin.authorizationGuard.startImport') }}
      </button>
    </template>

    <template v-else-if="registration">
      <div class="flex flex-wrap items-center gap-2 text-sm text-gray-600 dark:text-gray-300">
        <span v-if="active">{{ job && job.stage === 'sync' ? t('admin.authorizationGuard.syncing') : jobLabel }}</span>
        <button
          v-if="canCancel"
          type="button"
          class="btn btn-secondary btn-sm"
          data-testid="guard-account-cancel"
          :disabled="busy"
          @click="cancel"
        >
          {{ cancelling ? t('admin.authorizationGuard.cancelling') : cancelLabel }}
        </button>
        <button v-else-if="canRetry" type="button" class="btn btn-primary" data-testid="guard-account-retry" :disabled="busy" @click="retry">
          {{ retrying ? t('admin.authorizationGuard.importing') : t('admin.authorizationGuard.accountAuthorize') }}
        </button>
      </div>
    </template>
    <p v-if="active" class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.authorizationGuard.importSubmitted') }}</p>
    <a href="/admin/account-authorization-guard" class="block text-sm text-primary-600 hover:underline dark:text-primary-400">{{ t('admin.authorizationGuard.title') }}</a>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  cancelAuthorizationGuardJob,
  importAuthorizationGuard,
  retryAuthorizationGuardRegistration,
  type AuthorizationGuardJob,
  type AuthorizationGuardRegistration,
} from '../../data/datasources/authorizationGuardQueries'
import { createAuthorizationGuardImportRequest, parseAuthorizationGuardImportText } from '../../authorizationGuardImport'
import {
  credentialString,
  isAuthorizationGuardAccount,
  listAuthorizationGuardAccounts,
  visibleGuardReason,
  type AuthorizationGuardAccount,
} from '../../authorizationGuardAccountSupport'

const props = defineProps<{ account: AuthorizationGuardAccount }>()
const emit = defineEmits<{ changed: []; completed: [] }>()
const { t } = useI18n()

const registration = ref<AuthorizationGuardRegistration | null>(null)
const email = ref('')
const password = ref('')
const totpSecret = ref('')
const inboxURL = ref('')
const loading = ref(false)
const loaded = ref(false)
const submitting = ref(false)
const retrying = ref(false)
const cancelling = ref(false)
const error = ref(false)
const requestController = ref<AbortController | null>(null)

const ACTIVE_JOB_STATUSES = new Set<AuthorizationGuardJob['status']>(['queued', 'running', 'retry_wait'])
let requestVersion = 0
let pollTimer: ReturnType<typeof setTimeout> | undefined
let clientRequestID: string | undefined
let observedJobID: string | undefined

const job = computed(() => registration.value?.last_job || null)
const guardReason = computed(() => visibleGuardReason(registration.value))
const active = computed(() => Boolean(job.value && ACTIVE_JOB_STATUSES.has(job.value.status)))
const canCancel = computed(() => Boolean(job.value && job.value.can_cancel && job.value.stage !== 'sync'))
const busy = computed(() => submitting.value || retrying.value || cancelling.value)
const canRetry = computed(() => Boolean(registration.value?.enabled && !active.value && !canCancel.value))
const parsedLogin = computed(() => {
  const input: Record<string, string> = {
    email: email.value.trim().toLowerCase(),
    password: password.value,
  }
  if (totpSecret.value) input.totp_secret = totpSecret.value
  if (inboxURL.value.trim()) input.inbox_url = inboxURL.value.trim()
  return parseAuthorizationGuardImportText(JSON.stringify(input))
})
const canSubmit = computed(() => loaded.value && !registration.value && !busy.value && parsedLogin.value.entries.length === 1 && !parsedLogin.value.errors.length)
const statusLabel = computed(() => {
  if (!loaded.value) return t(loading.value ? 'common.loading' : 'admin.authorizationGuard.accountStatusLoadFailed')
  if (!registration.value) return t('admin.authorizationGuard.accountNotRegistered')
  if (!registration.value.enabled) return t('admin.authorizationGuard.registrationDisabled')
  if (guardReason.value) return t('admin.authorizationGuard.accountGuardStatus')
  return jobLabel.value || t('admin.authorizationGuard.accountReady')
})
const jobLabel = computed(() => {
  if (!job.value) return ''
  const key = `admin.authorizationGuard.jobStatus.${job.value.status}`
  return t(key) === key ? t('admin.authorizationGuard.jobStatus.unknown') : t(key)
})
const cancelLabel = computed(() => job.value?.reason === 'external_cancel_pending'
  ? t('admin.authorizationGuard.cancelPending')
  : t('admin.authorizationGuard.cancelTask'))
const reasonLabel = computed(() => {
  const reason = guardReason.value || job.value?.reason
  if (!reason) return ''
  const key = `admin.authorizationGuard.reasonCodes.${reason}`
  return t(key) === key ? t('admin.authorizationGuard.reasonCodes.authorization_failed') : t(key)
})

function clearPolling() {
  if (pollTimer !== undefined) {
    clearTimeout(pollTimer)
    pollTimer = undefined
  }
}

function isCurrent(accountID: number, version: number): boolean {
  return requestVersion === version && props.account.id === accountID
}

function schedulePolling() {
  clearPolling()
  if (!active.value || !registration.value) return
  pollTimer = setTimeout(() => {
    if (document.hidden || busy.value) schedulePolling()
    else void loadRegistration(props.account.id, requestVersion, false)
  }, 2000)
}

function resetForm() {
  email.value = credentialString(props.account, 'email', 'account_email')
  password.value = ''
  totpSecret.value = ''
  inboxURL.value = ''
  clientRequestID = undefined
  observedJobID = undefined
}

function observeJob(nextJob: AuthorizationGuardJob | null | undefined, fromAction = false) {
  const isActive = Boolean(nextJob && ACTIVE_JOB_STATUSES.has(nextJob.status))
  const finished = nextJob && nextJob.id === observedJobID && !isActive
  if (fromAction || finished) {
    emit('changed')
    if (nextJob?.status === 'succeeded') emit('completed')
  }
  observedJobID = isActive ? nextJob?.id : undefined
}

async function loadRegistration(accountID: number, version: number, showLoading = true) {
  requestController.value?.abort()
  const controller = new AbortController()
  requestController.value = controller
  if (showLoading && isCurrent(accountID, version)) loading.value = true
  if (showLoading && isCurrent(accountID, version)) error.value = false
  try {
    const result = await listAuthorizationGuardAccounts([accountID], controller.signal)
    if (!isCurrent(accountID, version) || controller.signal.aborted) return
    const nextRegistration = result.find(item => item.account_id === accountID) || null
    const nextJob = nextRegistration?.last_job
    registration.value = nextRegistration
    loaded.value = true
    error.value = false
    observeJob(nextJob)
  } catch {
    if (!isCurrent(accountID, version) || controller.signal.aborted) return
    error.value = true
  } finally {
    if (isCurrent(accountID, version) && showLoading) loading.value = false
    if (isCurrent(accountID, version)) schedulePolling()
  }
}

async function submit() {
  const accountID = props.account.id
  const version = requestVersion
  if (!canSubmit.value || !isAuthorizationGuardAccount(props.account)) return
  requestController.value?.abort()
  clearPolling()
  submitting.value = true
  error.value = false
  try {
    const { line: _line, ...login } = parsedLogin.value.entries[0]
    const request = createAuthorizationGuardImportRequest([
      {
        ...login,
        name: props.account.name,
        account_id: accountID,
        expected_workspace_id: credentialString(props.account, 'chatgpt_account_id') || undefined,
      },
    ], { name: props.account.name }, clientRequestID)
    clientRequestID = request.client_request_id
    const result = await importAuthorizationGuard(request)
    if (!isCurrent(accountID, version)) return
    const item = result.items[0]
    if (!item?.registration || !item.job) throw new Error('authorization_failed')
    registration.value = item.registration.last_job?.id === item.job.id
      ? item.registration
      : { ...item.registration, last_job: item.job }
    clientRequestID = undefined
    password.value = ''
    totpSecret.value = ''
    inboxURL.value = ''
    observeJob(item.job, true)
  } catch {
    if (isCurrent(accountID, version)) error.value = true
  } finally {
    if (isCurrent(accountID, version)) {
      submitting.value = false
      schedulePolling()
    }
  }
}

async function retry() {
  const accountID = props.account.id
  const version = requestVersion
  const item = registration.value
  if (!item || !canRetry.value || busy.value) return
  requestController.value?.abort()
  clearPolling()
  retrying.value = true
  error.value = false
  try {
    const nextJob = await retryAuthorizationGuardRegistration(item.id)
    if (!isCurrent(accountID, version) || registration.value?.id !== item.id) return
    registration.value = { ...registration.value, last_job: nextJob }
    observeJob(nextJob, true)
  } catch {
    if (isCurrent(accountID, version)) error.value = true
  } finally {
    if (isCurrent(accountID, version)) {
      retrying.value = false
      schedulePolling()
    }
  }
}

async function cancel() {
  const accountID = props.account.id
  const version = requestVersion
  const currentJob = job.value
  const item = registration.value
  if (!currentJob || !item || !canCancel.value || busy.value) return
  requestController.value?.abort()
  clearPolling()
  cancelling.value = true
  error.value = false
  try {
    const nextJob = await cancelAuthorizationGuardJob(currentJob.id)
    if (!isCurrent(accountID, version) || registration.value?.id !== item.id) return
    registration.value = { ...registration.value, last_job: nextJob }
    observeJob(nextJob, true)
  } catch {
    if (isCurrent(accountID, version)) error.value = true
  } finally {
    if (isCurrent(accountID, version)) {
      cancelling.value = false
      schedulePolling()
    }
  }
}

watch(() => props.account.id, accountID => {
  requestVersion += 1
  requestController.value?.abort()
  clearPolling()
  registration.value = null
  loading.value = false
  loaded.value = false
  submitting.value = false
  retrying.value = false
  cancelling.value = false
  error.value = false
  resetForm()
  void loadRegistration(accountID, requestVersion)
}, { immediate: true })
watch([email, password, totpSecret, inboxURL], () => { clientRequestID = undefined }, { flush: 'sync' })
onBeforeUnmount(() => {
  requestVersion += 1
  requestController.value?.abort()
  clearPolling()
})
</script>
