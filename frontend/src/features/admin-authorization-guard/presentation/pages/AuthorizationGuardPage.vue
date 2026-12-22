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

      <section class="space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('admin.authorizationGuard.registrationsTitle') }}</h2>
            <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.authorizationGuard.registrationsDescription') }}</p>
          </div>
          <span class="text-xs tabular-nums text-gray-500 dark:text-gray-400">
            {{ t('admin.authorizationGuard.total', { count: total }) }}
          </span>
        </div>

        <div v-if="operationError && !editItem" role="alert" class="rounded-xl bg-red-50 p-3 text-sm text-red-700 dark:bg-red-950/30 dark:text-red-300">
          {{ t('admin.authorizationGuard.operationFailed') }}
        </div>
        <div v-if="error" role="alert" class="rounded-xl bg-red-50 p-4 text-sm text-red-700 dark:bg-red-950/30 dark:text-red-300">
          {{ t('admin.authorizationGuard.loadRegistrationsFailed') }}
          <button type="button" class="ml-2 font-medium underline" @click="loadRegistrations()">{{ t('common.retry') }}</button>
        </div>
        <div v-else-if="!registrations.length" role="status" class="rounded-xl border border-dashed border-gray-300 p-10 text-center text-sm text-gray-500 dark:border-dark-600 dark:text-gray-400">
          {{ loading ? t('common.loading') : t('admin.authorizationGuard.registrationsEmpty') }}
        </div>
        <div v-else class="relative overflow-x-auto rounded-xl border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800">
          <table class="min-w-full whitespace-nowrap text-left text-sm">
            <thead class="bg-gray-50 text-xs text-gray-500 dark:bg-dark-900/50 dark:text-gray-400">
              <tr>
                <th class="px-4 py-3 font-medium">{{ t('admin.authorizationGuard.email') }}</th>
                <th class="px-4 py-3 font-medium">{{ t('admin.authorizationGuard.boundAccount') }}</th>
                <th class="px-4 py-3 font-medium">{{ t('admin.authorizationGuard.recovery') }}</th>
                <th class="px-4 py-3 font-medium">{{ t('admin.authorizationGuard.job') }}</th>
                <th class="px-4 py-3 font-medium">{{ t('admin.authorizationGuard.updated') }}</th>
                <th class="px-4 py-3"><span class="sr-only">{{ t('admin.authorizationGuard.actions') }}</span></th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
              <tr v-for="item in registrations" :key="item.id">
                <td class="max-w-56 px-4 py-3">
                  <div class="truncate font-medium text-gray-900 dark:text-white">{{ item.email }}</div>
                  <div class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">{{ item.name }}</div>
                </td>
                <td class="px-4 py-3 text-xs text-gray-600 dark:text-gray-300">
                  {{ item.account_id ? `#${item.account_id}` : t('admin.authorizationGuard.newAccount') }}
                </td>
                <td class="px-4 py-3">
                  <span
                    class="inline-flex rounded-md px-2 py-1 text-xs font-medium"
                    :class="item.enabled && item.auto_recover ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-950/30 dark:text-emerald-300' : 'bg-gray-100 text-gray-700 dark:bg-dark-700 dark:text-gray-300'"
                  >
                    {{ item.enabled
                      ? (item.auto_recover ? t('admin.authorizationGuard.autoRecoverOn') : t('admin.authorizationGuard.autoRecoverOff'))
                      : t('admin.authorizationGuard.registrationDisabled') }}
                  </span>
                </td>
                <td class="px-4 py-3">
                  <template v-if="item.last_job">
                    <span class="font-medium text-gray-800 dark:text-gray-200">{{ jobLabel(item.last_job.status) }}</span>
                    <span v-if="item.last_job.reason" class="ml-1 text-xs text-gray-500 dark:text-gray-400">{{ jobReasonLabel(item.last_job) }}</span>
                  </template>
                  <span v-if="!item.last_job && !item.last_reason" class="text-xs text-gray-400">{{ t('admin.authorizationGuard.noJob') }}</span>
                  <span
                    v-if="item.last_reason && (!item.last_job || !activeJob(item.last_job.status))"
                    class="mt-1 block text-xs text-gray-600 dark:text-gray-300"
                  >
                    {{ reasonLabel(item.last_reason) }}
                    <span v-if="item.last_checked_at" class="ml-1 text-gray-400 dark:text-gray-500">
                      · {{ t('admin.authorizationGuard.updated') }}: {{ formatDate(item.last_checked_at) }}
                    </span>
                  </span>
                </td>
                <td class="px-4 py-3 text-xs tabular-nums text-gray-500 dark:text-gray-400">{{ formatDate(item.updated_at) }}</td>
                <td class="px-4 py-3">
                  <div class="flex justify-end gap-2">
                    <template v-if="item.last_job && canCancelJob(item.last_job)">
                      <button
                        type="button"
                        data-testid="cancel-job"
                        class="btn btn-secondary btn-sm"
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
                      <button v-if="!item.last_job || !activeJob(item.last_job.status)" type="button" class="btn btn-secondary btn-sm" @click="retry(item)">
                        {{ t('admin.authorizationGuard.retry') }}
                      </button>
                      <button
                        type="button"
                        class="btn btn-secondary btn-sm"
                        @click="inspect(item)"
                      >
                        {{ t('admin.authorizationGuard.inspect') }}
                      </button>
                    </template>
                    <span v-else role="status" class="inline-flex items-center px-2 text-xs text-gray-500 dark:text-gray-400">
                      {{ t('admin.authorizationGuard.registrationDisabled') }}
                    </span>
                    <button type="button" class="btn btn-secondary btn-sm" data-testid="edit-registration" @click="editItem = item">
                      {{ t('common.edit') }}
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <Pagination
          v-if="total > pageSize"
          :page="page"
          :total="total"
          :page-size="pageSize"
          :page-size-options="[20, 50, 100]"
          @update:page="loadRegistrations"
          @update:page-size="pageSize = $event; loadRegistrations(1)"
        />
      </section>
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
import Pagination from '@/common/widgets/data/Pagination.vue'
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
const editDraft = reactive({ enabled: true, auto_recover: true, password: '', totp_secret: '' })
const dialogOpen = computed(() => settingsOpen.value || Boolean(editItem.value))
const workspace = useAuthorizationGuardWorkspace(dialogOpen)
const {
  settings, registrations, total, page, pageSize, loading, saving, settingsError,
  error, operationError, importBusy, lastImport, loadSettings, loadRegistrations, refresh, saveSettings: saveWorkspaceSettings,
  importBatch, retry, inspect, cancel, updateRegistration, isCancelling,
} = workspace
const importReady = computed(() => Boolean(settings.value?.enabled && settings.value.has_key && settings.value.encryption_ready && settings.value.endpoint_url))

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

function jobLabel(status: string) {
  const key = `admin.authorizationGuard.jobStatus.${status}`
  return t(key) === key ? t('admin.authorizationGuard.jobStatus.unknown') : t(key)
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
    const updated = await updateRegistration(editItem.value, {
      enabled: editDraft.enabled,
      auto_recover: editDraft.auto_recover,
      password: editDraft.password || undefined,
      totp_secret: editDraft.totp_secret || undefined,
    })
    if (updated) editItem.value = null
  } finally {
    editSaving.value = false
  }
}

watch(editItem, item => {
  editDraft.password = ''
  editDraft.totp_secret = ''
  operationError.value = ''
  if (!item) return
  editDraft.enabled = item.enabled
  editDraft.auto_recover = item.auto_recover
})
</script>
