<script setup lang="ts">
import { computed, ref, toRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/common/widgets/feedback/BaseDialog.vue'
import { useAccountProxyBalance } from '../composables/useAccountProxyBalance'

const props = defineProps<{ accountIds: number[] }>()
const emit = defineEmits<{ close: []; applied: [changed: number, submittedIds: number[]] }>()
const { t } = useI18n()
const {
  poolState, proxies, selected, mode, notice, plan, previewing, applying,
  accountLimit, proxyLimit, validAccounts, validSelection,
  loadPool, resetPreview, preview, apply
} = useAccountProxyBalance(toRef(props, 'accountIds'), (changed, submittedIds) => emit('applied', changed, submittedIds))

const modeOptions = [
  { value: 'unbound', label: 'admin.accounts.proxyBalance.unbound' },
  { value: 'rebalance', label: 'admin.accounts.proxyBalance.rebalance' }
] as const
const poolMessages = {
  forced: 'admin.accounts.proxyBalance.forced',
  loadFailed: 'admin.accounts.proxyBalance.loadFailed',
  forbidden: 'admin.accounts.proxyBalance.forbidden',
  empty: 'admin.accounts.proxyBalance.empty',
  unavailable: 'admin.accounts.proxyBalance.unavailable'
} as const
const noticeMessages = {
  stale: 'admin.accounts.proxyBalance.stale',
  previewStale: 'admin.accounts.proxyBalance.previewStale',
  targetChanged: 'admin.accounts.proxyBalance.targetChanged',
  previewFailed: 'admin.accounts.proxyBalance.previewFailed',
  applyFailed: 'admin.accounts.proxyBalance.applyFailed',
  applyInProgress: 'admin.accounts.proxyBalance.applyInProgress',
  applyRetryBackoff: 'admin.accounts.proxyBalance.applyRetryBackoff'
} as const

const search = ref('')
const matches = computed(() => {
  const term = search.value.trim().toLowerCase()
  if (!term) return proxies.value
  return proxies.value.filter(p => `#${p.id} ${p.name} ${p.address}`.toLowerCase().includes(term))
})
const proxyById = computed(() => new Map(proxies.value.map(p => [p.id, p])))
const pageSize = 50
const page = ref(1)
const pageCount = computed(() => Math.ceil((plan.value?.loads.length ?? matches.value.length) / pageSize))
const content = ref<HTMLElement>()
const list = ref<HTMLElement>()
watch([search, plan, proxies], () => { page.value = 1 })
watch([page, search, plan], () => { if (list.value) list.value.scrollTop = 0 })
// 页脚按钮会随步骤切换而卸载，焦点回到正文，窄屏也能从顶部核对摘要。
watch([plan, notice], ([next, message], [previous]) => {
  if (next !== previous || message) content.value?.focus()
}, { flush: 'post' })
function visible<T>(items: T[]) {
  return items.slice((page.value - 1) * pageSize, page.value * pageSize)
}
function close() {
  if (!applying.value) emit('close')
}
</script>

<template>
  <BaseDialog
    :show="true"
    :title="t('admin.accounts.proxyBalance.title')"
    :close-label="t('common.close')"
    :close-on-escape="!applying"
    :show-close-button="!applying"
    width="medium"
    initial-focus="dialog"
    @close="close"
  >
    <div ref="content" tabindex="-1" class="space-y-3 text-sm text-gray-700 outline-none dark:text-gray-200">
      <p v-if="!validAccounts" role="alert">{{ t('admin.accounts.proxyBalance.accountLimit', { limit: accountLimit }) }}</p>
      <p v-else-if="poolState === 'loading'" role="status">{{ t('common.loading') }}</p>
      <p v-else-if="poolState !== 'ready'" role="alert" class="py-2">
        {{ t(poolMessages[poolState]) }}
      </p>
      <template v-else>
        <div v-if="notice" role="alert" class="rounded-lg bg-red-50 p-3 text-red-700 dark:bg-red-900/25 dark:text-red-200">
          {{ t(noticeMessages[notice]) }}
          <button
            v-if="notice === 'targetChanged'"
            type="button"
            data-test="balance-target-refresh"
            class="ml-2 font-medium underline"
            @click="loadPool"
          >
            {{ t('common.refresh') }}
          </button>
        </div>
        <template v-if="!plan">
          <fieldset :disabled="applying" class="min-w-0 space-y-2">
            <legend class="font-medium">{{ t('admin.accounts.proxyBalance.scope', { count: accountIds.length }) }}</legend>
            <div class="flex flex-wrap gap-x-5 gap-y-2">
              <label v-for="option in modeOptions" :key="option.value" class="flex cursor-pointer items-center gap-2">
                <input v-model="mode" type="radio" name="balance-mode" :value="option.value" class="h-4 w-4 accent-primary-600" />
                {{ t(option.label) }}
              </label>
            </div>
            <p class="text-xs leading-5 text-gray-600 dark:text-gray-400">
              {{ mode === 'unbound' ? t('admin.accounts.proxyBalance.unboundHint') : t('admin.accounts.proxyBalance.rebalanceHint') }}
            </p>
          </fieldset>
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="font-medium" role="status">
              {{ t('admin.accounts.proxyBalance.selected', { count: selected.size, total: proxies.length }) }}
            </span>
            <div class="flex flex-wrap gap-3 text-xs font-medium text-primary-700 dark:text-primary-300">
              <button
                type="button" data-test="balance-select" :disabled="!matches.length || applying"
                class="py-1 hover:underline disabled:opacity-50"
                @click="selected = new Set(matches.map(p => p.id))"
              >
                {{ search.trim() ? t('admin.accounts.proxyBalance.onlyMatches', { count: matches.length }) : t('common.selectAll') }}
              </button>
              <button type="button" data-test="balance-clear" :disabled="applying" class="py-1 hover:underline" @click="selected.clear()">
                {{ t('admin.accounts.proxyBalance.clearAll') }}
              </button>
            </div>
          </div>
          <input
            v-model="search" type="search" class="input" :disabled="applying"
            :aria-label="t('admin.accounts.proxyBalance.search')" :placeholder="t('admin.accounts.proxyBalance.search')"
          />
          <div ref="list" class="max-h-60 divide-y divide-gray-100 overflow-y-auto rounded-lg border border-gray-200 dark:divide-dark-700 dark:border-dark-600">
            <p v-if="!matches.length" role="status" class="p-3 text-center">{{ t('common.noOptionsFound') }}</p>
            <label
              v-for="proxy in visible(matches)" :key="proxy.id"
              class="flex cursor-pointer items-center gap-3 px-3 py-2 hover:bg-gray-50 focus-within:bg-gray-50 dark:hover:bg-dark-700 dark:focus-within:bg-dark-700"
            >
              <input v-model="selected" type="checkbox" :value="proxy.id" :disabled="applying" class="h-4 w-4 shrink-0 accent-primary-600" />
              <span class="min-w-0 flex-1">
                <span class="block truncate font-medium" :title="proxy.name">#{{ proxy.id }} · {{ proxy.name }}</span>
                <span class="block truncate text-xs text-gray-500 dark:text-gray-400" :title="proxy.address">{{ proxy.address }}</span>
              </span>
              <span class="shrink-0 text-xs" :class="proxy.healthy ? 'text-emerald-700 dark:text-emerald-300' : 'text-gray-500 dark:text-gray-400'">
                {{ proxy.healthy ? t('admin.accounts.proxyBalance.healthy') : t('admin.accounts.proxyBalance.unknown') }}
              </span>
            </label>
          </div>
          <p v-if="selected.size > proxyLimit" role="alert" class="text-amber-700 dark:text-amber-300">
            {{ t('admin.accounts.proxyBalance.proxyLimit', { limit: proxyLimit }) }}
          </p>
          <p v-else class="text-xs leading-5 text-gray-600 dark:text-gray-400">{{ t('admin.accounts.proxyBalance.poolHint') }}</p>
        </template>
        <template v-else>
          <div role="status" class="space-y-1">
            <p class="font-semibold text-gray-900 dark:text-white">
              {{ plan.changed ? t('admin.accounts.proxyBalance.changes', { changed: plan.changed, total: accountIds.length }) : t('admin.accounts.proxyBalance.noChanges') }}
            </p>
            <p class="text-xs leading-5">
              {{ t('admin.accounts.proxyBalance.summary', { kept: plan.unchanged, bound: plan.skipped_bound, shadows: plan.skipped_shadows }) }}
            </p>
          </div>
          <p v-if="plan.cleared_fallbacks" class="rounded-lg bg-amber-50 p-2 text-amber-800 dark:bg-amber-900/25 dark:text-amber-200">
            {{ t('admin.accounts.proxyBalance.fallbacks', { count: plan.cleared_fallbacks }) }}
          </p>
          <p v-if="plan.overridden_egress" class="rounded-lg bg-amber-50 p-2 text-amber-800 dark:bg-amber-900/25 dark:text-amber-200">
            {{ t('admin.accounts.proxyBalance.overrideEgress', { count: plan.overridden_egress }) }}
          </p>
          <div ref="list" class="max-h-72 overflow-y-auto rounded-lg border border-gray-200 dark:border-dark-600">
            <table class="w-full table-fixed text-left text-xs tabular-nums sm:text-sm" :aria-label="t('admin.accounts.proxyBalance.loadHint')">
              <thead class="sticky top-0 bg-gray-50 text-xs dark:bg-dark-700">
                <tr>
                  <th scope="col" class="p-2">{{ t('admin.accounts.proxyBalance.proxy', { count: plan.loads.length }) }}</th>
                  <th scope="col" class="w-16 p-2 text-right">{{ t('admin.accounts.proxyBalance.before') }}</th>
                  <th scope="col" class="w-16 p-2 text-right">{{ t('admin.accounts.proxyBalance.after') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="row in visible(plan.loads)" :key="row.proxy_id" class="border-t border-gray-100 dark:border-dark-700">
                  <th scope="row" class="truncate p-2 font-normal" :title="proxyById.get(row.proxy_id)?.name">
                    #{{ row.proxy_id }} · {{ proxyById.get(row.proxy_id)?.name }}
                  </th>
                  <td class="p-2 text-right">{{ row.before }}</td>
                  <td class="p-2 text-right" :class="{ 'font-bold text-primary-700 dark:text-primary-300': row.after !== row.before }">{{ row.after }}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <p class="text-xs leading-5 text-gray-600 dark:text-gray-400">{{ t('admin.accounts.proxyBalance.loadHint') }}</p>
        </template>
        <div v-if="pageCount > 1" class="flex items-center justify-end gap-2 text-xs">
          <button type="button" class="btn btn-secondary btn-sm" :disabled="page <= 1" @click="page--">{{ t('admin.accounts.proxyBalance.previous') }}</button>
          <span>{{ page }} / {{ pageCount }}</span>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="page >= pageCount" @click="page++">{{ t('admin.accounts.proxyBalance.next') }}</button>
        </div>
      </template>
    </div>
    <template #footer>
      <div class="flex w-full flex-wrap items-center justify-end gap-2">
        <button type="button" class="btn btn-secondary" data-test="balance-cancel" :disabled="applying" @click="close">{{ t('common.cancel') }}</button>
        <template v-if="validAccounts && poolState === 'ready'">
          <button v-if="!plan" type="button" class="btn btn-primary" data-test="balance-preview" :disabled="!validSelection || previewing || applying" @click="preview">
            {{ previewing ? t('common.loading') : t('admin.accounts.proxyBalance.preview') }}
          </button>
          <template v-else>
            <button type="button" class="btn btn-secondary" data-test="balance-back" :disabled="applying" @click="resetPreview">{{ t('common.back') }}</button>
            <button type="button" class="btn btn-primary" data-test="balance-apply" :disabled="applying || !plan.changed" @click="apply">
              {{ applying ? t('common.submitting') : t('admin.accounts.proxyBalance.confirm', { count: plan.changed }) }}
            </button>
          </template>
        </template>
        <button v-else-if="validAccounts && poolState !== 'loading' && poolState !== 'forbidden'" type="button" class="btn btn-primary" data-test="balance-reload" @click="loadPool">
          {{ t('common.refresh') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>
