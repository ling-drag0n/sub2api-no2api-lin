import { computed, onScopeDispose, ref, watch, type Ref } from 'vue'
import {
  cancelAuthorizationGuardJob,
  getAuthorizationGuardSettings,
  inspectAuthorizationGuardRegistration,
  listAuthorizationGuardRegistrations,
  retryAuthorizationGuardRegistration,
  updateAuthorizationGuardRegistration,
  updateAuthorizationGuardSettings,
  type AuthorizationGuardImportRequest,
  type AuthorizationGuardJob,
  type AuthorizationGuardRegistration,
  type AuthorizationGuardSettings,
  type AuthorizationGuardSettingsUpdate,
} from '../../data/datasources/authorizationGuardQueries'
import { importAuthorizationGuard } from '../../authorizationGuardImport'

const ACTIVE_STATUSES = new Set(['queued', 'running', 'retry_wait'])
const ACTIVE_POLL_INTERVAL_MS = 2_000
const IDLE_POLL_INTERVAL_MS = 15_000

export function useAuthorizationGuardWorkspace(dialogOpen: Ref<boolean>) {
  const settings = ref<AuthorizationGuardSettings | null>(null)
  const registrations = ref<AuthorizationGuardRegistration[]>([])
  const total = ref(0)
  const page = ref(1)
  const pageSize = ref(20)
  const query = ref<Record<string, string>>({})
  const loading = ref(false)
  const saving = ref(false)
  const error = ref('')
  const operationError = ref('')
  const settingsError = ref('')
  const importBusy = ref(false)
  const lastImport = ref<{ success: number; failed: number } | null>(null)
  const cancellingJobIDs = ref(new Set<string>())
  let listController: AbortController | undefined
  let pollTimer: number | undefined
  let active = true
  let settingsRequestID = 0

  const activeJobs = computed(() =>
    registrations.value.flatMap(item => item.last_job && ACTIVE_STATUSES.has(item.last_job.status) ? [item.last_job] : []),
  )
  const hasActiveJobs = computed(() => activeJobs.value.length > 0)

  async function loadSettings() {
    if (saving.value) return
    const requestID = ++settingsRequestID
    settingsError.value = ''
    try {
      const next = await getAuthorizationGuardSettings()
      if (!active || requestID !== settingsRequestID) return
      settings.value = next
    } catch {
      if (!active || requestID !== settingsRequestID) return
      settings.value = null
      settingsError.value = 'loadSettingsFailed'
    }
  }

  async function loadRegistrations(nextPage = page.value, background = false) {
    listController?.abort()
    const controller = new AbortController()
    listController = controller
    if (!background) {
      loading.value = true
      error.value = ''
    }
    try {
      const result = await listAuthorizationGuardRegistrations(
        { ...query.value, page: nextPage, page_size: pageSize.value },
        controller.signal,
      )
      if (!active || controller.signal.aborted) return
      page.value = result.page
      total.value = result.total
      registrations.value = result.items
      error.value = ''
    } catch {
      if (!active || controller.signal.aborted) return
      // 轮询失败保留上次成功的表格，下次继续刷新。
      if (background) return
      registrations.value = []
      total.value = 0
      error.value = 'loadRegistrationsFailed'
    } finally {
      if (listController === controller) {
        listController = undefined
        loading.value = false
      }
    }
  }

  async function refresh() {
    await Promise.all([loadSettings(), loadRegistrations()])
  }

  async function saveSettings(input: AuthorizationGuardSettingsUpdate) {
    if (saving.value) return null
    const requestID = ++settingsRequestID
    saving.value = true
    settingsError.value = ''
    try {
      const next = await updateAuthorizationGuardSettings(input)
      if (!active || requestID !== settingsRequestID) return null
      settings.value = next
      return next
    } catch (error: unknown) {
      if (!active || requestID !== settingsRequestID) return null
      const reason = typeof error === 'object' && error !== null && 'reason' in error ? error.reason : undefined
      settingsError.value = reason === 'service_key_required' ? reason : 'save_settings_failed'
      return null
    } finally {
      settingsRequestID++
      if (active) saving.value = false
    }
  }

  async function importBatch(request: AuthorizationGuardImportRequest) {
    if (importBusy.value) return null
    importBusy.value = true
    lastImport.value = null
    try {
      const result = await importAuthorizationGuard(request)
      const failed = result.items.filter(item => !item.registration || !item.job).length
      lastImport.value = { success: result.items.length - failed, failed }
      // 新登记按创建顺序置于首屏，旧筛选或显式排序不应遮住本次提交。
      if (lastImport.value.success > 0) query.value = {}
      await loadRegistrations(1)
      return result
    } finally {
      importBusy.value = false
    }
  }

  async function runOperation<T>(operation: () => Promise<T>): Promise<T | null> {
    operationError.value = ''
    try {
      return await operation()
    } catch {
      operationError.value = 'operationFailed'
      return null
    }
  }

  function retry(registration: AuthorizationGuardRegistration) {
    return runOperation(async () => {
      const job = await retryAuthorizationGuardRegistration(registration.id)
      replaceJob(registration.id, job)
      if (query.value.job_status || query.value.sort_by === 'job_status') await loadRegistrations()
      return job
    })
  }

  function inspect(registration: AuthorizationGuardRegistration) {
    return runOperation(async () => {
      const result = await inspectAuthorizationGuardRegistration(registration.id)
      await loadRegistrations()
      return result
    })
  }

  function cancel(job: AuthorizationGuardJob) {
    if (cancellingJobIDs.value.has(job.id)) return Promise.resolve(null)
    const nextCancelling = new Set(cancellingJobIDs.value)
    nextCancelling.add(job.id)
    cancellingJobIDs.value = nextCancelling
    operationError.value = ''
    return cancelAuthorizationGuardJob(job.id)
      .then(async next => {
        const replaced = registrations.value.map(item =>
          item.last_job?.id === next.id ? { ...item, last_job: next } : item,
        )
        registrations.value = replaced
        // The external service may confirm cancellation asynchronously. Refresh
        // so can_cancel and the pending reason always reflect the projection.
        await loadRegistrations()
        if (error.value === 'loadRegistrationsFailed') registrations.value = replaced
        return next
      })
      .catch(async () => {
        operationError.value = 'operationFailed'
        const previous = registrations.value
        // A cancelled request can lose its HTTP response after the server has
        // committed. Re-read the projection before leaving the row actionable.
        await loadRegistrations()
        if (error.value === 'loadRegistrationsFailed') registrations.value = previous
        return null
      })
      .finally(() => {
        const remaining = new Set(cancellingJobIDs.value)
        remaining.delete(job.id)
        cancellingJobIDs.value = remaining
      })
  }

  function isCancelling(jobID: string) {
    return cancellingJobIDs.value.has(jobID)
  }

  function updateRegistration(
    registration: AuthorizationGuardRegistration,
    input: { enabled?: boolean; auto_recover?: boolean; password?: string; totp_secret?: string; inbox_url?: string },
  ) {
    return runOperation(async () => {
      const next = await updateAuthorizationGuardRegistration(registration.id, {
        revision: registration.revision,
        ...input,
      })
      await loadRegistrations()
      return next
    })
  }

  function replaceJob(registrationID: string, job: AuthorizationGuardJob) {
    registrations.value = registrations.value.map(item =>
      item.id === registrationID ? { ...item, last_job: job, updated_at: job.updated_at } : item,
    )
  }

  function schedulePolling() {
    stopPolling()
    const interval = hasActiveJobs.value ? ACTIVE_POLL_INTERVAL_MS : IDLE_POLL_INTERVAL_MS
    pollTimer = window.setInterval(() => {
      if (document.hidden || dialogOpen.value || importBusy.value || listController) return
      void loadRegistrations(page.value, true)
    }, interval)
  }

  function stopPolling() {
    if (pollTimer === undefined) return
    window.clearInterval(pollTimer)
    pollTimer = undefined
  }

  watch(hasActiveJobs, () => {
    schedulePolling()
  }, { immediate: true })

  onScopeDispose(() => {
    active = false
    settingsRequestID++
    stopPolling()
    listController?.abort()
  })

  return {
    settings, registrations, total, page, pageSize, query, loading, saving,
    error, operationError, settingsError, importBusy, lastImport, activeJobs, hasActiveJobs,
    cancellingJobIDs, isCancelling,
    loadSettings, loadRegistrations, refresh, saveSettings, importBatch,
    retry, inspect, cancel, updateRegistration,
  }
}
