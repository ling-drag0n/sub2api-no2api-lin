<template>
  <div class="flex max-w-full flex-wrap items-center gap-2">
    <div v-if="account.status === 'error'" class="flex flex-col items-center gap-1">
      <span class="badge badge-danger text-xs">
        {{ failure.code ? t('admin.accounts.status.errorWithCode', { code: failure.code }) : t('admin.accounts.status.error') }}
      </span>
      <span v-if="failure.reason" class="max-w-36 whitespace-normal text-center text-[11px] text-gray-600 dark:text-gray-400">
        {{ failure.reason }}
      </span>
    </div>

    <!-- 有明确状态码的临时停调保留详情入口，重叠的 429 / 529 仍显示在右侧。 -->
    <div v-else-if="rateLimitCountdown && !cooldownCode" class="flex flex-col items-center gap-1">
      <span class="badge text-xs badge-warning">{{ t('admin.accounts.status.rateLimited') }}</span>
      <span class="text-[11px] text-gray-600 dark:text-gray-400">
        {{ t('admin.accounts.status.rateLimitedAutoResume', { time: rateLimitCountdown }) }}
      </span>
    </div>

    <div v-else-if="overloadCountdown && !cooldownCode" class="flex flex-col items-center gap-1">
      <span class="badge text-xs badge-danger">{{ t('admin.accounts.status.overloaded') }}</span>
      <span class="text-[11px] text-gray-600 dark:text-gray-400">
        {{ t('common.time.countdown.withSuffix', { time: overloadCountdown }) }}
      </span>
    </div>

    <button
      v-else-if="cooldownUntil"
      type="button"
      class="flex flex-col items-center gap-1 rounded focus-visible:outline-primary-500"
      :title="t('admin.accounts.status.viewTempUnschedDetails')"
      @click="emit('show-temp-unsched', account)"
    >
      <span class="badge badge-warning text-xs">
        {{ t('admin.accounts.status.tempUnschedulable') }}<template v-if="cooldownCode"> · {{ cooldownCode }}</template>
      </span>
      <time
        :datetime="cooldownUntil"
        :title="formatDateTime(cooldownUntil)"
        class="max-w-40 whitespace-normal text-center text-[11px] tabular-nums text-gray-600 dark:text-gray-400"
      >
        {{ t('admin.accounts.status.cooldownEndsAt', { time: formatDateTime(cooldownUntil, shortDateTime) }) }}
      </time>
    </button>
    <div v-else-if="quotaPause" class="flex flex-col items-center gap-1">
      <span class="badge text-xs badge-warning">
        {{ t('admin.accounts.status.quotaPaused', { windows: quotaPauseWindows }) }}
      </span>
      <span v-if="quotaPauseCountdown" class="text-[11px] text-gray-600 dark:text-gray-400">
        {{ t('admin.accounts.status.quotaPausedAutoResume', { time: quotaPauseCountdown }) }}
      </span>
    </div>
    <span
      v-else
      :class="['badge text-xs', statusClass]"
      :title="!account.schedulable ? account.scheduling_disabled_reason || undefined : undefined"
    >
      {{ statusText }}
    </span>

    <HelpTooltip
      v-if="!account.schedulable && account.scheduling_disabled_reason"
      class="!ml-0"
      tabindex="0"
      width-class="w-72 break-words"
      :content="account.scheduling_disabled_reason"
      :aria-label="account.scheduling_disabled_reason"
    >
      <template #trigger>
        <Icon name="infoCircle" size="xs" :stroke-width="2" class="cursor-help text-amber-600 dark:text-amber-400" />
      </template>
    </HelpTooltip>

    <HelpTooltip
      v-if="rateLimitCountdown"
      class="!ml-0"
      tabindex="0"
      width-class="w-56"
      :content="rateLimitHint"
      :aria-label="`429 · ${rateLimitHint}`"
    >
      <template #trigger>
        <span class="inline-flex items-center gap-1 rounded bg-amber-100 px-1.5 py-0.5 text-xs font-medium text-amber-700 dark:bg-amber-900/30 dark:text-amber-400">
          <Icon name="exclamationTriangle" size="xs" :stroke-width="2" />
          429
        </span>
      </template>
    </HelpTooltip>

    <!-- Model Status Indicators (普通限流 / 超量请求中) -->
    <div
      v-if="activeModelStatuses.length > 0"
      :class="[
        activeModelStatuses.length <= 4
          ? 'flex flex-col gap-1'
          : activeModelStatuses.length <= 8
            ? 'columns-2 gap-x-2'
            : 'columns-3 gap-x-2'
      ]"
    >
      <HelpTooltip
        v-for="item in activeModelStatuses"
        :key="`${item.kind}-${item.model}`"
        class="mb-1 !ml-0 !flex w-fit max-w-full break-inside-avoid"
        tabindex="0"
        width-class="w-72 break-words"
        :content="modelStatusHint(item)"
        :aria-label="modelStatusHint(item)"
      >
        <template #trigger>
          <span
            class="inline-flex items-center gap-1 whitespace-normal rounded px-1.5 py-0.5 text-xs font-medium [overflow-wrap:anywhere]"
            :class="item.kind === 'credits_exhausted'
              ? 'bg-red-100 text-red-700 dark:bg-red-900/30 dark:text-red-400'
              : item.kind === 'credits_active'
                ? 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-400'
                : 'bg-purple-100 text-purple-700 dark:bg-purple-900/30 dark:text-purple-400'"
          >
            <span v-if="item.kind === 'credits_active'">⚡</span>
            <Icon v-else name="exclamationTriangle" size="xs" :stroke-width="2" />
            {{ item.kind === 'credits_exhausted' ? t('admin.accounts.status.creditsExhausted') : formatScopeName(item.model) }}
            <span class="shrink-0 text-[10px] opacity-70">{{ statusCountdown(item.reset_at) }}</span>
          </span>
        </template>
      </HelpTooltip>
    </div>

    <HelpTooltip
      v-if="overloadCountdown"
      class="!ml-0"
      tabindex="0"
      width-class="w-56"
      :content="overloadHint"
      :aria-label="`529 · ${overloadHint}`"
    >
      <template #trigger>
        <span class="inline-flex items-center gap-1 rounded bg-red-100 px-1.5 py-0.5 text-xs font-medium text-red-700 dark:bg-red-900/30 dark:text-red-400">
          <Icon name="exclamationTriangle" size="xs" :stroke-width="2" />
          529
        </span>
      </template>
    </HelpTooltip>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import HelpTooltip from '@/common/widgets/feedback/HelpTooltip.vue'
import Icon from '@/common/widgets/icons/Icon.vue'
import type { Account } from '@/types'
import { formatCountdown, formatDateTime, formatDateTimeToMinute, formatTime } from '@/core/utils/format'
import { accountStatusLabel } from '@/features/admin-accounts/presentation/accountLocale'
import { accountCooldownWindows, accountFailureDisplay, accountQuotaPauseIsActive, cooldownStatusCode } from '../accountFailureDisplay'
import { useAccountStatusNow } from '../composables/useAccountStatusNow'

const { t } = useI18n()

const props = defineProps<{
  account: Account
}>()

const emit = defineEmits<{
  (e: 'show-temp-unsched', account: Account): void
}>()

const failure = computed(() => accountFailureDisplay(t, props.account.error_message))
const now = useAccountStatusNow()
const shortDateTime: Intl.DateTimeFormatOptions = {
  month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false,
}

// 仅有时间窗口的 active 账号订阅时钟；到期无需等待列表刷新或 ETag 变化。
function remainingMs(until: string | null) {
  if (props.account.status !== 'active' || !until) return 0
  const ms = Date.parse(until) - now.value
  return ms > 0 ? ms : 0
}

function statusCountdown(until: string | null) {
  const ms = remainingMs(until)
  if (!ms) return null
  return ms <= 60_000 ? `${Math.ceil(ms / 1000)}s` : formatCountdown(until)
}

const windows = computed(() => accountCooldownWindows(props.account))
const cooldownUntil = computed(() => {
  const until = windows.value.temporary
  return remainingMs(until) ? until : null
})
const cooldownCode = computed(() => cooldownUntil.value ? cooldownStatusCode(props.account.temp_unschedulable_reason) : undefined)
const rateLimitCountdown = computed(() => statusCountdown(windows.value.rateLimit))
const overloadCountdown = computed(() => statusCountdown(windows.value.overload))
const quotaPause = computed(() => props.account.quota_pause && accountQuotaPauseIsActive(props.account, now.value)
  ? props.account.quota_pause : null)
const quotaPauseWindows = computed(() => quotaPause.value?.windows.join(' / ') ?? '')
const quotaPauseCountdown = computed(() => quotaPause.value?.until ? statusCountdown(quotaPause.value.until) : null)
const rateLimitHint = computed(() => t('admin.accounts.status.rateLimitedUntil', { time: formatDateTime(props.account.rate_limit_reset_at) }))
const overloadHint = computed(() => t('admin.accounts.status.overloadedUntil', { time: formatTime(props.account.overload_until) }))

type AccountModelStatusItem = {
  kind: 'rate_limit' | 'credits_exhausted' | 'credits_active'
  model: string
  reset_at: string
}

function modelStatusHint(item: AccountModelStatusItem) {
  const time = formatDateTimeToMinute(item.reset_at)
  if (item.kind === 'credits_exhausted') return t('admin.accounts.status.creditsExhaustedUntil', { time })
  const model = formatScopeName(item.model)
  return item.kind === 'credits_active'
    ? t('admin.accounts.status.modelCreditOveragesUntil', { model, time })
    : t('admin.accounts.status.modelRateLimitedUntil', { model, time })
}

// Computed: active model statuses (普通模型限流 + 积分耗尽 + 走积分中)
const activeModelStatuses = computed<AccountModelStatusItem[]>(() => {
  const extra = props.account.extra as Record<string, unknown> | undefined
  const modelLimits = windows.value.models
  const items: AccountModelStatusItem[] = []

  if (!modelLimits) return items

  // 检查 AICredits key 是否生效（积分是否耗尽）
  const aiCreditsEntry = modelLimits['AICredits']
  const hasActiveAICredits = aiCreditsEntry && remainingMs(aiCreditsEntry.rate_limit_reset_at) > 0
  const allowOverages = !!(extra?.allow_overages)

  for (const [model, info] of Object.entries(modelLimits)) {
    if (!remainingMs(info.rate_limit_reset_at)) continue

    if (model === 'AICredits') {
      // AICredits key → 积分已用尽
      items.push({ kind: 'credits_exhausted', model, reset_at: info.rate_limit_reset_at })
    } else if (allowOverages && !hasActiveAICredits) {
      // 普通模型限流 + overages 启用 + 积分可用 → 正在走积分
      items.push({ kind: 'credits_active', model, reset_at: info.rate_limit_reset_at })
    } else {
      // 普通模型限流
      items.push({ kind: 'rate_limit', model, reset_at: info.rate_limit_reset_at })
    }
  }

  return items
})

const formatScopeName = (scope: string): string => {
  const aliases: Record<string, string> = {
    // Claude 系列
    'claude-fable-5-2': 'CFable52',
    'claude-mythos-5-2': 'CMythos52',
    'claude-fable-5-1': 'CFable51',
    'claude-fable-5': 'CFable5',
    'claude-opus-4-6': 'COpus46',
    'claude-opus-4-6-thinking': 'COpus46T',
    'claude-opus-4-7': 'COpus47',
    'claude-opus-5-6': 'COpus56',
    'claude-sonnet-5-6': 'CSon56',
    'claude-opus-4-8': 'COpus48',
    'claude-opus-5': 'COpus5',
    'claude-sonnet-4-6': 'CSon46',
    'claude-sonnet-4-5': 'CSon45',
    'claude-sonnet-4-5-thinking': 'CSon45T',
    'claude-sonnet-5': 'CSon5',
    // Gemini 2.5 系列
    'gemini-2.5-flash': 'G25F',
    'gemini-2.5-flash-lite': 'G25FL',
    'gemini-2.5-flash-thinking': 'G25FT',
    'gemini-2.5-pro': 'G25P',
    'gemini-2.5-flash-image': 'G25I',
    // Gemini 3.5 系列
    'gemini-3.5-flash': 'G35F',
    // Gemini 3 系列
    'gemini-3-flash': 'G3F',
    'gemini-3.1-pro-high': 'G3PH',
    'gemini-3.1-pro-low': 'G3PL',
    'gemini-3-pro-image': 'G3PI',
    'gemini-3.1-flash-image': 'G31FI',
    // 其他
    'gpt-oss-120b-medium': 'GPT120',
    'tab_flash_lite_preview': 'TabFL',
    // 旧版 scope 别名（兼容）
    claude: 'Claude',
    claude_sonnet: 'CSon',
    claude_opus: 'COpus',
    claude_haiku: 'CHaiku',
    gemini_text: 'Gemini',
    gemini_image: 'GImg',
    gemini_flash: 'GFlash',
    gemini_pro: 'GPro',
  }
  return aliases[scope] || scope
}

const isQuotaExceeded = computed(() => {
  const exceeded = (used?: number | null, limit?: number | null) =>
    typeof limit === 'number' && limit > 0 && typeof used === 'number' && used >= limit
  return (
    exceeded(props.account.quota_used, props.account.quota_limit) ||
    exceeded(props.account.quota_daily_used, props.account.quota_daily_limit) ||
    exceeded(props.account.quota_weekly_used, props.account.quota_weekly_limit)
  )
})

// Computed: status badge class
const statusClass = computed(() => {
  if (props.account.status !== 'active') {
    return 'badge-gray'
  }
  if (isQuotaExceeded.value) {
    return 'badge-warning'
  }
  if (!props.account.schedulable) {
    return 'badge-gray'
  }
  return 'badge-success'
})

// Computed: status text
const statusText = computed(() => {
  if (props.account.status !== 'active') {
    return accountStatusLabel(t, props.account.status)
  }
  if (isQuotaExceeded.value) {
    return t('admin.accounts.status.quotaExceeded')
  }
  if (!props.account.schedulable) {
    return t('admin.accounts.status.paused')
  }
  return accountStatusLabel(t, props.account.status)
})
</script>
