<template>
  <AppLayout>
    <div class="mx-auto max-w-[1500px] space-y-5 pb-12">
      <header class="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 class="flex items-center gap-2 text-xl font-semibold text-gray-900 dark:text-white">
            <Icon name="shield" size="lg" class="text-primary-600 dark:text-primary-400" aria-hidden="true" />
            {{ t('admin.authorizationGuard.title') }}
          </h1>
          <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.authorizationGuard.description') }}</p>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" class="btn btn-secondary" data-testid="external-settings" @click="openExternalSettings">
            {{ t('admin.authorizationGuard.settings') }}
          </button>
          <button type="button" class="btn btn-primary" data-testid="refresh-all" :disabled="loading" @click="refresh">
            {{ loading ? t('common.loading') : t('common.refresh') }}
          </button>
        </div>
      </header>

      <div v-if="settingsError" role="alert" class="rounded-xl bg-red-50 p-3 text-sm text-red-700 dark:bg-red-950/30 dark:text-red-300">
        {{ settingsErrorLabel(settingsError) }}
      </div>
      <div v-else-if="settings && !settings.encryption_ready" role="status" class="rounded-xl bg-amber-50 p-3 text-sm text-amber-800 dark:bg-amber-950/30 dark:text-amber-200">
        {{ t('admin.authorizationGuard.encryptionNotReady') }}
      </div>
      <div v-else-if="settings && (!settings.enabled || !settings.has_key || !settings.endpoint_url)" role="status" class="rounded-xl bg-amber-50 p-3 text-sm text-amber-800 dark:bg-amber-950/30 dark:text-amber-200">
        {{ t('admin.authorizationGuard.setupRequired') }}
      </div>

      <section class="rounded-xl border border-gray-200 bg-white p-5 dark:border-dark-700 dark:bg-dark-800">
        <div class="mb-4 flex flex-wrap items-start justify-between gap-3">
          <div>
            <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('admin.authorizationGuard.importTitle') }}</h2>
            <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.authorizationGuard.importDescription') }}</p>
          </div>
          <span v-if="lastImport" class="text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.authorizationGuard.importSummary', lastImport) }}
          </span>
        </div>
        <AuthorizationGuardImportPanel
          ref="importPanel"
          :reset-key="importResetKey"
          :disabled="!importReady"
          :submitting="importBusy"
          :error="importError ? t('admin.authorizationGuard.importFailed') : ''"
          @submit="submitImport"
        />
        <ul v-if="importFailures.length" role="alert" class="mt-3 space-y-1 text-sm text-red-700 dark:text-red-300">
          <li v-for="item in importFailures" :key="item.index">
            {{ t('admin.authorizationGuard.importLineFailed', { line: item.index + 1, reason: reasonLabel(item.reason) }) }}
          </li>
        </ul>
      </section>

      <div v-if="operationError && !editItem" role="alert" class="rounded-xl bg-red-50 p-3 text-sm text-red-700 dark:bg-red-950/30 dark:text-red-300">
        {{ t('admin.authorizationGuard.operationFailed') }}
      </div>
      <ResultTable
        :title="t('admin.authorizationGuard.registrationsTitle')"
        :placeholder="t('admin.authorizationGuard.search')"
        :empty-text="t('admin.authorizationGuard.registrationsEmpty')"
        :error="error ? t('admin.authorizationGuard.loadRegistrationsFailed') : ''"
        :loading="loading"
        :page="page"
        :page-size="pageSize"
        :total="total"
        :columns="columns"
        :filters="filters"
        :query="query"
        :default-sort="{ key: 'created_at', order: 'desc' }"
        @retry="loadRegistrations()"
        @query="query = $event; loadRegistrations(1)"
        @page="loadRegistrations($event)"
        @page-size="pageSize = $event; loadRegistrations(1)"
      >
        <template #description>
          <p class="muted -mt-1 px-4 pb-3 leading-5">{{ t('admin.authorizationGuard.registrationsDescription') }}</p>
        </template>
        <template #actions>
          <th scope="col" class="pr-4 text-right">{{ t('admin.authorizationGuard.actions') }}</th>
        </template>
        <tbody>
          <tr v-for="item in registrations" :key="item.id" class="registration hover:bg-gray-50 dark:hover:bg-dark-700/40">
            <th scope="row" class="identity text-left font-normal">
              <div class="truncate font-medium text-gray-900 dark:text-gray-100" :title="item.email">{{ item.email }}</div>
              <div v-if="item.name && item.name !== item.email" class="muted mt-1 truncate" :title="item.name">{{ item.name }}</div>
            </th>
            <td class="account-id muted tabular-nums">
              {{ item.account_id ? `#${item.account_id}` : t('admin.authorizationGuard.newAccount') }}
            </td>
            <td class="recovery">
              <span class="mobile-label muted">{{ t('admin.authorizationGuard.recovery') }}</span>
              <span class="badge" :class="item.enabled && item.auto_recover ? 'badge-success' : 'badge-gray'">
                {{ item.enabled
                  ? (item.auto_recover ? t('admin.authorizationGuard.autoRecoverOn') : t('admin.authorizationGuard.autoRecoverOff'))
                  : t('admin.authorizationGuard.registrationDisabled') }}
              </span>
            </td>
            <td class="job">
              <span class="mobile-label muted">{{ t('admin.authorizationGuard.job') }}</span>
              <template v-if="item.last_job">
                <span class="badge" :class="jobClass(item.last_job.status)">
                  <span class="h-1.5 w-1.5 shrink-0 rounded-full bg-current" aria-hidden="true"></span>
                  {{ jobLabel(item.last_job.status) }}
                </span>
                <div v-if="item.last_job.reason && item.last_job.reason !== item.last_job.status" class="muted mt-1">{{ jobReasonLabel(item.last_job) }}</div>
              </template>
              <span v-else class="muted">{{ t('admin.authorizationGuard.noJob') }}</span>
            </td>
            <td class="last-check text-xs">
              <span class="mobile-label muted">{{ t('admin.authorizationGuard.lastCheck') }}</span>
              <div v-if="item.last_reason" :class="{ 'text-amber-700 dark:text-amber-400': item.last_reason !== 'no_issue' }">
                {{ reasonLabel(item.last_reason) }}
              </div>
              <time v-if="item.last_checked_at" class="muted block tabular-nums" :datetime="item.last_checked_at">{{ formatDate(item.last_checked_at) }}</time>
              <span v-else-if="!item.last_reason" class="muted">—</span>
            </td>
            <td class="created muted tabular-nums">
              <span class="mobile-label">{{ t('admin.authorizationGuard.created') }}</span>
              <time :datetime="item.created_at">{{ formatDate(item.created_at) }}</time>
            </td>
            <td class="updated muted tabular-nums">
              <span class="mobile-label">{{ t('admin.authorizationGuard.updated') }}</span>
              <time :datetime="item.updated_at">{{ formatDate(item.updated_at) }}</time>
            </td>
            <td class="operations">
              <div class="flex flex-wrap items-center justify-end gap-1">
                <template v-if="item.last_job && canCancelJob(item.last_job)">
                  <button
                    type="button"
                    data-testid="cancel-job"
                    class="btn btn-ghost btn-sm"
                    :disabled="isCancelling(item.last_job.id)"
                    @click="cancel(item.last_job)"
                  >
                    {{ isCancelling(item.last_job.id)
                      ? t('admin.authorizationGuard.cancelling')
                      : cancelLabel(item.last_job) }}
                  </button>
                </template>
                <template v-else-if="item.last_job && activeJob(item.last_job.status) && item.last_job.stage === 'sync'">
                  <span role="status" class="inline-flex items-center px-2 text-xs text-gray-500 dark:text-gray-400">
                    {{ t('admin.authorizationGuard.syncing') }}
                  </span>
                </template>
                <template v-else-if="item.enabled">
                  <button v-if="!item.last_job || !activeJob(item.last_job.status)" type="button" class="btn btn-ghost btn-sm" @click="retry(item)">
                    {{ t('admin.authorizationGuard.retry') }}
                  </button>
                  <button
                    type="button"
                    class="btn btn-ghost btn-sm"
                    @click="inspect(item)"
                  >
                    {{ t('admin.authorizationGuard.inspect') }}
                  </button>
                </template>
                <button type="button" class="btn btn-ghost btn-sm" data-testid="edit-registration" @click="editItem = item">
                  {{ t('common.edit') }}
                </button>
              </div>
            </td>
          </tr>
        </tbody>
      </ResultTable>
    </div>

    <BaseDialog v-if="settingsOpen" :show="true" :title="t('admin.authorizationGuard.settings')" width="normal" @close="settingsOpen = false">
      <p v-if="settingsError" role="alert" class="mb-4 text-sm text-red-700 dark:text-red-300">
        {{ settingsErrorLabel(settingsError) }}
      </p>
      <AuthorizationGuardSettingsPanel
        :settings="settings"
        :saving="saving"
        @save="saveSettings"
      />
    </BaseDialog>

    <BaseDialog v-if="editItem" :show="true" :title="t('admin.authorizationGuard.editRegistration')" width="normal" @close="editItem = null">
      <div class="space-y-4">
        <p v-if="operationError" role="alert" class="text-sm text-red-700 dark:text-red-300">
          {{ t('admin.authorizationGuard.operationFailed') }}
        </p>
        <label class="flex items-center gap-2 text-sm">
          <input v-model="editDraft.enabled" type="checkbox" class="checkbox" /> {{ t('admin.authorizationGuard.registrationEnabled') }}
        </label>
        <label class="flex items-center gap-2 text-sm">
          <input v-model="editDraft.auto_recover" type="checkbox" class="checkbox" /> {{ t('admin.authorizationGuard.autoRecover') }}
        </label>
        <label>
          <span class="input-label">{{ t('admin.authorizationGuard.passwordUpdate') }}</span>
          <input v-model="editDraft.password" type="password" class="input" autocomplete="new-password" data-testid="edit-password" />
        </label>
        <label>
          <span class="input-label">{{ t('admin.authorizationGuard.totpUpdate') }}</span>
          <input v-model="editDraft.totp_secret" type="password" class="input font-mono" autocomplete="new-password" data-testid="edit-totp" />
        </label>
        <label>
          <span class="input-label">{{ t('admin.authorizationGuard.inboxURLUpdate') }}</span>
          <input v-model="editDraft.inbox_url" type="url" class="input" autocomplete="off" data-testid="edit-inbox-url" />
          <span class="input-hint">{{ t('admin.authorizationGuard.inboxURLUpdateHint') }}</span>
        </label>
        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-secondary" data-testid="cancel-edit" @click="editItem = null">{{ t('common.cancel') }}</button>
          <button type="button" class="btn btn-primary" data-testid="save-edit" :disabled="editSaving" @click="saveEdit">{{ t('common.save') }}</button>
        </div>
      </div>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/common/widgets/layout/AppLayout.vue'
import BaseDialog from '@/common/widgets/feedback/BaseDialog.vue'
import Icon from '@/common/widgets/icons/Icon.vue'
import ResultTable from '@/common/widgets/data/ResultTable.vue'
import { formatDateTimeToMinute } from '@/core/utils/format'
import AuthorizationGuardImportPanel from '../widgets/AuthorizationGuardImportPanel.vue'
import AuthorizationGuardSettingsPanel from '../widgets/AuthorizationGuardSettingsPanel.vue'
import { useAuthorizationGuardWorkspace } from '../composables/useAuthorizationGuardWorkspace'
import type { AuthorizationGuardImportRequest, AuthorizationGuardRegistration } from '../../data/datasources/authorizationGuardQueries'

const { t } = useI18n()
const settingsOpen = ref(false)
const importError = ref('')
const importFailures = ref<{ index: number; reason: string }[]>([])
const importResetKey = ref(0)
const importPanel = ref<{ keepEntries: (indexes: number[]) => void } | null>(null)
const editItem = ref<AuthorizationGuardRegistration | null>(null)
const editSaving = ref(false)
const editDraft = reactive({ enabled: true, auto_recover: true, password: '', totp_secret: '', inbox_url: '' })
const dialogOpen = computed(() => settingsOpen.value || Boolean(editItem.value))
const workspace = useAuthorizationGuardWorkspace(dialogOpen)
const {
  settings, registrations, total, page, pageSize, query, loading, saving, settingsError,
  error, operationError, importBusy, lastImport, loadSettings, loadRegistrations, refresh, saveSettings: saveWorkspaceSettings,
  importBatch, retry, inspect, cancel, updateRegistration, isCancelling,
} = workspace
const importReady = computed(() => Boolean(settings.value?.enabled && settings.value.has_key && settings.value.encryption_ready && settings.value.endpoint_url))

const columns = computed(() => [
  { key: 'email', label: t('admin.authorizationGuard.email'), class: 'w-[20%]' },
  { key: 'account_id', label: t('admin.authorizationGuard.boundAccount'), class: 'w-[7%]' },
  { key: 'recovery', label: t('admin.authorizationGuard.recovery'), class: 'w-[10%]' },
  { key: 'job_status', label: t('admin.authorizationGuard.job'), class: 'w-[14%]' },
  { key: 'last_checked_at', label: t('admin.authorizationGuard.lastCheck'), class: 'w-[12%]' },
  { key: 'created_at', label: t('admin.authorizationGuard.created'), class: 'w-[12%]' },
  { key: 'updated_at', label: t('admin.authorizationGuard.updated'), class: 'w-[12%]' },
])
const filters = computed(() => [
  {
    key: 'job_status', label: t('admin.authorizationGuard.allJobs'),
    options: [
      ...Object.entries(jobLabels.value).map(([value, label]) => ({ value, label })),
      { value: 'none', label: t('admin.authorizationGuard.noJob') },
    ],
  },
  {
    key: 'recovery', label: t('admin.authorizationGuard.allRecovery'),
    options: [
      { value: 'on', label: t('admin.authorizationGuard.autoRecoverOn') },
      { value: 'off', label: t('admin.authorizationGuard.autoRecoverOff') },
      { value: 'disabled', label: t('admin.authorizationGuard.registrationDisabled') },
    ],
  },
  {
    key: 'binding', label: t('admin.authorizationGuard.allBindings'),
    options: [
      { value: 'bound', label: t('admin.authorizationGuard.bound') },
      { value: 'unbound', label: t('admin.authorizationGuard.unbound') },
    ],
  },
])

onMounted(() => { void refresh() })

async function openExternalSettings() {
  settingsError.value = ''
  settingsOpen.value = true
  if (!settings.value) await loadSettings()
}

function formatDate(value: string) {
  return formatDateTimeToMinute(value)
}

function settingsErrorLabel(code: string) {
  if (code === 'service_key_required') return t('admin.authorizationGuard.service_key_required')
  if (code === 'save_settings_failed') return t('admin.authorizationGuard.save_settings_failed')
  return t('admin.authorizationGuard.loadSettingsFailed')
}

function activeJob(status: string) {
  return ['queued', 'running', 'retry_wait'].includes(status)
}

function jobClass(status: string) {
  if (status === 'succeeded') return 'badge-success'
  if (status === 'action_required' || status === 'retry_wait') return 'badge-warning'
  if (activeJob(status)) return 'badge-primary'
  return 'badge-gray'
}

const jobLabels = computed<Record<string, string>>(() => ({
  queued: t('admin.authorizationGuard.jobStatus.queued'),
  running: t('admin.authorizationGuard.jobStatus.running'),
  retry_wait: t('admin.authorizationGuard.jobStatus.retry_wait'),
  succeeded: t('admin.authorizationGuard.jobStatus.succeeded'),
  action_required: t('admin.authorizationGuard.jobStatus.action_required'),
  cancelled: t('admin.authorizationGuard.jobStatus.cancelled'),
  superseded: t('admin.authorizationGuard.jobStatus.superseded'),
}))

function jobLabel(status: string) {
  return jobLabels.value[status] ?? t('admin.authorizationGuard.jobStatus.unknown')
}

function reasonLabel(reason: string) {
  const key = `admin.authorizationGuard.reasonCodes.${reason}`
  return t(key) === key ? t('admin.authorizationGuard.reasonCodes.authorization_failed') : t(key)
}

function canCancelJob(job: AuthorizationGuardRegistration['last_job']) {
  return Boolean(job && job.can_cancel && job.stage !== 'sync')
}

function cancelLabel(job: NonNullable<AuthorizationGuardRegistration['last_job']>) {
  return job.reason === 'external_cancel_pending'
    ? t('admin.authorizationGuard.cancelPending')
    : t('common.cancel')
}

function jobReasonLabel(job: NonNullable<AuthorizationGuardRegistration['last_job']>) {
  if (job.status === 'succeeded') {
    if (job.resumed) return t('admin.authorizationGuard.credentialsUpdatedResumed')
    if (job.reason === 'manual_pause_preserved') return t('admin.authorizationGuard.credentialsUpdatedPaused')
    if (job.reason === 'completed') return t('admin.authorizationGuard.credentialsUpdated')
  }
  return reasonLabel(job.reason || 'authorization_failed')
}

async function submitImport(request: AuthorizationGuardImportRequest) {
  importError.value = ''
  importFailures.value = []
  try {
    const result = await importBatch(request)
    if (!result) return
    const failedIndexes = request.entries
      .map((_, index) => {
        const item = result.items.find(candidate => candidate.index === index)
        return !item || !item.registration || !item.job ? index : null
      })
      .filter((index): index is number => index !== null)
    importFailures.value = failedIndexes.map(index => {
      const item = result.items.find(candidate => candidate.index === index)
      return { index, reason: item?.reason || 'authorization_failed' }
    })
    if (failedIndexes.length) {
      importPanel.value?.keepEntries(failedIndexes)
    } else {
      importResetKey.value++
    }
  } catch {
    importError.value = 'importFailed'
  }
}

async function saveSettings(input: Parameters<typeof saveWorkspaceSettings>[0]) {
  if (await saveWorkspaceSettings(input)) settingsOpen.value = false
}

async function saveEdit() {
  if (!editItem.value) return
  editSaving.value = true
  try {
    const input: Parameters<typeof updateRegistration>[1] = {
      enabled: editDraft.enabled,
      auto_recover: editDraft.auto_recover,
      password: editDraft.password || undefined,
      totp_secret: editDraft.totp_secret || undefined,
    }
    const inboxURL = editDraft.inbox_url.trim()
    if (inboxURL) input.inbox_url = inboxURL
    const updated = await updateRegistration(editItem.value, input)
    if (updated) editItem.value = null
  } finally {
    editSaving.value = false
  }
}

watch(editItem, item => {
  editDraft.password = ''
  editDraft.totp_secret = ''
  editDraft.inbox_url = ''
  operationError.value = ''
  if (!item) return
  editDraft.enabled = item.enabled
  editDraft.auto_recover = item.auto_recover
})
</script>

<style scoped>
.muted { @apply text-xs text-gray-500 dark:text-gray-400; }
.registration > * { @apply px-2 py-3 [overflow-wrap:anywhere]; }
.registration + .registration > * { @apply border-t border-gray-100 dark:border-dark-700; }
.registration .identity { @apply pl-4; }
.registration .operations { @apply pr-3; }
.operations .btn { @apply px-1.5 text-primary-700 dark:text-primary-300; }
.last-check div + time { @apply mt-1; }
.mobile-label { display: none; }

@container (min-width: 56rem) and (max-width: 68rem) {
  .operations .btn { @apply px-1; }
  .registration .operations { @apply pl-0; }
  .operations > div { @apply gap-0; }
}
@container (max-width: 56rem) {
  tbody { display: block; }
  .registration {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
    grid-template-areas:
      "identity identity id"
      "job check recovery"
      "created updated updated"
      "operations operations operations";
    @apply items-start gap-3 px-4 py-3;
  }
  .registration + .registration { @apply border-t; }
  .registration > *, .registration .identity, .registration .operations, .registration + .registration > * {
    @apply min-w-0 border-0 p-0;
  }
  .identity { grid-area: identity; }
  .account-id { grid-area: id; justify-self: end; }
  .recovery { grid-area: recovery; text-align: right; }
  .job { grid-area: job; }
  .last-check { grid-area: check; }
  .created { grid-area: created; align-self: center; }
  .updated { grid-area: updated; align-self: center; }
  .operations { grid-area: operations; }
  .mobile-label { @apply mb-1 block; }
  .created .mobile-label, .updated .mobile-label { @apply mb-0 mr-1 inline; }
}
@container (max-width: 36rem) {
  .registration {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    grid-template-areas:
      "identity identity"
      "id recovery"
      "job check"
      "created updated"
      "operations operations";
    @apply gap-y-2;
  }
  .identity > div { @apply whitespace-normal; }
  .account-id { align-self: center; justify-self: start; }
  .recovery { @apply flex flex-wrap items-center justify-end gap-1; }
  .recovery .mobile-label { @apply mb-0; }
  .operations > div { @apply justify-between; }
}
</style>
