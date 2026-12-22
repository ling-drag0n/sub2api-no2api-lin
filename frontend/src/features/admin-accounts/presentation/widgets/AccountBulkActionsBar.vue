<template>
  <div
    v-if="selectedIds.length"
    ref="dockRef"
    data-test="account-bulk-actions-dock"
    class="bulk-bar"
    role="region"
    :aria-label="selectedLabel"
    @keydown.esc="closeGroup(true)"
    @focusout="onFocusOut"
  >
    <div class="scope">
      <button
        ref="scopeTrigger"
        type="button"
        data-test="bulk-scope"
        class="scope-trigger"
        :aria-expanded="openGroup === 'scope'"
        :aria-label="t('admin.accounts.bulkActions.selectionScope') + ': ' + selectedLabel"
        @click="toggleGroup('scope', $event)"
      >
        <span class="scope-count" data-test="bulk-selected-count">{{ countLabel }}</span>
        <span class="tiny-count" aria-hidden="true"><Icon name="check" size="xs" />{{ selectedIds.length }}</span>
        <Icon name="chevronDown" size="xs" :class="{ 'rotate-180': openGroup === 'scope' }" />
        <span v-if="otherSelected" class="mobile-other">
          {{ t('admin.accounts.bulkActions.selectedElsewhere', { count: otherSelected }) }}
        </span>
      </button>
      <div v-if="openGroup === 'scope'" data-test="bulk-menu-scope" class="dock-menu left-0 w-64">
        <p class="border-b border-slate-700 px-2.5 py-2 text-xs text-slate-300">{{ breakdown }}</p>
        <button
          type="button"
          data-test="bulk-select-only-page"
          class="dock-menu-item"
          :disabled="!pageCount || pageLoading"
          @click="runAndClose(() => $emit('select-only-page'))"
        >
          {{ t('admin.accounts.bulkActions.onlyPage', { count: pageCount }) }}
        </button>
        <button
          type="button"
          data-test="bulk-select-page"
          class="dock-menu-item"
          :disabled="pageSelected === pageCount || pageLoading"
          @click="runAndClose(() => $emit('select-page'))"
        >
          {{ t('admin.accounts.bulkActions.addPage', { count: pageCount - pageSelected }) }}
        </button>
        <button
          v-if="totalResults > 0 && !allResultsSelected && (totalResults !== selectedIds.length || pageSelected < pageCount)"
          type="button"
          data-test="bulk-select-all-results"
          class="dock-menu-item text-primary-300"
          :disabled="selectingAll || pageLoading"
          @click="runAndClose(() => $emit('select-all-results'))"
        >
          {{ selectingAll ? t('admin.accounts.bulkActions.selectingAll') : t('admin.accounts.bulkActions.selectAllResults', { count: totalResults }) }}
        </button>
      </div>
    </div>
    <span role="status" aria-atomic="true" class="scope-status" data-test="bulk-scope-status">
      <span class="sr-only">{{ selectedLabel }} </span>
      {{ selectingAll ? t('admin.accounts.bulkActions.selectingAll') : breakdown }}
    </span>

    <div class="bulk-actions" data-test="bulk-actions">
      <AccountBulkActionButton
        data-test="bulk-action-edit"
        icon="edit"
        :label="t('admin.accounts.bulkActions.edit')"
        :short-label="t('common.edit')"
        variant="primary"
        :disabled="selectingAll"
        @click="runAndClose(() => $emit('edit-selected'))"
      />

      <AccountBulkActionButton
        data-test="bulk-action-copy-emails"
        icon="copy"
        :label="copyingEmails ? t('admin.accounts.bulkActions.copyingEmails') : t('admin.accounts.bulkActions.copyEmails')"
        :short-label="t('common.copy')"
        :busy="copyingEmails"
        :disabled="selectingAll || copyingEmails"
        @click="runAndClose(() => $emit('copy-emails'))"
      />
      <AccountBulkActionButton
        data-test="bulk-action-proxy-balance"
        icon="globe"
        :label="t('admin.accounts.proxyBalance.title')"
        :short-label="t('admin.accounts.bulkActions.short.proxy')"
        aria-haspopup="dialog"
        :disabled="selectingAll"
        @click="runAndClose(() => $emit('proxy-balance'))"
      />

      <div class="md:relative">
        <AccountBulkActionButton
          data-test="bulk-group-schedule"
          icon="clock"
          :label="t('admin.accounts.bulkActions.groupSchedule')"
          :short-label="t('admin.accounts.bulkActions.short.schedule')"
          :expanded="openGroup === 'schedule'"
          :disabled="selectingAll"
          @click="toggleGroup('schedule', $event)"
        />
        <div
          v-if="openGroup === 'schedule'"
          data-test="bulk-menu-schedule"
          class="dock-menu right-0 w-48"
          @click.stop
        >
          <button
            type="button"
            data-test="bulk-action-enable-scheduling"
            class="dock-menu-item text-emerald-300 hover:bg-emerald-500/15"
            @click="runAndClose(() => $emit('toggle-schedulable', true))"
          >
            <span class="h-2 w-2 rounded-full bg-emerald-400" />
            <span>{{ t('admin.accounts.bulkActions.enableScheduling') }}</span>
          </button>
          <button
            type="button"
            data-test="bulk-action-disable-scheduling"
            class="dock-menu-item text-amber-300 hover:bg-amber-500/15"
            @click="runAndClose(() => $emit('toggle-schedulable', false))"
          >
            <span class="h-2 w-2 rounded-full bg-amber-400" />
            <span>{{ t('admin.accounts.bulkActions.disableScheduling') }}</span>
          </button>
          <div class="my-1 border-t border-slate-700/80" />
          <button
            type="button"
            data-test="bulk-action-reset-status"
            class="dock-menu-item"
            @click="runAndClose(() => $emit('reset-status'))"
          >
            <Icon name="refresh" size="xs" class="text-slate-400" />
            <span>{{ t('admin.accounts.bulkActions.resetStatus') }}</span>
          </button>
        </div>
      </div>

      <div class="md:relative">
        <AccountBulkActionButton
          data-test="bulk-group-quota"
          icon="chart"
          :label="t('admin.accounts.bulkActions.groupQuotaProbe')"
          :short-label="t('admin.accounts.bulkActions.short.quota')"
          :busy="queryingUpstreamQuota || queryingOpenaiQuota || resettingOpenaiQuota"
          :expanded="openGroup === 'quota'"
          :disabled="selectingAll"
          @click="toggleGroup('quota', $event)"
        />
        <div
          v-if="openGroup === 'quota'"
          data-test="bulk-menu-quota"
          class="dock-menu right-0 w-56"
          @click.stop
        >
          <button
            type="button"
            data-test="bulk-action-query-upstream-quota"
            :disabled="queryingUpstreamQuota"
            class="dock-menu-item"
            @click="runAndClose(() => $emit('query-upstream-quota'))"
          >
            <span>{{ t('admin.accounts.bulkActions.queryUpstreamQuota') }}</span>
          </button>
          <button
            type="button"
            data-test="bulk-action-query-openai-quota"
            :disabled="queryingOpenaiQuota"
            class="dock-menu-item"
            @click="runAndClose(() => $emit('query-openai-quota'))"
          >
            <span>{{ t('admin.accounts.bulkActions.queryOpenAIQuota') }}</span>
          </button>
          <button
            type="button"
            data-test="bulk-action-probe-upstream-billing"
            class="dock-menu-item"
            @click="runAndClose(() => $emit('probe-upstream-billing'))"
          >
            <span>{{ t('admin.accounts.bulkActions.probeUpstreamBilling') }}</span>
          </button>
          <div class="my-1 border-t border-slate-700/80" />
          <button
            type="button"
            data-test="bulk-action-reset-openai-quota"
            :disabled="resettingOpenaiQuota"
            class="dock-menu-item text-amber-300 hover:bg-amber-500/15 disabled:cursor-not-allowed disabled:opacity-50"
            @click="runAndClose(() => $emit('reset-openai-quota'))"
          >
            <span>
              {{ t(resettingOpenaiQuota ? 'admin.accounts.bulkActions.resetOpenAIQuotaRunning' : 'admin.accounts.bulkActions.resetOpenAIQuota') }}
            </span>
          </button>
        </div>
      </div>

      <div class="md:relative">
        <AccountBulkActionButton
          data-test="bulk-group-sync"
          icon="sync"
          :label="t('admin.accounts.bulkActions.groupSyncRefresh')"
          :short-label="t('admin.accounts.bulkActions.short.sync')"
          :busy="syncingUpstreamModels"
          :expanded="openGroup === 'sync'"
          :disabled="selectingAll"
          @click="toggleGroup('sync', $event)"
        />
        <div
          v-if="openGroup === 'sync'"
          data-test="bulk-menu-sync"
          class="dock-menu right-0 w-48"
          @click.stop
        >
          <button
            type="button"
            data-test="bulk-action-refresh-token"
            class="dock-menu-item"
            @click="runAndClose(() => $emit('refresh-token'))"
          >
            <span>{{ t('admin.accounts.bulkActions.refreshToken') }}</span>
          </button>
          <button
            type="button"
            data-test="bulk-action-sync-upstream-models"
            :disabled="syncingUpstreamModels"
            class="dock-menu-item"
            @click="runAndClose(() => $emit('sync-upstream-models'))"
          >
            <span>
              {{ t(syncingUpstreamModels ? 'admin.accounts.bulkActions.modelSyncRunning' : 'admin.accounts.bulkActions.syncUpstreamModels') }}
            </span>
          </button>
        </div>
      </div>

      <AccountBulkActionButton
        data-test="bulk-action-delete"
        icon="trash"
        :label="t('admin.accounts.bulkActions.delete')"
        :short-label="t('common.delete')"
        variant="danger"
        :disabled="selectingAll"
        @click="runAndClose(() => $emit('delete'))"
      />
    </div>

    <button
      type="button"
      data-test="bulk-clear-selection"
      class="clear-selection"
      :title="t('admin.accounts.bulkActions.clear')"
      :aria-label="t('admin.accounts.bulkActions.clear')"
      @click="runAndClose(() => $emit('clear'))"
    >
      <Icon name="x" size="sm" />
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { onClickOutside } from '@vueuse/core'
import { useI18n } from 'vue-i18n'
import Icon from '@/common/widgets/icons/Icon.vue'
import AccountBulkActionButton from './AccountBulkActionButton.vue'

type BulkActionGroup = 'scope' | 'schedule' | 'quota' | 'sync'

const props = withDefaults(defineProps<{
  selectedIds: number[]
  pageCount?: number
  pageSelected?: number
  pageLoading?: boolean
  totalResults?: number
  selectingAll?: boolean
  copyingEmails?: boolean
  allResultsSelected?: boolean
  queryingUpstreamQuota?: boolean
  queryingOpenaiQuota?: boolean
  resettingOpenaiQuota?: boolean
  syncingUpstreamModels?: boolean
}>(), {
  pageCount: 0,
  pageSelected: 0,
  pageLoading: false,
  totalResults: 0,
  selectingAll: false,
  copyingEmails: false,
  allResultsSelected: false,
  queryingUpstreamQuota: false,
  queryingOpenaiQuota: false,
  resettingOpenaiQuota: false,
  syncingUpstreamModels: false
})

defineEmits([
  'delete',
  'edit-selected',
  'copy-emails',
  'proxy-balance',
  'edit-filtered',
  'clear',
  'select-page',
  'select-only-page',
  'select-all-results',
  'toggle-schedulable',
  'reset-status',
  'refresh-token',
  'sync-upstream-models',
  'query-upstream-quota',
  'query-openai-quota',
  'reset-openai-quota',
  'probe-upstream-billing'
])

const { t } = useI18n()
const dockRef = ref<HTMLElement | null>(null)
const scopeTrigger = ref<HTMLButtonElement | null>(null)
const openGroup = ref<BulkActionGroup | null>(null)
const otherSelected = computed(() => props.selectedIds.length - props.pageSelected)
const countLabel = computed(() => props.allResultsSelected
  ? t('admin.accounts.bulkActions.selectedAllShort', { count: props.selectedIds.length })
  : t('admin.accounts.selectedCount', { count: props.selectedIds.length })
)
const selectedLabel = computed(() => props.allResultsSelected
  ? t('admin.accounts.bulkActions.selectedAll', { count: props.selectedIds.length })
  : t('admin.accounts.bulkActions.selected', { count: props.selectedIds.length })
)
const breakdown = computed(() => t('admin.accounts.bulkActions.scopeDescription', {
  here: props.pageSelected, other: otherSelected.value
}))

defineExpose({ focusScope: () => scopeTrigger.value?.focus() })

let trigger: HTMLButtonElement | null = null
const closeGroup = (restoreFocus = false) => {
  if (!openGroup.value) return
  openGroup.value = null
  if (restoreFocus) trigger?.focus({ preventScroll: true })
  trigger = null
}

const toggleGroup = async (group: BulkActionGroup, event: MouseEvent) => {
  if (openGroup.value === group) return closeGroup()
  trigger = event.currentTarget as HTMLButtonElement
  openGroup.value = group
  await nextTick()
  dockRef.value?.querySelector<HTMLButtonElement>('.dock-menu button:not(:disabled)')?.focus({ preventScroll: true })
}

const runAndClose = (action: () => void) => {
  closeGroup(true)
  action()
}

const onFocusOut = (event: FocusEvent) => {
  if (event.relatedTarget instanceof Node && !dockRef.value?.contains(event.relatedTarget)) closeGroup()
}

onClickOutside(dockRef, () => closeGroup())
watch(() => props.selectedIds, () => closeGroup())
</script>

<style scoped>
.bulk-bar {
  @apply relative z-20 flex min-w-0 flex-1 items-center gap-2 rounded-xl bg-slate-900 px-2 py-1 text-xs text-white dark:bg-dark-950;
  min-height: 2.625rem;
  font-variant-numeric: tabular-nums;
}
.bulk-bar :deep(button:focus-visible) {
  @apply outline outline-2 outline-offset-1 outline-primary-300;
}
.bulk-bar button:disabled {
  @apply cursor-not-allowed opacity-60;
}
.scope-trigger {
  @apply inline-flex h-8 items-center justify-center gap-1 whitespace-nowrap rounded-lg bg-primary-500/20 px-2 font-semibold text-primary-200 hover:bg-primary-500/30;
}
.scope-status {
  @apply whitespace-nowrap text-slate-200;
}
.mobile-other, .tiny-count {
  @apply hidden;
}
.bulk-actions {
  @apply flex min-w-0 flex-1 items-center justify-end gap-1.5;
}
@media (min-width: 768px) {
  .bulk-actions {
    container: bulk-actions / inline-size;
  }
}
.clear-selection {
  @apply inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-lg text-slate-200 hover:bg-slate-700;
}
.dock-menu {
  @apply absolute top-full z-10 mt-1.5 overflow-y-auto rounded-xl border border-slate-700 bg-slate-900 p-1.5 text-slate-100 shadow-xl;
  max-height: min(55dvh, 24rem);
}
.dock-menu-item {
  @apply flex w-full items-center gap-2 rounded-lg px-2.5 py-2.5 text-left text-xs font-medium hover:bg-slate-700;
}
@container accounts (max-width: 62rem) {
  .bulk-bar, .bulk-actions {
    @apply gap-1;
  }
}
@container accounts (max-width: 50rem) {
  .scope-status:lang(en) {
    @apply text-[11px];
  }
}

/* 手机与桌面使用同一组七个入口，不把原有操作移入额外的「更多」菜单。 */
@media (max-width: 767px) {
  .bulk-bar {
    @apply fixed inset-x-2 z-40 gap-1 rounded-2xl p-1.5 shadow-xl;
    bottom: calc(0.5rem + env(safe-area-inset-bottom));
  }
  .scope-trigger {
    @apply grid h-11 content-center gap-y-0 px-1.5;
    grid-template-columns: auto auto;
  }
  .scope-status {
    @apply sr-only;
  }
  .mobile-other {
    @apply col-span-2 block text-[10px] font-normal text-slate-200;
  }
  .bulk-actions {
    @apply grid min-w-0 flex-1 grid-cols-7 gap-0.5;
  }
  .clear-selection {
    @apply h-11 w-7;
  }
  .dock-menu {
    @apply inset-x-0 bottom-full top-auto mb-2 mt-0 w-auto;
  }
  .dock-menu-item {
    @apply min-h-11 text-sm;
  }
}
@media (max-width: 420px) {
  .scope-trigger:lang(en) .scope-count {
    @apply hidden;
  }
  .scope-trigger:lang(en) .tiny-count {
    @apply inline-flex items-center gap-1;
  }
}
@media (max-width: 360px) {
  .bulk-bar {
    @apply gap-0.5 px-1;
  }
  .scope-trigger {
    @apply px-1 text-[11px];
  }
  .bulk-actions {
    @apply gap-0;
  }
}
</style>
