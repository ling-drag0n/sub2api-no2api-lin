<template>
  <button
    type="button"
    class="inline-flex min-h-8 max-w-32 items-center gap-1 rounded-md px-1 text-left text-[11px] font-medium leading-4 hover:bg-gray-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 md:min-h-6 dark:hover:bg-dark-700"
    :class="tones[badge.tone]"
    :aria-label="badge.title"
    :title="badge.title"
    aria-haspopup="dialog"
    data-testid="guard-account-badge"
    @click="emit('authorize')"
  >
    <Icon :name="badge.tone === 'active' ? 'shield' : 'shieldExclamation'" size="sm" class="shrink-0" aria-hidden="true" />
    <span class="min-w-0 whitespace-normal break-words">{{ badge.text }}</span>
  </button>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/common/widgets/icons/Icon.vue'
import { visibleGuardReason } from '../../authorizationGuardAccountSupport'
import type { AuthorizationGuardRegistration } from '../../data/datasources/authorizationGuardQueries'

const props = defineProps<{ registration?: AuthorizationGuardRegistration | null }>()
const emit = defineEmits<{ authorize: [] }>()
const { t, tm, rt } = useI18n()

const tones = {
  muted: 'text-gray-600 dark:text-gray-400',
  active: 'text-primary-700 dark:text-primary-300',
  warning: 'text-amber-800 dark:text-amber-300',
}

function status(detail: string, tone: keyof typeof tones, text = detail) {
  return { text, tone, title: `${t('admin.authorizationGuard.accountGuardStatus')} · ${detail}` }
}

// 只取本地词表中已定义的枚举，不把上游返回值当作翻译路径。
function resolveLabel(labels: Record<string, string>, code: string) {
  return Object.prototype.hasOwnProperty.call(labels, code) ? rt(labels[code]) : undefined
}

function reasonStatus(reason: string) {
  const label = resolveLabel(tm('admin.authorizationGuard.reasonCodes'), reason)
  if (!label) return
  if (reason === 'cancelled') return status(label, 'muted')
  const active = ['queued', 'running', 'completed', 'manual_pause_preserved', 'no_issue', 'cache_sync_pending'].includes(reason)
  return status(label, active ? 'active' : 'warning')
}

const badge = computed(() => {
  const registration = props.registration
  if (!registration) {
    return status(t('admin.authorizationGuard.accountNotRegistered'), 'muted', t('admin.authorizationGuard.badgeNotRegistered'))
  }
  const job = registration.last_job
  if (!registration.enabled && !job?.can_cancel) {
    return status(t('admin.authorizationGuard.registrationDisabled'), 'muted', t('admin.authorizationGuard.badgeDisabled'))
  }
  if (!job && !registration.last_reason) {
    return status(t('admin.authorizationGuard.accountReady'), 'active', t('admin.authorizationGuard.badgeReady'))
  }
  // 具体原因优先于通用任务状态，尤其是尚未得到外部确认的取消。
  const guardReason = visibleGuardReason(registration)
  const reason = guardReason || job?.reason
  if (reason && !['queued', 'running', 'completed'].includes(reason)) {
    const result = reasonStatus(reason)
    if (result) return result
  }
  if (!guardReason && job?.status) {
    const label = resolveLabel(tm('admin.authorizationGuard.jobStatus'), job.status)
    if (label) {
      if (['cancelled', 'superseded'].includes(job.status)) return status(label, 'muted')
      return status(label, ['queued', 'running', 'succeeded'].includes(job.status) ? 'active' : 'warning')
    }
  }
  return status(t('admin.authorizationGuard.jobStatus.unknown'), 'warning')
})
</script>
