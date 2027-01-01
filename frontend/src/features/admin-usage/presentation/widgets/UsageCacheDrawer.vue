<template>
  <dialog
    ref="dialog"
    :aria-label="t('usage.cacheDiagnostic.title')"
    class="fixed inset-y-0 left-auto right-0 m-0 h-dvh max-h-none w-full max-w-[588px] overflow-hidden bg-white p-0 text-gray-900 shadow-2xl backdrop:bg-slate-900/35 dark:bg-dark-900 dark:text-gray-100"
    @click.self="dialog?.close()"
    @close="emit('close')"
  >
    <div class="flex h-full flex-col">
      <header class="flex items-center gap-3 border-b border-gray-200 px-4 py-4 sm:px-6 sm:py-5 dark:border-dark-700">
        <span class="rounded-xl bg-primary-50 p-2.5 text-primary-600 dark:bg-primary-900/40 dark:text-primary-400">
          <Icon name="database" />
        </span>
        <h2 class="text-lg font-semibold">{{ t('usage.cacheDiagnostic.title') }}</h2>
        <button type="button" class="btn btn-ghost btn-icon ml-auto" :aria-label="t('common.close')" @click="dialog?.close()">
          <Icon name="x" />
        </button>
      </header>

      <div :key="row.id" class="flex-1 space-y-7 overflow-y-auto p-4 text-sm sm:space-y-9 sm:p-6">
        <section aria-live="polite">
          <div class="flex flex-wrap items-center gap-2">
            <h3 class="text-base font-semibold">{{ cacheRouteLabels(t)[diagnostic.route] || t('common.unknown') }}</h3>
            <span v-if="diagnostic.transport" class="rounded-md bg-blue-50 px-2 py-1 text-xs font-medium text-blue-700 dark:bg-blue-900/40 dark:text-blue-300">
              {{ transportLabel(diagnostic.transport) || t('common.unknown') }}
            </span>
            <time class="text-xs tabular-nums text-gray-500 sm:ml-auto dark:text-dark-400">{{ formatDateTime(completedAt) }}</time>
          </div>
          <p class="mt-2 break-all text-gray-600 dark:text-dark-300">
            {{ [row.user?.email, row.group?.name, row.upstream_model || row.model].filter(Boolean).join(' · ') }}
          </p>
        </section>

        <section>
          <div class="mb-4 flex flex-wrap items-center justify-between gap-1">
            <h3 class="text-base font-semibold">{{ previous ? t('usage.cacheDiagnostic.compare') : t('usage.cacheHitRate') }}</h3>
            <span v-if="previous" class="text-xs text-gray-500 dark:text-dark-400">
              {{ t('usage.cacheDiagnostic.interval', { seconds: gap }) }}
            </span>
          </div>
          <div class="relative grid gap-6 rounded-xl border border-gray-200 bg-gray-50 p-4 tabular-nums sm:p-5 dark:border-dark-700 dark:bg-dark-800"
            :class="{ 'min-[400px]:grid-cols-2 min-[400px]:gap-12': previous }">
            <Icon v-if="previous" name="arrowRight" class="absolute left-1/2 top-14 hidden -translate-x-1/2 text-gray-400 min-[400px]:block" />
            <div v-for="turn in turns" :key="turn.label">
              <div class="flex flex-wrap items-center gap-x-3">
                <b class="font-semibold">{{ turn.label }}</b>
                <time class="text-xs text-gray-500 dark:text-dark-400">{{ formatDateTime(turn.date, { timeStyle: 'medium', hour12: false }) }}</time>
              </div>
              <div class="mt-3 text-2xl font-bold sm:text-3xl" :class="turn.stats.rate === null
                ? 'text-gray-500 dark:text-dark-400'
                : turn.warning ? 'text-amber-700 dark:text-amber-400' : 'text-primary-600 dark:text-primary-400'">
                {{ turn.stats.read === null ? t('usage.cacheDiagnostic.missing') : formatCacheRate(turn.stats.rate) }}
              </div>
              <div class="mb-4 mt-3 h-2 overflow-hidden rounded-full bg-gray-200 dark:bg-dark-700">
                <div v-if="turn.stats.rate !== null" class="h-full rounded-full"
                  :class="turn.warning ? 'bg-amber-500' : 'bg-primary-500'" :style="{ width: turn.stats.rate + '%' }" />
              </div>
              <dl class="space-y-1.5 text-xs text-gray-500 sm:text-sm dark:text-dark-400">
                <div class="flex flex-wrap justify-between gap-x-1">
                  <dt>{{ t('usage.cacheReadTokensLabel') }}</dt>
                  <dd class="font-medium text-gray-800 dark:text-dark-100">{{ turn.stats.read?.toLocaleString() ?? '—' }}</dd>
                </div>
                <div class="flex flex-wrap justify-between gap-x-1">
                  <dt>{{ t('usage.cacheDiagnostic.totalInput') }}</dt>
                  <dd class="font-medium text-gray-800 dark:text-dark-100">{{ turn.stats.total.toLocaleString() }}</dd>
                </div>
                <div v-if="!previous && turn.stats.missed !== null" class="flex flex-wrap justify-between gap-x-1">
                  <dt>{{ t('usage.analysis.missed') }}</dt>
                  <dd class="font-medium text-gray-800 dark:text-dark-100">{{ turn.stats.missed.toLocaleString() }}</dd>
                </div>
              </dl>
            </div>
          </div>
          <p v-if="comparison.current.read === null || comparison.prior?.read === null" class="mt-3 text-gray-500 dark:text-dark-400">
            {{ t('usage.cacheDiagnostic.absent') }}
          </p>
          <p v-if="!previous" class="mt-3 text-gray-500 dark:text-dark-400">{{ t(noPreviousKey(diagnostic)) }}</p>
        </section>

        <section v-if="upstream" class="space-y-2 border-l-2 border-primary-500 pl-4">
          <h3 class="text-xs font-medium text-gray-500 dark:text-dark-400">{{ t('usage.cacheDiagnostic.provider') }}</h3>
          <p class="font-semibold">
            {{ enumLabel('usage.cacheDiagnostic.upstreamTypes', upstream.type) }}
            <span v-if="upstream.reason"> · {{ enumLabel('usage.cacheDiagnostic.reasons', upstream.reason) }}</span>
          </p>
          <dl class="flex flex-wrap gap-x-5 gap-y-2 text-xs tabular-nums">
            <div v-if="upstream.comparison_reusable_tokens != null" class="flex gap-2">
              <dt class="text-gray-500 dark:text-dark-400">{{ t('usage.cacheDiagnostic.reusable') }}</dt>
              <dd>{{ upstream.comparison_reusable_tokens.toLocaleString() }}</dd>
            </div>
            <div v-if="upstream.cache_missed_tokens != null" class="flex gap-2">
              <dt class="text-gray-500 dark:text-dark-400">{{ t('usage.cacheDiagnostic.estimatedMiss') }}</dt>
              <dd>{{ upstream.cache_missed_tokens.toLocaleString() }}</dd>
            </div>
          </dl>
        </section>

        <section v-if="facts.length">
          <h3 class="mb-3 text-base font-semibold">{{ t('usage.cacheDiagnostic.facts') }}</h3>
          <dl class="grid gap-x-6 border-t border-gray-200 text-xs tabular-nums min-[480px]:grid-cols-2 sm:text-sm dark:border-dark-700">
            <div v-for="fact in facts" :key="fact.label"
              class="flex items-baseline justify-between gap-x-2 border-b border-gray-100 py-2.5 dark:border-dark-800">
              <dt class="text-gray-500 dark:text-dark-400">{{ fact.label }}</dt>
              <dd class="min-w-0 break-words text-right font-medium">{{ fact.value }}</dd>
            </div>
          </dl>
        </section>

        <template v-if="previous">
          <section v-if="changed.length || unchanged.length" class="space-y-4">
            <div class="flex items-center gap-2">
              <h3 class="text-base font-semibold">{{ t('usage.cacheDiagnostic.changes') }}</h3>
              <span v-if="changed.length" class="rounded-md bg-amber-100 px-2 py-0.5 text-xs font-semibold text-amber-800 dark:bg-amber-900/40 dark:text-amber-300">
                {{ t('usage.cacheDiagnostic.count', { count: changed.length }) }}
              </span>
            </div>
            <div v-if="changed.length" class="overflow-hidden rounded-xl border border-gray-200 dark:border-dark-700">
              <table class="w-full table-fixed break-words text-left text-xs sm:text-sm">
                <thead class="bg-gray-50 text-xs text-gray-500 dark:bg-dark-800 dark:text-dark-400">
                  <tr>
                    <th class="p-3 font-medium">{{ t('usage.cacheDiagnostic.field') }}</th>
                    <th class="p-3 font-medium">{{ t('usage.cacheDiagnostic.before') }}</th>
                    <th class="p-3 font-medium">{{ t('usage.cacheDiagnostic.now') }}</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="field in changed" :key="field" class="border-t border-gray-200 dark:border-dark-700">
                    <td class="px-3 py-4 text-gray-600 dark:text-dark-300">{{ labels[field] || t('common.unknown') }}</td>
                    <td class="relative p-3 pr-5">
                      {{ fieldValue(field, true) }}
                      <Icon name="arrowRight" size="sm" class="absolute right-0 top-1/2 -translate-y-1/2 text-gray-400" />
                    </td>
                    <td class="p-3">
                      <span class="inline-block rounded-md bg-amber-50 px-2 py-1 font-medium text-amber-700 dark:bg-amber-900/30 dark:text-amber-300">
                        {{ fieldValue(field, false) }}
                      </span>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <p v-else class="text-gray-500 dark:text-dark-400">{{ t('usage.cacheDiagnostic.noChange') }}</p>
            <details v-if="unchanged.length" class="text-gray-600 dark:text-dark-300">
              <summary class="cursor-pointer">{{ t('usage.cacheDiagnostic.same', { count: unchanged.length }) }}</summary>
              <ul class="mt-2 flex flex-wrap gap-2">
                <li v-for="field in unchanged" :key="field" class="rounded-md bg-gray-100 px-2 py-1 text-xs dark:bg-dark-800">
                  {{ labels[field] || t('common.unknown') }}
                </li>
              </ul>
            </details>
          </section>

          <section v-if="comparison.delta !== null" class="border-t border-gray-200 pt-6 dark:border-dark-700">
            <h3 class="text-base font-semibold">{{ t('usage.cacheDiagnostic.misses') }}</h3>
            <div class="mt-4 flex flex-wrap items-center gap-3 tabular-nums">
              <span class="text-gray-600 dark:text-dark-300">{{ t('usage.cacheDiagnostic.before') }} {{ comparison.prior?.missed?.toLocaleString() }}</span>
              <Icon name="arrowRight" size="sm" class="text-gray-400" />
              <span class="font-semibold">{{ t('usage.cacheDiagnostic.now') }} {{ comparison.current.missed?.toLocaleString() }}</span>
              <strong class="ml-auto font-semibold" :class="comparison.delta > 0 ? 'text-amber-700 dark:text-amber-400' : 'text-primary-700 dark:text-primary-400'">
                {{ comparison.delta.toLocaleString(undefined, { signDisplay: 'exceptZero' }) }} {{ t('usage.tokens') }}
              </strong>
            </div>
            <p class="mt-2 text-xs leading-5 text-gray-500 dark:text-dark-400">{{ t('usage.analysis.missedHint') }}</p>
          </section>

          <aside v-if="hint" class="space-y-2 rounded-xl border border-primary-100 bg-primary-50 p-4 leading-relaxed dark:border-primary-800 dark:bg-primary-950">
            <h3 class="flex items-center gap-2 font-semibold text-primary-700 dark:text-primary-300">
              <Icon name="lightbulb" size="sm" />{{ t('usage.cacheDiagnostic.nextStep') }}
            </h3>
            <p>{{ hint }}</p>
            <p class="text-xs text-gray-600 dark:text-dark-300">{{ t('usage.cacheDiagnostic.evidence') }}</p>
          </aside>
        </template>
      </div>

      <footer class="flex items-center gap-2 border-t border-gray-200 p-4 sm:p-6 dark:border-dark-700">
        <span class="mr-auto text-xs text-gray-500 dark:text-dark-400">{{ t('usage.cacheDiagnostic.position', { index: index + 1, count: rows.length }) }}</span>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="index === 0" @click="index--">
          <Icon name="chevronLeft" size="sm" />{{ t('usage.cacheDiagnostic.prev') }}
        </button>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="index === rows.length - 1" @click="index++">
          {{ t('usage.cacheDiagnostic.next') }}<Icon name="chevronRight" size="sm" />
        </button>
      </footer>
    </div>
  </dialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, useTemplateRef } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/common/widgets/icons/Icon.vue'
import { acquireBodyScrollLock } from '@/core/utils/bodyScrollLock'
import { formatDateTime, formatReasoningEffort } from '@/core/utils/format'
import { getUsageServiceTierLabel } from '@/core/utils/usageServiceTier'
import type { CacheField } from '../../data/dtos/cacheDiagnostic'
import { cacheLocalFirstTokenMs, compareCache, noPreviousKey, transportLabel, type ObservedUsage } from '../cacheComparison'
import { cacheRouteLabels, formatCacheRate } from '../cacheMetrics'

const props = defineProps<{ rows: ObservedUsage[]; initialId: number }>()
const emit = defineEmits<{ close: [] }>()
const { t, te } = useI18n()
const dialog = useTemplateRef<HTMLDialogElement>('dialog')
let unlock: (() => void) | undefined
onMounted(() => {
  dialog.value?.showModal()
  unlock = acquireBodyScrollLock()
})
onBeforeUnmount(() => {
  dialog.value?.close()
  unlock?.()
})

const index = ref(props.rows.findIndex(item => item.id === props.initialId))
const row = computed(() => props.rows[index.value])
const diagnostic = computed(() => row.value.cache_diagnostic)
const upstream = computed(() => diagnostic.value.upstream)
const completedAt = computed(() => diagnostic.value.completed_at ?? row.value.created_at)
const previous = computed(() => diagnostic.value.previous)
const comparison = computed(() => compareCache(row.value))
const gap = computed(() => previous.value && Math.round((Date.parse(completedAt.value) - Date.parse(previous.value.completed_at)) / 1000))
const turns = computed(() => {
  const { current, prior, dropped } = comparison.value
  const currentTurn = { label: t('usage.cacheDiagnostic.now'), stats: current, date: completedAt.value, warning: dropped }
  if (!prior || !previous.value) return [currentTurn]
  return [
    { label: t('usage.cacheDiagnostic.before'), stats: prior, date: previous.value.completed_at, warning: false },
    currentTurn,
  ]
})

function enumLabel(group: string, value: string) {
  const key = `${group}.${value}`
  return te(key) ? t(key) : t('common.unknown')
}

const facts = computed(() => {
  const d = diagnostic.value
  const log = row.value
  const items: { label: string; value: string }[] = []
  function add(label: string, value: string | number | boolean | undefined) {
    if (value == null) return
    const text = typeof value === 'boolean' ? t(value ? 'common.yes' : 'common.no') : String(value)
    items.push({ label: t(label), value: text })
  }

  if (d.identified != null) {
    add('usage.analysis.conversation', t(d.identified ? 'usage.analysis.conversations.identified' : 'usage.analysis.conversations.unidentified'))
  }
  add('usage.cacheDiagnostic.sessionSent', d.session_present)
  add('usage.cacheDiagnostic.clientKey', d.client_key_present)
  if (d.key_source) add('usage.analysis.keySource', fieldValue('key_source', false))
  if (d.affinity_source) add('usage.cacheDiagnostic.affinity', enumLabel('usage.cacheDiagnostic.sources', d.affinity_source))
  if (d.sticky_hit) add('usage.cacheDiagnostic.sticky', enumLabel('usage.cacheDiagnostic.stickyHits', d.sticky_hit))
  if (log.account_id != null) add('usage.cacheDiagnostic.account', '#' + log.account_id)
  add('usage.cacheDiagnostic.switches', d.account_switches)
  add('usage.cacheDiagnostic.attempts', d.dispatch_attempts)
  add('usage.cacheDiagnostic.reused', d.connection_reused)
  if (d.mode) add('usage.analysis.mode', fieldValue('mode', false))
  if (d.plan) add('usage.cacheDiagnostic.plan', enumLabel('usage.cacheDiagnostic.reasons', d.plan))
  if (d.ws_fallback) add('usage.cacheDiagnostic.fallback', enumLabel('usage.cacheDiagnostic.fallbackReasons', d.ws_fallback))
  if (log.service_tier) add('usage.serviceTier', fieldValue('service_tier', false))
  if (log.upstream_reasoning_effort || log.reasoning_effort) add('usage.reasoningEffort', fieldValue('reasoning_effort', false))
  const ttft = cacheLocalFirstTokenMs(log)
  if (ttft != null) add('usage.timingLocalFirst', ttft.toLocaleString() + ' ms')
  if (log.cache_creation_tokens > 0) add('usage.cacheCreationTokens', log.cache_creation_tokens.toLocaleString())
  return items
})

const changed = computed(() => diagnostic.value.changed ?? [])
const unchanged = computed(() => diagnostic.value.unchanged ?? [])
const labels = computed<Record<CacheField, string>>(() => ({
  account: t('usage.cacheDiagnostic.account'),
  route: t('usage.analysis.route'),
  session: t('usage.cacheDiagnostic.session'),
  key: t('usage.cacheDiagnostic.outbound') + ' · ' + t('usage.cacheDiagnostic.key'),
  client_key: t('usage.cacheDiagnostic.inbound') + ' · ' + t('usage.cacheDiagnostic.key'),
  tools: t('usage.cacheDiagnostic.outbound') + ' · ' + t('usage.cacheDiagnostic.tools'),
  client_tools: t('usage.cacheDiagnostic.inbound') + ' · ' + t('usage.cacheDiagnostic.tools'),
  prefix: t('usage.cacheDiagnostic.outbound') + ' · ' + t('usage.cacheDiagnostic.prefix'),
  client_prefix: t('usage.cacheDiagnostic.inbound') + ' · ' + t('usage.cacheDiagnostic.prefix'),
  instructions: t('usage.cacheDiagnostic.outbound') + ' · ' + t('usage.cacheDiagnostic.instructions'),
  client_instructions: t('usage.cacheDiagnostic.inbound') + ' · ' + t('usage.cacheDiagnostic.instructions'),
  mode: t('usage.analysis.mode'),
  key_source: t('usage.analysis.keySource'),
  service_tier: t('usage.serviceTier'),
  reasoning_effort: t('usage.reasoningEffort'),
  format: t('usage.cacheDiagnostic.format'),
  model: t('usage.model'),
  transport: t('usage.cacheDiagnostic.transport'),
}))

function fieldValue(field: CacheField, before: boolean) {
  const prior = previous.value
  const wire = before ? prior : diagnostic.value
  switch (field) {
    case 'account': {
      const id = before ? prior?.account_id : row.value.account_id
      return id == null ? '—' : '#' + id
    }
    case 'model': return before ? prior?.model ?? '—' : row.value.upstream_model || row.value.model
    case 'route': return wire?.route ? cacheRouteLabels(t)[wire.route] || t('common.unknown') : '—'
    case 'transport': return transportLabel(wire?.transport) || t('common.unknown')
    case 'mode': return wire?.mode ? enumLabel('usage.analysis.modes', wire.mode) : '—'
    case 'key_source': return wire?.key_source ? enumLabel('usage.analysis.keySources', wire.key_source) : '—'
    case 'service_tier': {
      const tier = before ? prior?.service_tier : row.value.service_tier
      return tier ? getUsageServiceTierLabel(tier, t) : '—'
    }
    case 'reasoning_effort': {
      const effort = before ? prior?.reasoning_effort : row.value.upstream_reasoning_effort || row.value.reasoning_effort
      return effort ? formatReasoningEffort(effort) : '—'
    }
    default: return before ? t('usage.cacheDiagnostic.masked') : t('usage.cacheDiagnostic.different')
  }
}

const hint = computed(() => {
  if (changed.value.includes('account')) return t('usage.cacheDiagnostic.accountHint')
  if (changed.value.some(field => ['session', 'key', 'client_key', 'key_source'].includes(field))) return t('usage.cacheDiagnostic.identityHint')
  if (changed.value.includes('model')) return t('usage.cacheDiagnostic.modelHint')
  if (changed.value.some(field => ['tools', 'prefix', 'instructions', 'client_tools', 'client_prefix', 'client_instructions'].includes(field))) return t('usage.cacheDiagnostic.prefixHint')
  if (changed.value.includes('transport') || changed.value.includes('mode')) return t('usage.cacheDiagnostic.transportHint')
  return ''
})
</script>
