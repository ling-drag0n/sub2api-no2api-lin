<template>
  <div v-if="visible" class="w-full min-w-0 max-w-full space-y-1.5 whitespace-normal text-left text-[11px] leading-4 text-gray-700 dark:text-gray-200 md:w-[304px]">
    <div class="flex min-w-0 items-center justify-end gap-2">
      <AccountUsageProbeSection
        :account="account"
        :fallback="rateLimitWindows.length ? quotaSource : t('admin.accounts.openaiQuotaReset.noSnapshot')"
      />
      <span
        v-if="liveLabel"
        data-testid="openai-live-status"
        class="inline-flex shrink-0 items-center"
        :class="displayedLiveTransport === 'websocket' ? 'text-emerald-600 dark:text-emerald-400'
          : displayedLiveTransport === 'connecting' ? 'text-amber-600 dark:text-amber-400' : 'text-gray-500 dark:text-gray-400'"
        :title="liveLabel"
      >
        <svg width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.6" viewBox="0 0 16 16" aria-hidden="true">
          <path d="M2 11V9m4 2V6m4 5V3m4 8V1" stroke-linecap="round" />
          <path v-if="displayedLiveTransport === 'timeout' || displayedLiveTransport === 'failed'" d="M1 1l14 14" stroke-linecap="round" />
        </svg>
        <span class="sr-only">{{ liveLabel }}</span>
      </span>
      <slot name="pre-actions" :busy="busy" :loading="loading" :query-title="queryTitle">
        <button
          type="button"
          data-testid="openai-primary-query"
          class="inline-flex shrink-0 items-center gap-1 rounded py-0.5 font-medium text-blue-600 hover:underline disabled:opacity-50 dark:text-blue-400"
          :disabled="busy"
          :title="queryTitle"
          @click="handleQuery"
        >
          <svg class="h-3 w-3" :class="{ 'animate-spin': loading }" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
            <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15" />
          </svg>
          {{ t('admin.accounts.usageWindow.activeQuery') }}
        </button>
      </slot>
    </div>

    <AccountUsageWindowPanel
      :windows="mainWindows"
      :five-hour="localWindowStats?.five_hour"
      :seven-day="localWindowStats?.seven_day"
      :format-reset-title="formatRateLimitResetTitle"
    />

    <div class="flex flex-wrap items-center justify-between gap-x-1.5 gap-y-1 whitespace-nowrap">
      <span
        data-testid="openai-reset-credit-count"
        class="inline-flex items-center gap-1 font-medium tabular-nums"
        :title="countButtonTitle"
        aria-live="polite"
      >
        <svg class="hidden h-3.5 w-3.5 text-gray-500 dark:text-gray-400 md:block" fill="none" stroke="currentColor" viewBox="0 0 16 16" aria-hidden="true">
          <rect x="1" y="3" width="14" height="10" rx="1.5" />
          <path d="M1 6h14M3 10h4" />
        </svg>
        {{ t('admin.accounts.openaiQuotaReset.count') }} {{ availableResetCount ?? '—' }}
      </span>
      <button
        v-if="!isShadow"
        type="button"
        role="switch"
        data-testid="openai-auto-credit-toggle"
        :aria-checked="autoEnabled"
        :aria-label="t('admin.accounts.autoResetCredit.title')"
        :title="`${t('admin.accounts.autoResetCredit.title')} · ${autoConditions}`"
        :disabled="busy"
        class="inline-flex items-center gap-1 rounded py-1 font-medium focus-visible:ring-2 focus-visible:ring-primary-500 disabled:opacity-50"
        :class="autoEnabled ? 'text-teal-700 dark:text-teal-300' : 'text-gray-500 dark:text-gray-400'"
        @click="toggleAuto"
      >
        <span class="inline-flex h-3.5 w-6 items-center rounded-full p-0.5" :class="autoEnabled ? 'bg-teal-600' : 'bg-gray-400 dark:bg-dark-500'">
          <span class="h-2.5 w-2.5 rounded-full bg-white shadow-sm transition-transform" :class="{ 'translate-x-2.5': autoEnabled }" />
        </span>
        {{ autoLabel }}
      </button>
      <button
        type="button"
        data-testid="openai-reset-button"
        class="rounded-md bg-orange-50 px-1.5 py-0.5 font-medium text-orange-700 hover:bg-orange-100 disabled:cursor-not-allowed disabled:bg-gray-100 disabled:text-gray-400 dark:bg-orange-900/30 dark:text-orange-300 dark:disabled:bg-dark-800 dark:disabled:text-gray-500"
        :disabled="busy || !canReset"
        :title="resetButtonTitle"
        @click="openResetConfirm"
      >
        {{ resetting ? t('admin.accounts.autoResetCredit.status.resetting') : t('admin.accounts.openaiQuotaReset.reset') }}
      </button>
      <OpenAICreditsBadge :account="account" :usage="data" class="!px-0" />
      <button
        type="button"
        data-testid="openai-usage-details-toggle"
        class="inline-flex items-center gap-0.5 rounded py-1 text-blue-600 hover:underline dark:text-blue-400"
        :aria-expanded="detailsOpen"
        :aria-controls="detailsId"
        @click="detailsOpen = !detailsOpen"
      >
        {{ t('admin.accounts.openaiQuotaReset.details') }}
        <span v-if="extraWindows.length" :title="t('admin.accounts.openaiQuotaReset.extraWindows')">+{{ extraWindows.length }}</span>
        <svg class="h-3 w-3 transition-transform" :class="{ '-scale-y-100': detailsOpen }" fill="none" viewBox="0 0 16 16" stroke="currentColor" stroke-width="1.6" aria-hidden="true">
          <path d="m3 6 5 5 5-5" stroke-linecap="round" stroke-linejoin="round" />
        </svg>
      </button>
    </div>

    <div v-if="autoError" role="alert" class="break-words text-red-600 dark:text-red-400">{{ autoError }}</div>
    <OpenAIAutoResetCreditStatus v-if="autoNeedsAttention" :account="account" />
    <div v-if="expiringSoon" class="text-amber-700 dark:text-amber-300" role="status">
      {{ t('admin.accounts.openaiQuotaReset.expiring', { time: formatResetCreditExpiry(expiringSoon, 'short') }) }}
    </div>

    <div
      v-if="detailsOpen"
      :id="detailsId"
      data-testid="openai-usage-details"
      class="space-y-1.5 rounded-lg bg-gray-50 px-2.5 py-2 ring-1 ring-inset ring-gray-200 [overflow-wrap:anywhere] dark:bg-dark-800 dark:ring-dark-700"
    >
      <div class="quota-line">
        <span>{{ t('admin.accounts.openaiQuotaReset.source') }}</span>
        <span>{{ rateLimitWindows.length ? quotaSource : t('admin.accounts.openaiQuotaReset.noSnapshot') }}<template v-if="liveLabel"> · {{ liveLabel }}</template></span>
      </div>
      <div v-if="rateLimitWindows.length" class="quota-line tabular-nums" data-testid="openai-quota-observed-at">
        <span>{{ t('admin.accounts.usageWindow.quotaObservedAt') }}</span>
        <time v-if="quotaObservedAt" :datetime="quotaObservedAt">{{ formatDateTime(quotaObservedAt) }}</time>
        <span v-else>{{ t('admin.accounts.usageWindow.quotaObservationUnknown') }}</span>
      </div>
      <div v-if="resetCreditExpirations.length" class="quota-line" data-testid="reset-credit-expiry-details">
        <span>{{ t('admin.accounts.openaiQuotaReset.expirationDetails') }}</span>
        <span class="flex flex-1 flex-wrap justify-end gap-x-2 gap-y-0.5 tabular-nums">
          <time
            v-for="(expiresAt, index) in resetCreditExpirations"
            :key="`${expiresAt}-${index}`"
            :datetime="expiresAt"
            :title="t('admin.accounts.openaiQuotaReset.expiresAtFull', { time: formatResetCreditExpiry(expiresAt, 'full') })"
            class="whitespace-nowrap"
            :class="{ 'text-gray-500 line-through': getResetCreditExpiryTime(expiresAt) <= resetClock }"
          >{{ formatResetCreditExpiry(expiresAt, 'short') }}</time>
        </span>
      </div>
      <template v-if="!isShadow">
        <div class="quota-line">
          <span>{{ t('admin.accounts.autoResetCredit.conditions') }}</span>
          <span><template v-if="!autoEnabled">{{ t('admin.accounts.autoResetCredit.off') }} · </template>{{ autoConditions }}</span>
        </div>
        <div v-if="autoEnabled && (!account.schedulable || account.status !== 'active')" class="text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.autoResetCredit.inactive') }}
        </div>
        <OpenAIAutoResetCreditStatus v-if="!autoNeedsAttention" :account="account" />
      </template>
      <AccountUsageProbeSection :account="account" summary />
      <div v-if="extraWindows.length" data-testid="openai-extra-windows" class="space-y-1">
        <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.openaiQuotaReset.extraWindows') }}</span>
        <div v-for="window in extraWindows" :key="window.key" :data-testid="`openai-rate-limit-${window.key}`">
          <div v-if="window.rawDetails != null" class="break-all font-mono text-[10px]">
            {{ window.label }}: {{ window.rawDetails }}
          </div>
          <UsageProgressBar
            v-else
            :title="`${window.label} · ${formatRateLimitResetTitle(window.resetsAt)}`"
            :label="window.label"
            :utilization="window.usedPercent"
            :resets-at="window.resetsAt"
            :color="window.color"
            show-now-when-idle
            stretch
          />
        </div>
      </div>
      <div
        v-if="serverTokenUsage"
        data-testid="openai-server-token-usage"
        class="space-y-1 rounded border border-blue-100 bg-blue-50/60 px-1.5 py-1 text-gray-600 dark:border-blue-900/50 dark:bg-blue-950/20 dark:text-gray-300"
      >
        <div class="font-medium text-blue-700 dark:text-blue-300">
          {{ t('admin.accounts.openaiQuotaReset.serverUsage') }}
        </div>
        <div class="flex flex-col gap-y-0.5 tabular-nums">
          <span v-if="serverTokenUsage.current_reset_cycle_tokens != null">
            {{ t('admin.accounts.openaiQuotaReset.serverUsageFields.currentResetCycleTokens') }}<template v-if="serverTokenUsage.current_reset_cycle_window_minutes"> ({{ formatWindowDuration(serverTokenUsage.current_reset_cycle_window_minutes) }})</template>: {{ formatServerCount(serverTokenUsage.current_reset_cycle_tokens) }}<template v-if="serverTokenUsage.current_reset_cycle_approximate"> ({{ t('admin.accounts.openaiQuotaReset.serverUsageFields.approximate') }})</template>
          </span>
          <span v-if="serverTokenUsage.summary?.lifetime_tokens != null">
            {{ t('admin.accounts.openaiQuotaReset.serverUsageFields.lifetimeTokens') }}: {{ formatServerCount(serverTokenUsage.summary.lifetime_tokens) }}
          </span>
          <span v-if="serverTokenUsage.summary?.peak_daily_tokens != null">
            {{ t('admin.accounts.openaiQuotaReset.serverUsageFields.peakDailyTokens') }}: {{ formatServerCount(serverTokenUsage.summary.peak_daily_tokens) }}
          </span>
          <span v-if="serverTokenUsage.summary?.longest_running_turn_seconds != null">
            {{ t('admin.accounts.openaiQuotaReset.serverUsageFields.longestRunningTurnSec') }}: {{ serverTokenUsage.summary.longest_running_turn_seconds }}s
          </span>
          <span v-if="serverTokenUsage.summary?.current_streak_days != null">
            {{ t('admin.accounts.openaiQuotaReset.serverUsageFields.currentStreakDays') }}: {{ serverTokenUsage.summary.current_streak_days }}d
          </span>
          <span v-if="serverTokenUsage.summary?.longest_streak_days != null">
            {{ t('admin.accounts.openaiQuotaReset.serverUsageFields.longestStreakDays') }}: {{ serverTokenUsage.summary.longest_streak_days }}d
          </span>
        </div>
        <details
          v-if="serverTokenUsage.daily_usage_buckets?.length"
          data-testid="openai-server-daily-buckets"
          class="text-gray-500 dark:text-gray-400"
        >
          <summary class="cursor-pointer select-none font-medium text-blue-700 hover:underline dark:text-blue-300">
            {{ t('admin.accounts.openaiQuotaReset.serverUsageFields.dailyBucketsSummary', { count: serverTokenUsage.daily_usage_buckets.length }) }}
          </summary>
          <div class="mt-0.5 flex flex-col gap-y-0.5 pl-2 tabular-nums">
            <span v-for="bucket in serverTokenUsage.daily_usage_buckets" :key="bucket.start_date">
              {{ t('admin.accounts.openaiQuotaReset.serverUsageFields.dailyBucket') }} {{ bucket.start_date }}: {{ formatServerCount(bucket.tokens) }}
            </span>
          </div>
        </details>
      </div>
    </div>

    <!-- Error / success feedback -->
    <div
      v-if="error"
      role="alert"
      class="break-words text-red-600 dark:text-red-400"
      :title="error"
    >
      <span v-if="quotaRefreshFailed">{{ t(rateLimitWindows.length > 0 ? 'admin.accounts.usageWindow.quotaRefreshFailedCached' : 'admin.accounts.usageWindow.quotaRefreshFailedUnknown') }}</span>
      {{ detailsOpen ? error : truncatedError }}
    </div>
    <div
      v-else-if="resetWarning"
      class="text-[10px] text-amber-600 dark:text-amber-400"
    >
      {{ resetWarning }}
    </div>
    <div
      v-else-if="resetMessage"
      class="text-[10px] text-emerald-600 dark:text-emerald-400"
    >
      {{ resetMessage }}
    </div>

    <ConfirmDialog
      v-if="showAutoConfirm"
      :show="showAutoConfirm"
      :title="t('admin.accounts.autoResetCredit.title')"
      :message="t('admin.accounts.autoResetCredit.confirmEnable', { name: account.name, conditions: autoConditions })"
      danger
      @confirm="confirmAuto"
      @cancel="showAutoConfirm = false"
    />
    <ConfirmDialog
      v-if="showResetConfirm"
      :show="showResetConfirm"
      :title="t('admin.accounts.openaiQuotaReset.confirmTitle')"
      :message="t('admin.accounts.openaiQuotaReset.confirmMessage', { name: account.name, count: availableResetCount })"
      :confirm-text="t('admin.accounts.openaiQuotaReset.reset')"
      :cancel-text="t('common.cancel')"
      danger
      @confirm="confirmReset"
      @cancel="showResetConfirm = false"
    />
  </div>
</template>

<script setup lang="ts">
import OpenAIAutoResetCreditStatus from './OpenAIAutoResetCreditStatus.vue'
import AccountUsageProbeSection from './AccountUsageProbeSection.vue'
import AccountUsageWindowPanel from './AccountUsageWindowPanel.vue'
import { ref, computed, watch, useId, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import { extractApiErrorCode, extractApiErrorMetadata } from '@/core/utils/apiError'
import { openAIUsageIdentity } from '@/core/utils/accountUsageRefresh'
import type { Account, WindowStats } from '@/types'
import {
  refreshOpenAIQuota,
  resetOpenAIQuota
} from '@/features/admin-accounts/data/datasources/adminAccountsDatasource'
import type {
  OpenAIAppServerRateLimitBucket,
  OpenAIQuotaRefreshResult,
  OpenAIQuotaUsage,
  OpenAIQuotaResetResult
} from '@/features/admin-accounts/data/dtos/openAIQuotaDtos'
import type { OpenAIUsageLiveTransport } from '../composables/useAccountsOpenAIUsagePush'
import ConfirmDialog from '@/common/widgets/feedback/ConfirmDialog.vue'
import { formatCompactNumber, formatDateTime } from '@/core/utils/format'
import UsageProgressBar from './UsageProgressBar.vue'
import OpenAICreditsBadge from './OpenAICreditsBadge.vue'
import { useAutoResetCreditSwitch } from '../composables/useAutoResetCreditSwitch'
import { selectMainRateLimitWindows } from './usageWindowDisplay'
import type { RateLimitColor, RateLimitDisplayWindow } from './usageWindowDisplay'

const props = defineProps<{
  account: Account
  now?: number
  localWindowStats?: {
    five_hour?: WindowStats | null
    seven_day?: WindowStats | null
  } | null
  /** Refresh local request/token/cost counters with the upstream snapshot. */
  queryLocalUsage?: () => Promise<void>
  externalQuotaResult?: OpenAIQuotaRefreshResult | null
  liveQuotaResult?: OpenAIQuotaUsage | null
  liveTransport?: OpenAIUsageLiveTransport
}>()

const emit = defineEmits<{
  'account-updated': [account: Account]
  'account-error': [failure: { id: number; message: string }]
  'quota-updated': [usage: OpenAIQuotaUsage]
}>()

const { t } = useI18n()
const detailsId = useId()
const detailsOpen = ref(false)
const {
  autoEnabled, autoLabel, autoConditions, autoError, showAutoConfirm, savingAuto, toggleAuto, confirmAuto,
} = useAutoResetCreditSwitch(() => props.account, next => emit('account-updated', next))
const queryTitle = computed(() => autoEnabled.value
  ? t('admin.accounts.autoResetCredit.queryHint', { conditions: autoConditions.value })
  : t('admin.accounts.usageWindow.activeQueryOpenAI'))
const autoNeedsAttention = computed(() => {
  const state = props.account.extra?.codex_auto_reset_credit_state
  return autoEnabled.value && (state?.status === 'failed' || state?.status === 'no_credit' || !!state?.error_code)
})

// Visible only for OpenAI OAuth accounts.
const visible = computed(() => props.account.platform === 'openai' && props.account.type === 'oauth')
const isShadow = computed(() => props.account.parent_account_id != null)
const sparkID = 'codex_bengalfox'

const loading = ref(false)
const resetting = ref(false)
const busy = computed(() => loading.value || resetting.value || savingAuto.value)
const error = ref<string | null>(null)
const quotaRefreshFailed = ref(false)
const resetCheckedAt = ref(0)
const resetClock = computed(() => Math.max(props.now ?? Date.now(), resetCheckedAt.value))
let awaitingCreditRefresh = false
let quotaQueryVersion = 0
onBeforeUnmount(() => { quotaQueryVersion++ })
const usageIdentity = computed(() => openAIUsageIdentity(props.account))
const data = ref<OpenAIQuotaUsage | null>(null)
const resetMessage = ref<string | null>(null)
const resetWarning = ref<string | null>(null)
const showResetConfirm = ref(false)

const displayedLiveTransport = computed(() => props.liveTransport ?? 'polling')
const liveLabel = computed(() => {
  switch (displayedLiveTransport.value) {
    case 'websocket': return t('admin.accounts.upstreamUsage.live')
    case 'connecting': return t('admin.accounts.upstreamUsage.connecting')
    case 'timeout': return t('admin.accounts.upstreamUsage.connectionTimeout')
    case 'failed': return t('admin.accounts.upstreamUsage.connectionFailed')
    default: return ''
  }
})

// 与后端 BuildCodexSparkWindowExtraUpdates 一致：显式计量项优先，绝不借用母账号的主桶。
function selectQuotaWindows(quota: OpenAIQuotaUsage): OpenAIQuotaUsage {
  if (!isShadow.value) return quota
  const limit = quota.additional_rate_limits?.find(item => item.metered_feature === sparkID)?.rate_limit
  const bucket = (quota.rate_limits_by_limit_id ?? quota.rateLimitsByLimitId)?.[sparkID]
  return {
    ...quota,
    rate_limit: limit, rateLimit: undefined,
    rate_limits_by_limit_id: !limit && bucket != null ? { [sparkID]: bucket } : undefined,
    rateLimitsByLimitId: undefined,
  }
}

// 额度采样只有秒精度。同秒内按推送顺序更新；手查只能替换发起时看到的快照。
function applyQuota(
  quota: OpenAIQuotaUsage,
  origin: 'live' | 'batch' | 'query' | 'reset' | 'list',
  atStart?: OpenAIQuotaUsage | null,
) {
  const current = data.value
  const preferEqual = origin === 'live' || current === atStart
  let next: OpenAIQuotaUsage = { ...selectQuotaWindows(quota), source: 'active' }
  if (current?.source === 'active' && (quota.fetched_at < current.fetched_at ||
    (quota.fetched_at === current.fetched_at && !preferEqual))) {
    // 同秒列表可能只更新了独立的卡片快照；用卡成功也必须废弃消费前的卡数。
    const cardsChanged = origin === 'list' && quota.fetched_at === current.fetched_at && quota.rate_limit_reset_credits
    if (origin !== 'reset' && !cardsChanged) return
    next = { ...current, rate_limit_reset_credits: quota.rate_limit_reset_credits }
  } else if (origin === 'live' || origin === 'list') {
    // 仅推送额度条时保留已知卡数；显式 null 表示未知。
    if (quota.rate_limit_reset_credits === undefined) next.rate_limit_reset_credits = current?.rate_limit_reset_credits
    next.server_token_usage ??= current?.server_token_usage
  }
  data.value = next
  if (origin === 'list') return
  if (quota.rate_limit_reset_credits) awaitingCreditRefresh = false
  error.value = null
  quotaRefreshFailed.value = false
  emit('quota-updated', next)
}

const quotaNumber = (value: unknown): number | null => {
  if (typeof value !== 'number' && (typeof value !== 'string' || !value.trim())) return null
  const parsed = typeof value === 'number' ? value : Number(value)
  return Number.isFinite(parsed) ? parsed : null
}

const quotaResetUnixSeconds = (value: unknown): number | undefined => {
  if (typeof value !== 'string' || value.trim() === '') return undefined
  const milliseconds = Date.parse(value)
  return Number.isNaN(milliseconds) ? undefined : Math.floor(milliseconds / 1000)
}

const readCachedResetCredits = (account: Account): OpenAIQuotaUsage | null => {
  if (awaitingCreditRefresh) return null
  const cached = account.extra?.codex_reset_credit_snapshot
  if (!cached || typeof cached !== 'object' || Array.isArray(cached)) return null

  const { available_count: count, credits: rawCredits } = cached as {
    available_count?: unknown
    credits?: unknown
  }
  if (typeof count !== 'number' || !Number.isSafeInteger(count) || count < 0) return null

  const now = resetClock.value
  const credits: { expires_at?: string }[] = []
  if (Array.isArray(rawCredits)) {
    for (const credit of rawCredits) {
      if (!credit || typeof credit !== 'object') continue
      const expiresAt = (credit as { expires_at?: unknown }).expires_at
      if (typeof expiresAt !== 'string' || expiresAt.trim() === '') continue
      const expiryTime = new Date(expiresAt).getTime()
      if (!Number.isFinite(expiryTime) || expiryTime <= now) continue
      credits.push({ expires_at: expiresAt })
    }
  }

  const availableCount = Math.min(count, credits.length)
  if (count > 0 && availableCount <= 0) return null
  return {
    fetched_at: 0,
    rate_limit_reset_credits: {
      available_count: availableCount,
      credits: credits.slice(0, availableCount)
    }
  }
}

const readPersistedQuotaSnapshot = (account: Account): OpenAIQuotaUsage | null => {
  const raw = account.extra?.codex_rate_limit_snapshot
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null

  const snapshot = raw as Record<string, unknown>
  const rateLimits = snapshot.rate_limits_by_limit_id ?? snapshot.rateLimitsByLimitId
  const rateLimit = snapshot.rate_limit ?? snapshot.rateLimit
  const hasBuckets = rateLimits && typeof rateLimits === 'object' && !Array.isArray(rateLimits) && Object.keys(rateLimits).length > 0
  const hasLegacyBucket = rateLimit && typeof rateLimit === 'object' && !Array.isArray(rateLimit)
  const additional = Array.isArray(snapshot.additional_rate_limits) ? snapshot.additional_rate_limits : undefined
  if (!hasBuckets && !hasLegacyBucket && !additional?.length) return null

  const fetchedAt = Number(snapshot.fetched_at ?? snapshot.fetchedAt ?? 0)
  const quota: OpenAIQuotaUsage = {
    // 持久化的是额度桶，不是积分查询结果。积分使用独立的 codex_credits_snapshot。
    fetched_at: Number.isFinite(fetchedAt) ? fetchedAt : 0,
    additional_rate_limits: additional,
    rate_limits_by_limit_id: hasBuckets
      ? rateLimits as OpenAIQuotaUsage['rate_limits_by_limit_id']
      : undefined,
    rate_limit: hasLegacyBucket ? rateLimit as OpenAIQuotaUsage['rate_limit'] : undefined
  }
  // 旧影子快照可能只有母账号额度。这时退回影子行自己的规范化字段。
  if (isShadow.value) {
    const { rate_limit, rate_limits_by_limit_id } = selectQuotaWindows(quota)
    if (!rate_limit && !rate_limits_by_limit_id) return null
  }
  return quota
}

const readPassiveQuotaSnapshot = (account: Account): OpenAIQuotaUsage | null => {
  const extra = account.extra
  if (!extra) return null

  const fiveHourUsed = quotaNumber(extra.codex_5h_used_percent)
  const sevenDayUsed = quotaNumber(extra.codex_7d_used_percent)
  if (fiveHourUsed == null && sevenDayUsed == null) return null

  const fiveHourMinutes = quotaNumber(extra.codex_5h_window_minutes) ?? 300
  const sevenDayMinutes = quotaNumber(extra.codex_7d_window_minutes) ?? 10080
  const fiveHourReset = quotaResetUnixSeconds(extra.codex_5h_reset_at)
  const sevenDayReset = quotaResetUnixSeconds(extra.codex_7d_reset_at)
  const nowSeconds = Math.floor(Date.now() / 1000)
  const primary = sevenDayUsed == null ? undefined : {
    used_percent: sevenDayReset != null && sevenDayReset <= nowSeconds ? 0 : sevenDayUsed,
    window_duration_mins: sevenDayMinutes,
    resets_at: sevenDayReset
  }
  const secondary = fiveHourUsed == null ? undefined : {
    used_percent: fiveHourReset != null && fiveHourReset <= nowSeconds ? 0 : fiveHourUsed,
    window_duration_mins: fiveHourMinutes,
    resets_at: fiveHourReset
  }
  return {
    source: 'passive',
    fetched_at: typeof extra.codex_usage_updated_at === 'string'
      ? quotaResetUnixSeconds(extra.codex_usage_updated_at) ?? 0
      : 0,
    rate_limits_by_limit_id: {
      codex: {
        limit_id: 'codex',
        limit_name: 'codex',
        primary,
        secondary
      }
    }
  }
}

const syncAccountQuota = (creditsChanged = true) => {
  const snapshot = readPersistedQuotaSnapshot(props.account)
  const credits = creditsChanged || data.value?.source !== 'active' ? readCachedResetCredits(props.account) : null
  if (snapshot) {
    snapshot.rate_limit_reset_credits = credits?.rate_limit_reset_credits
    applyQuota(snapshot, 'list')
    return
  }
  if (data.value?.source !== 'active') data.value = readPassiveQuotaSnapshot(props.account)
  if (credits) data.value = data.value ? { ...data.value, rate_limit_reset_credits: credits.rate_limit_reset_credits } : credits
}

syncAccountQuota()

const quotaSource = computed(() => data.value?.source === 'passive'
  ? t('admin.accounts.usageWindow.passiveSampled')
  : t('admin.accounts.openaiQuotaReset.upstream'))
const quotaObservedAt = computed(() => {
  const seconds = data.value?.fetched_at
  if (typeof seconds !== 'number' || !Number.isFinite(seconds) || seconds <= 0) return null
  const observedAt = new Date(seconds * 1000)
  return Number.isNaN(observedAt.getTime()) ? null : observedAt.toISOString()
})
// 只有卡片快照本身能证明数量；额度条、积分和本地统计都不等于 0 张卡。
const resetCreditExpirations = computed(() => {
  const entries = data.value?.rate_limit_reset_credits?.credits ?? []
  return entries.flatMap(credit => {
    const expiry = typeof credit?.expires_at === 'string' ? credit.expires_at.trim() : ''
    return expiry ? [expiry] : []
  }).sort(compareResetCreditExpiry)
})
const resetCountAt = (now: number) => {
  const count = data.value?.rate_limit_reset_credits?.available_count
  if (typeof count !== 'number' || !Number.isSafeInteger(count) || count < 0) return null
  // 实时查询可能只带数量，没有逐卡日期。只扣除明确已经到期的卡。
  const expired = resetCreditExpirations.value.filter(date => getResetCreditExpiryTime(date) <= now).length
  return Math.max(count - expired, 0)
}
const availableResetCount = computed(() => resetCountAt(resetClock.value))
const expiringSoon = computed(() => {
  if (!availableResetCount.value) return null
  const now = resetClock.value
  return resetCreditExpirations.value.find(date => {
    const remaining = getResetCreditExpiryTime(date) - now
    return remaining > 0 && remaining <= 86_400_000
  })
})
const canReset = computed(() => (availableResetCount.value ?? 0) > 0 && !isShadow.value)

const unixSecondsToISO = (value: unknown): string | null => {
  const number = quotaNumber(value)
  if (number == null || number <= 0) return null
  // App Server documents Unix seconds; accepting milliseconds costs nothing
  // and makes the display tolerant of a few proxy implementations.
  const milliseconds = number > 1e12 ? number : number * 1000
  const date = new Date(milliseconds)
  return Number.isNaN(date.getTime()) ? null : date.toISOString()
}

const formatWindowDuration = (minutes: number): string => {
  if (minutes >= 10080 && minutes % 10080 === 0) return `${minutes / 1440}d`
  if (minutes >= 1440 && minutes % 1440 === 0) return `${minutes / 1440}d`
  if (minutes >= 60 && minutes % 60 === 0) return `${minutes / 60}h`
  return `${minutes}m`
}

const formatRateLimitWindowLabel = (
  limitID: string,
  limitName: string,
  windowDurationMins: number
): string => {
  // The documented `codex` bucket is the normal 5h/7d account window.
  // Map this known field directly to the human window label instead of
  // rendering the redundant "codex 7d" form.
  const normalizedID = limitID.trim().toLowerCase()
  const normalizedName = limitName.trim().toLowerCase()
  if (isShadow.value || normalizedID === 'codex' || normalizedName === 'codex') {
    return formatWindowDuration(windowDurationMins)
  }
  return `${limitName} ${formatWindowDuration(windowDurationMins)}`
}

const formatServerCount = (value: number): string => formatCompactNumber(value)

const formatRawValue = (value: unknown): string => {
  if (typeof value === 'string') return value
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  if (value == null) return 'null'
  try {
    return JSON.stringify(value)
  } catch {
    return String(value)
  }
}

const formatRawBucketDetails = (key: string, bucket: OpenAIAppServerRateLimitBucket): string => {
  if (bucket.raw_value !== undefined) return formatRawValue(bucket.raw_value)
  const fields = bucket.raw_fields ?? Object.fromEntries(
    Object.entries(bucket).filter(([field]) => !field.startsWith('raw_'))
  )
  if (fields && Object.keys(fields).length > 0) {
    return Object.entries(fields)
      .map(([field, value]) => `${field}: ${formatRawValue(value)}`)
      .join(', ')
  }
  return `${key}: unparsed bucket`
}

const serverTokenUsage = computed(() => data.value?.server_token_usage ?? null)

const rateLimitWindows = computed<RateLimitDisplayWindow[]>(() => {
  const buckets = data.value?.rate_limits_by_limit_id ?? data.value?.rateLimitsByLimitId

  const colors: RateLimitColor[] = ['indigo', 'emerald', 'purple', 'amber']
  const entries = buckets && typeof buckets === 'object' && !Array.isArray(buckets)
    ? Object.entries(buckets)
      .filter(([, bucket]) => bucket != null)
      .sort(([left], [right]) => left.localeCompare(right))
    : []

  const windows: RateLimitDisplayWindow[] = []
  entries.forEach(([key, rawBucket], bucketIndex) => {
    const windowsBeforeBucket = windows.length
    const bucket = rawBucket && typeof rawBucket === 'object'
      ? rawBucket as OpenAIAppServerRateLimitBucket
      : { limit_id: key, raw_value: rawBucket } as OpenAIAppServerRateLimitBucket
    const limitID = String(bucket.limit_id ?? bucket.limitId ?? key).trim() || key
    const limitName = String(bucket.limit_name ?? bucket.limitName ?? limitID).trim() || limitID
    const bucketWindows: Array<{
      kind: 'primary' | 'secondary'
      usedPercent: unknown
      windowDurationMins: unknown
      resetsAt: unknown
    }> = []

    if (bucket.primary && typeof bucket.primary === 'object') {
      bucketWindows.push({
        kind: 'primary',
        usedPercent: bucket.primary.used_percent ?? bucket.primary.usedPercent,
        windowDurationMins: bucket.primary.window_duration_mins ?? bucket.primary.windowDurationMins,
        resetsAt: bucket.primary.resets_at ?? bucket.primary.resetsAt
      })
    }
    if (bucket.secondary && typeof bucket.secondary === 'object') {
      bucketWindows.push({
        kind: 'secondary',
        usedPercent: bucket.secondary.used_percent ?? bucket.secondary.usedPercent,
        windowDurationMins: bucket.secondary.window_duration_mins ?? bucket.secondary.windowDurationMins,
        resetsAt: bucket.secondary.resets_at ?? bucket.secondary.resetsAt
      })
    }
    // Some early ChatGPT responses flattened one window directly on the
    // bucket. Only use it when no nested window is present.
    if (bucketWindows.length === 0 && (
      bucket.used_percent != null ||
      bucket.usedPercent != null ||
      bucket.window_duration_mins != null ||
      bucket.windowDurationMins != null ||
      bucket.resets_at != null ||
      bucket.resetsAt != null
    )) {
      bucketWindows.push({
        kind: 'primary',
        usedPercent: bucket.used_percent ?? bucket.usedPercent,
        windowDurationMins: bucket.window_duration_mins ?? bucket.windowDurationMins,
        resetsAt: bucket.resets_at ?? bucket.resetsAt
      })
    }

    bucketWindows.forEach((window, windowIndex) => {
      const usedPercent = quotaNumber(window.usedPercent)
      const rawWindowDurationMins = quotaNumber(window.windowDurationMins)
      const windowDurationMins = rawWindowDurationMins == null
        ? 0
        : Math.max(0, Math.round(rawWindowDurationMins))
      if (usedPercent == null || windowDurationMins <= 0) return
      windows.push({
        key: `${key}-${window.kind}-${windowIndex}`,
        label: formatRateLimitWindowLabel(limitID, limitName, windowDurationMins),
        usedPercent,
        windowDurationMins,
        resetsAt: unixSecondsToISO(window.resetsAt),
        color: colors[(bucketIndex + windowIndex) % colors.length]
      })
    })

    if (windows.length === windowsBeforeBucket) {
      windows.push({
        key: `${key}-raw`,
        label: limitName,
        usedPercent: 0,
        windowDurationMins: 0,
        resetsAt: null,
        color: colors[bucketIndex % colors.length],
        rawDetails: formatRawBucketDetails(key, bucket)
      })
    }
  })

  // Legacy /wham/usage responses expose only `rate_limit.primary_window` and
  // `secondary_window`. Use them only when the keyed view did not yield a
  // usable window, avoiding a duplicate mirror of the codex bucket.
  if (windows.length === 0) {
    const legacy = data.value?.rate_limit ?? data.value?.rateLimit
    if (legacy) {
      const legacyWindows = [
        { kind: 'primary', window: legacy.primary_window ?? legacy.primary },
        { kind: 'secondary', window: legacy.secondary_window ?? legacy.secondary }
      ] as const
      const legacyLabel = String(
        legacy.limit_name ?? legacy.limitName ?? legacy.limit_id ?? legacy.limitId ?? 'codex'
      ).trim() || 'codex'
      legacyWindows.forEach(({ kind, window }, index) => {
        if (!window) return
        const usedPercent = quotaNumber(window.used_percent ?? window.usedPercent)
        const durationMinutes = window.window_duration_mins ?? window.windowDurationMins
        const rawDuration = quotaNumber(
          window.limit_window_seconds ?? (durationMinutes != null ? durationMinutes * 60 : null)
        )
        const windowDurationMins = rawDuration == null ? 0 : Math.max(0, Math.round(rawDuration / 60))
        if (usedPercent == null || windowDurationMins <= 0) return
        windows.push({
          key: `legacy-${kind}-${index}`,
          label: formatRateLimitWindowLabel(
            String(legacy.limit_id ?? legacy.limitId ?? 'codex'),
            legacyLabel,
            windowDurationMins
          ),
          usedPercent,
          windowDurationMins,
          resetsAt: unixSecondsToISO(window.reset_at ?? window.resets_at ?? window.resetsAt),
          color: colors[index % colors.length]
        })
      })
    }
  }
  for (const window of windows) {
    if (window.label === '5h') window.color = 'indigo'
    if (window.label === '7d') window.color = 'emerald'
  }
  return windows
})

// primary / secondary 不代表固定时长。优先真实 Codex 窗口，其他桶及原始字段保留在详情。
const mainWindows = computed(() => selectMainRateLimitWindows(rateLimitWindows.value))
const extraWindows = computed(() => rateLimitWindows.value.filter(w => !mainWindows.value.includes(w)))

const formatRateLimitResetTitle = (resetsAt: string | null): string => {
  if (!resetsAt) return t('admin.accounts.openaiQuotaReset.resetAt', { time: '—' })
  const date = new Date(resetsAt)
  if (Number.isNaN(date.getTime())) return resetsAt
  return t('admin.accounts.openaiQuotaReset.resetAt', {
    time: new Intl.DateTimeFormat(undefined, {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit'
    }).format(date)
  })
}

const resetButtonTitle = computed(() => {
  if (isShadow.value) return t('admin.accounts.openaiQuotaReset.resetTooltipShadow')
  if (availableResetCount.value == null) return t('admin.accounts.openaiQuotaReset.resetTooltipNeedQuery')
  if (!canReset.value) return t('admin.accounts.openaiQuotaReset.resetTooltipNoCredits')
  return t('admin.accounts.openaiQuotaReset.resetTooltipReady')
})

const countButtonTitle = computed(() => {
  if (availableResetCount.value == null) return t('admin.accounts.openaiQuotaReset.countTooltipLoad')
  return t('admin.accounts.openaiQuotaReset.countTooltipRefresh')
})

const truncatedError = computed(() => {
  if (!error.value) return ''
  return error.value.length > 80 ? `${error.value.slice(0, 80)}…` : error.value
})

const getResetCreditExpiryTime = (value: string): number => {
  const time = new Date(value).getTime()
  return Number.isNaN(time) ? Number.POSITIVE_INFINITY : time
}

const compareResetCreditExpiry = (a: string, b: string): number => {
  const diff = getResetCreditExpiryTime(a) - getResetCreditExpiryTime(b)
  if (diff !== 0) return diff
  return a.localeCompare(b)
}

const formatResetCreditExpiry = (value: string, style: 'short' | 'full'): string => {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value

  const options: Intl.DateTimeFormatOptions = {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit'
  }
  if (style === 'full') {
    options.year = 'numeric'
  }

  return new Intl.DateTimeFormat(undefined, options).format(date)
}

const extractErrorMessage = (e: unknown): string => {
  // The project's axios response interceptor (api/client.ts) flattens server
  // errors into { status, code, message, reason, ... } and re-rejects them, so
  // the message lives at the top level rather than under .response.data. Fall
  // back to the raw axios shape for the cancellation/network branches that
  // bypass the flattening, and finally to the generic i18n string.
  const err = e as {
    message?: string
    reason?: string
    response?: { data?: { message?: string; error?: string } }
  }
  return (
    err?.message ||
    err?.reason ||
    err?.response?.data?.message ||
    err?.response?.data?.error ||
    t('common.error')
  )
}

const handleQuery = async () => {
  if (busy.value) return
  const request = ++quotaQueryVersion
  const accountID = props.account.id
  const atStart = data.value
  loading.value = true
  error.value = null
  quotaRefreshFailed.value = false
  resetMessage.value = null
  resetWarning.value = null
  try {
    // Start both reads together. The primary 查询 action therefore refreshes
    // local counters and the authoritative App Server snapshot as one gesture.
    const quotaPromise = refreshOpenAIQuota(accountID)
    const localPromise = props.queryLocalUsage?.() ?? Promise.resolve()
    const result = await quotaPromise
    await localPromise
    if (request !== quotaQueryVersion || props.account.id !== accountID) return
    applyQuota(result, 'query', atStart)
    if (result.account_auto_enabled && result.account) {
      emit('account-updated', result.account)
    }
    if (!result.cache_persisted) {
      resetWarning.value = t('admin.accounts.openaiQuotaReset.refreshCachePersistFailed')
    }
  } catch (e) {
    if (request === quotaQueryVersion && props.account.id === accountID) {
      quotaRefreshFailed.value = true
      error.value = extractErrorMessage(e)
      const ownerID = props.account.parent_account_id ?? accountID
      if (extractApiErrorCode(e) === 'OPENAI_QUOTA_UPSTREAM_ERROR' &&
          extractApiErrorMetadata(e)?.account_error_id === String(ownerID)) {
        emit('account-error', { id: ownerID, message: error.value })
        error.value = t('admin.accounts.needsReauth')
      }
    }
  } finally {
    if (request === quotaQueryVersion) loading.value = false
  }
}

const clearQuotaSnapshot = () => {
  data.value = null
  syncAccountQuota()
}

defineExpose({ query: handleQuery, clear: clearQuotaSnapshot })

const openResetConfirm = () => {
  if (busy.value) return
  resetCheckedAt.value = Date.now()
  if (!canReset.value) {
    error.value = t('admin.accounts.openaiQuotaReset.noCreditsAvailable')
    return
  }
  showResetConfirm.value = true
}

const confirmReset = async () => {
  if (!showResetConfirm.value || busy.value) return
  showResetConfirm.value = false
  // 共享时钟按分钟跳动，确认时按实际时间复核，并同步按钮和卡数。
  resetCheckedAt.value = Date.now()
  if (!canReset.value) {
    error.value = t('admin.accounts.openaiQuotaReset.noCreditsAvailable')
    return
  }
  resetting.value = true
  const accountID = props.account.id
  const request = ++quotaQueryVersion
  const atStart = data.value
  error.value = null
  quotaRefreshFailed.value = false
  resetMessage.value = null
  resetWarning.value = null
  try {
    const result: OpenAIQuotaResetResult = await resetOpenAIQuota(accountID)
    if (request !== quotaQueryVersion || props.account.id !== accountID) return
    // 用卡已成功但快照回读失败时，不能再把用卡前的列表缓存当作可用余额。
    awaitingCreditRefresh = !result.cache_refreshed || !result.quota?.rate_limit_reset_credits
    if (result.cache_refreshed && result.quota) {
      applyQuota(result.quota, 'reset', atStart)
    } else {
      // 回读失败只让消费前的数据失效，保留在请求期间收到的新窗口。
      const current = data.value
      data.value = current !== atStart && current?.source === 'active'
        ? { ...current, rate_limit_reset_credits: null }
        : null
      emit('quota-updated', data.value ?? { fetched_at: 0 })
    }
    if (result.account) emit('account-updated', result.account)

    if (result.warning_code === 'reset_credit_cache_refresh_failed') {
      resetWarning.value = t('admin.accounts.openaiQuotaReset.resetCacheRefreshFailed')
    } else if (result.warning_code === 'account_state_recovery_failed') {
      resetWarning.value = t('admin.accounts.openaiQuotaReset.resetAccountRecoveryFailed')
    } else if (result.warning_code === 'account_state_refresh_failed') {
      resetWarning.value = t('admin.accounts.openaiQuotaReset.resetAccountRefreshFailed')
    } else {
      resetMessage.value = t('admin.accounts.openaiQuotaReset.resetSuccess', {
        windows: result.windows_reset
      })
    }
  } catch (e) {
    if (request === quotaQueryVersion) error.value = extractErrorMessage(e)
  } finally {
    if (request === quotaQueryVersion) resetting.value = false
  }
}

watch(
  [
    usageIdentity,
    // 卡片快照没有采样时间，列表刷新时按内容区分旧副本和实际变化。
    () => JSON.stringify(props.account.extra?.codex_reset_credit_snapshot),
    () => props.account.extra?.codex_rate_limit_snapshot,
    () => props.account.extra?.codex_usage_updated_at,
    () => props.account.extra?.codex_5h_used_percent,
    () => props.account.extra?.codex_5h_window_minutes,
    () => props.account.extra?.codex_5h_reset_at,
    () => props.account.extra?.codex_7d_used_percent,
    () => props.account.extra?.codex_7d_window_minutes,
    () => props.account.extra?.codex_7d_reset_at
  ],
  ([identity, credits], [previousIdentity, previousCredits]) => {
    if (identity !== previousIdentity) {
      quotaQueryVersion++
      data.value = null
      detailsOpen.value = false
      loading.value = false
      resetting.value = false
      resetCheckedAt.value = 0
      awaitingCreditRefresh = false
      showResetConfirm.value = false
      error.value = null
      quotaRefreshFailed.value = false
      resetMessage.value = null
      resetWarning.value = null
    }
    syncAccountQuota(identity !== previousIdentity || credits !== previousCredits)
  }
)

watch(
  () => props.externalQuotaResult,
  result => { if (result) applyQuota(result, 'batch') },
  { immediate: true }
)

// 首屏已有推送时，在持久化快照和批量结果之后应用，避免被初始化覆盖。
watch(() => props.liveQuotaResult, result => { if (result) applyQuota(result, 'live') }, { immediate: true })
</script>

<style scoped>
.quota-line {
  @apply flex flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5;
}
.quota-line > :first-child {
  @apply text-gray-500 dark:text-gray-400;
}
</style>
