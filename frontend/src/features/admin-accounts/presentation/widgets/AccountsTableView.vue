<template>
  <div
    class="accounts-layout"
    :class="{ 'has-selection': hasSelection, 'density-compact': table.rowDensity.value === 'compact' }"
  >
    <div ref="controls" class="accounts-controls">
      <AccountStatusSummaryBar
        :summary="filters.statusSummary.value"
        :active-status="filters.params.status"
        :loading="filters.statusSummaryLoading.value"
        @select="filters.selectStatusFromSummary"
      />
      <AccountTableActions
        class="accounts-toolbar mb-3"
        data-test="accounts-toolbar"
        :loading="toolbar.loading.value"
        @refresh="toolbar.handleManualRefresh"
        @create="toolbar.openCreate"
      >
        <template #after>
          <AccountAutoRefreshMenu
            :ref="bindAutoRefreshRef"
            :show="toolbar.showAutoRefreshDropdown.value"
            :enabled="toolbar.autoRefreshEnabled.value"
            :countdown="toolbar.autoRefreshCountdown.value"
            :intervals="toolbar.autoRefreshIntervals"
            :interval-seconds="toolbar.autoRefreshIntervalSeconds.value"
            :interval-label="toolbar.autoRefreshIntervalLabel"
            @toggle="toggleAutoRefreshDropdown"
            @update:enabled="toolbar.setAutoRefreshEnabled"
            @update:interval="toolbar.setAutoRefreshInterval"
          />
          <AccountViewSettingsPopover
            :ref="bindViewSettingsRef"
            :show="toolbar.showViewSettingsPopover.value"
            :active-preset="toolbar.activeViewPreset.value"
            :density="toolbar.rowDensity.value"
            :toggleable-columns="toolbar.toggleableColumns.value"
            :is-column-visible="toolbar.isColumnVisible"
            @toggle="toolbar.toggleViewSettingsPopover"
            @apply-preset="toolbar.applyViewPreset"
            @update:density="toolbar.setRowDensity"
            @toggle-column="toolbar.toggleColumn"
            @reset="toolbar.resetColumnPreferences"
          />
          <AccountToolsMenu
            :ref="bindToolsMenuRef"
            :show="toolbar.showAccountToolsDropdown.value"
            :selected-count="selection.selIds.value.length"
            :selecting-all="selection.selectingAllResults.value"
            :dropdown-style="toolbar.accountToolsDropdownStyle.value"
            :max-height="toolbar.accountToolsDropdownPosition.maxHeight"
            @toggle="toolbar.toggleAccountToolsDropdown"
            @edit-filtered="toolbar.openBulkEditFilteredFromMenu"
            @sync-crs="toolbar.openSyncFromCrs"
            @import-data="toolbar.openImportData"
            @export-data="toolbar.openExportDataDialogFromMenu"
            @error-passthrough="toolbar.openErrorPassthrough"
            @tls-profiles="toolbar.openTLSFingerprintProfiles"
          />
        </template>
      </AccountTableActions>
      <AccountTableFilters
        v-model:searchQuery="filters.params.search"
        :filters="filters.params"
        :groups="filters.groups.value"
        @update:filters="(newFilters) => Object.assign(filters.params, newFilters)"
        @change="filters.debouncedReload"
        @reset-all="filters.resetAllFilters"
      />
      <div
        v-if="toolbar.hasPendingListSync.value"
        class="mt-2 flex items-center justify-between rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-700/40 dark:bg-amber-900/20 dark:text-amber-200"
      >
        <span>{{ t('admin.accounts.listPendingSyncHint') }}</span>
        <button
          type="button"
          class="btn btn-secondary px-2 py-1 text-xs"
          @click="toolbar.syncPendingListChanges"
        >
          {{ t('admin.accounts.listPendingSyncAction') }}
        </button>
      </div>
      <div v-if="authorizationGuard.error.value" role="alert" class="mt-2 flex items-center justify-between gap-3 rounded-lg bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:bg-amber-900/20 dark:text-amber-200">
        <span>{{ t('admin.authorizationGuard.accountStatusLoadFailed') }}</span>
        <button type="button" class="font-medium underline" :disabled="authorizationGuard.loading.value" @click="authorizationGuard.refresh">{{ t('common.retry') }}</button>
      </div>
    </div>

    <TablePageLayout class="accounts-workspace" :density="table.rowDensity.value">
      <template #filters>
        <AccountBulkActionsBar
          ref="bulkBar"
          class="md:mb-1.5"
          :page-count="table.accounts.value.length"
          :page-selected="pageSelected"
          :page-loading="toolbar.loading.value"
          :selected-ids="selection.selIds.value"
          :total-results="table.pagination.total"
          :selecting-all="selection.selectingAllResults.value"
          :all-results-selected="selection.allResultsSelected.value"
          :copying-emails="bulk.copyingEmails.value"
          @copy-emails="bulk.handleCopyEmails"
          @proxy-balance="bulk.openProxyBalance"
          :querying-upstream-quota="bulk.bulkQueryingUpstreamQuota.value"
          :querying-openai-quota="bulk.bulkQueryingOpenAIQuota.value"
          :resetting-openai-quota="bulk.bulkResettingOpenAIQuota.value"
          :syncing-upstream-models="bulk.syncingUpstreamModels.value"
          @delete="bulk.handleBulkDelete"
          @reset-status="bulk.handleBulkResetStatus"
          @refresh-token="bulk.handleBulkRefreshToken"
          @sync-upstream-models="bulk.handleBulkSyncUpstreamModels"
          @query-upstream-quota="bulk.handleBulkQueryUpstreamQuota"
          @query-openai-quota="bulk.handleBulkQueryOpenAIQuota"
          @reset-openai-quota="bulk.handleBulkResetOpenAIQuota"
          @probe-upstream-billing="bulk.handleBulkProbeUpstreamBilling"
          @edit-selected="bulk.openBulkEditSelected"
          @edit-filtered="bulk.openBulkEditFiltered"
          @clear="clearFromBar"
          @select-only-page="selection.selectOnlyPage"
          @select-page="selection.selectPage"
          @select-all-results="selection.handleSelectAllResults"
          @toggle-schedulable="bulk.handleBulkToggleSchedulable"
        />
      </template>

      <template #table>
        <div
          :ref="bindAccountTableRef"
          tabindex="-1"
          class="accounts-grid relative min-w-0 md:flex md:min-h-0 md:flex-auto md:flex-col"
          :aria-busy="toolbar.loading.value"
        >
          <!-- Non-blocking refresh top progress bar -->
          <div
            v-if="toolbar.loading.value && table.accounts.value.length > 0"
            data-test="accounts-refresh-progress"
            class="accounts-refresh-bar pointer-events-none absolute inset-x-0 top-0 z-30 h-0.5 overflow-hidden bg-primary-100/80 dark:bg-primary-950/60"
          >
            <div class="accounts-refresh-bar-indicator h-full w-1/3 bg-primary-500" />
          </div>
          <!-- 切换表格/卡片时重建虚拟器，避免复用另一种滚动容器和行高缓存。 -->
          <DataTable
            :key="desktop ? 'table' : 'cards'"
            class="transition-opacity duration-150"
            :class="{ 'opacity-75': toolbar.loading.value && table.accounts.value.length > 0 }"
            role="region"
            :aria-label="t('admin.accounts.title')"
            :tabindex="desktop ? 0 : undefined"
            :ref="bindDataTableRef"
            :columns="displayColumns"
            :sticky-actions-column="!performanceVisible || tableWidth >= 800"
            :data="table.accounts.value"
            :loading="toolbar.loading.value && table.accounts.value.length === 0"
            row-key="id"
            :clickable-rows="true"
            :active-row-key="table.inspectedAccountId.value"
            :server-side-sort="true"
            @sort="table.handleSort"
            @row-click="handleRowClick"
            default-sort-key="name"
            default-sort-order="asc"
            :sort-storage-key="table.accountSortStorageKey"
            :estimate-row-height="estimatedRowHeight"
            :overscan="5"
            :virtualize-threshold="virtualizeThreshold"
            virtual-anchor="end"
            :window-scroll-margin="desktop ? undefined : scrollMargin"
          >
            <template #header-select>
              <label class="account-check" @click.stop>
                <input
                  ref="headerCheck"
                  type="checkbox"
                  :aria-label="t('admin.accounts.bulkActions.togglePage')"
                  :checked="selection.allVisibleSelected.value"
                  :indeterminate="pageSelected > 0 && !selection.allVisibleSelected.value"
                  :disabled="!table.accounts.value.length || toolbar.loading.value"
                  @focus="rememberCheck"
                  @change="selection.toggleSelectAllVisible($event)"
                />
              </label>
            </template>
            <template #cell-select="{ row }">
              <label class="account-check" @click.stop>
                <input
                  type="checkbox"
                  :aria-label="t('admin.accounts.bulkActions.selectRow', { name: row.name || row.id })"
                  :checked="selection.isSelected(row.id)"
                  @focus="rememberCheck"
                  @change="selection.toggleSel(row.id)"
                />
              </label>
              <button
                v-if="selection.isSelected(row.id)"
                type="button"
                class="jump-to-batch"
                @click.stop="bulkBar?.focusScope()"
              >
                {{ t('admin.accounts.bulkActions.jumpToBar') }}
              </button>
            </template>
            <template #cell-id="{ value }">
              <span class="font-mono text-xs text-gray-500 dark:text-gray-400">#{{ value }}</span>
            </template>
            <template #cell-name="{ row, value }">
              <AccountNameCell
                :name="value"
                :homepage-url="presentation.accountHomepageUrl(row)"
                :email="presentation.accountDisplayEmail(row)"
                :parent-id="row.parent_chatgpt_account_id"
              />
            </template>
            <template #cell-notes="{ value }">
              <span v-if="value" :title="value" class="block max-w-xs truncate text-sm text-gray-600 dark:text-gray-300">{{ value }}</span>
              <span v-else class="text-sm text-gray-400 dark:text-dark-500">-</span>
            </template>
            <template #cell-platform_type="{ row }">
              <div class="flex min-w-0 flex-col gap-1">
                <div class="flex flex-wrap items-center gap-1">
                  <PlatformTypeBadge
                    :platform="row.platform"
                    :type="row.type"
                    :auth-mode="presentation.getOpenAIAuthMode(row)"
                    :plan-type="presentation.getAccountPlanType(row)"
                    :privacy-mode="row.extra?.privacy_mode || row.parent_privacy_mode"
                    :subscription-expires-at="row.credentials?.subscription_expires_at || row.parent_subscription_expires_at"
                  />
                  <span v-if="row.platform === 'multimodal' && mediaProtocolFromCredentials(row.credentials) === 'ark'"
                    class="rounded bg-fuchsia-50 px-1.5 py-0.5 text-[10px] font-medium text-fuchsia-700 dark:bg-fuchsia-900/30 dark:text-fuchsia-300">
                    Ark
                  </span>
                  <span
                    v-if="row.platform === 'multimodal' && row.credentials?.media_protocol === 'third_party_video'"
                    class="text-xs text-gray-500 dark:text-gray-400"
                  >{{ t('admin.accounts.multimodal.thirdPartyVideo') }}</span>
                  <span
                    v-if="presentation.getAntigravityTierLabel(row)"
                    :class="['inline-block rounded px-1.5 py-0.5 text-[10px] font-medium', presentation.getAntigravityTierClass(row)]"
                  >
                    {{ presentation.getAntigravityTierLabel(row) }}
                  </span>
                </div>
                <div
                  v-if="presentation.getOpenAICompactMeta(row)"
                  :class="[
                    'inline-flex items-center gap-1.5 pl-0.5 text-[11px] font-medium leading-4',
                    presentation.getOpenAICompactMeta(row)?.className
                  ]"
                  :title="presentation.getOpenAICompactTitle(row)"
                >
                  <span :class="['h-1.5 w-1.5 rounded-full', presentation.getOpenAICompactMeta(row)?.dotClass]" />
                  <span>{{ presentation.getOpenAICompactMeta(row)?.label }}</span>
                </div>
              </div>
            </template>
            <template #cell-capacity="{ row }">
              <AccountCapacityCell :account="row" />
            </template>
            <template #cell-status="{ row }">
              <div class="flex flex-col items-end gap-1 md:items-start" @click.stop>
                <AccountStatusIndicator :account="row" @show-temp-unsched="rowActions.handleShowTempUnsched" />
                <AuthorizationGuardAccountBadge
                  v-if="isAuthorizationGuardAccount(row) && (authorizationGuard.registrations.value.has(row.id) || (!authorizationGuard.loading.value && !authorizationGuard.error.value))"
                  :registration="authorizationGuard.registrations.value.get(row.id) ?? null"
                  @authorize="authorizationGuard.open(row)"
                />
                <div
                  v-if="row.stream_degraded"
                  class="flex flex-col items-start gap-0.5"
                  :title="t('admin.accounts.streamDegradedTip', { level: row.stream_degradation_level ?? 1, nextProbe: row.stream_next_probe_at ? formatDateTime(row.stream_next_probe_at) : '-' })"
                >
                  <span class="inline-flex items-center rounded bg-amber-100 px-1.5 py-0.5 text-[10px] font-medium text-amber-800 dark:bg-amber-900/40 dark:text-amber-200">
                    {{ t('admin.accounts.streamDegraded', { level: row.stream_degradation_level ?? 1 }) }}
                  </span>
                  <span class="text-[10px] leading-4 text-amber-700 dark:text-amber-300">
                    {{ t('admin.accounts.streamNextProbe', { nextProbe: row.stream_next_probe_at ? formatDateTime(row.stream_next_probe_at) : '-' }) }}
                  </span>
                </div>
              </div>
            </template>
            <template #cell-schedulable="{ row }">
              <button
                type="button"
                role="switch"
                :aria-checked="row.schedulable"
                :disabled="rowActions.togglingSchedulable.value === row.id"
                class="relative inline-flex h-5 w-9 flex-shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 ease-in-out focus:outline-none focus:ring-2 focus:ring-primary-500 focus:ring-offset-2 disabled:cursor-not-allowed disabled:opacity-50 dark:focus:ring-offset-dark-800"
                :class="[row.schedulable ? 'bg-primary-500 hover:bg-primary-600' : 'bg-gray-200 hover:bg-gray-300 dark:bg-dark-600 dark:hover:bg-dark-500']"
                :title="row.schedulable ? t('admin.accounts.schedulableEnabled') : t('admin.accounts.schedulableDisabled')"
                @click.stop="rowActions.handleToggleSchedulable(row)"
              >
                <span
                  class="pointer-events-none inline-block h-4 w-4 transform rounded-full bg-white shadow ring-0 transition duration-200 ease-in-out"
                  :class="[row.schedulable ? 'translate-x-4' : 'translate-x-0']"
                />
              </button>
              <AccountProbeSchedule :account="row" />
            </template>
            <template #cell-today_stats="{ row }">
              <AccountTodayStatsCell
                :stats="upstream.todayStatsByAccountId.value[String(row.id)] ?? null"
                :loading="upstream.todayStatsLoading.value"
                :error="upstream.todayStatsError.value"
              />
            </template>
            <template #header-hourly_usage="{ column }">
              <div class="flex items-center">
                <button
                  type="button"
                  class="inline-flex items-center gap-1 rounded hover:text-primary-700 focus-visible:ring-2 focus-visible:ring-primary-500 dark:hover:text-primary-300"
                  :aria-expanded="!performanceCollapsed"
                  :aria-label="performanceToggleLabel"
                  :title="performanceToggleLabel"
                  @click.stop="performance.toggleAll"
                >
                  {{ column.label }}
                  <Icon :name="performanceCollapsed ? 'chevronDown' : 'chevronUp'" size="xs" aria-hidden="true" />
                </button>
                <HelpTooltip :content="t('admin.accounts.hourlyUsageHint')" width-class="w-80" />
              </div>
            </template>
            <template #cell-hourly_usage="{ row }">
              <AccountHourlyUsageCell
                :stats="row.hourly_usage"
                :upstream-error-threshold="performance.upstreamErrorThreshold.value"
                :can-configure="performance.canConfigure.value"
                :collapsed="performance.isCollapsed(row.id)"
                @update:collapsed="performance.setCollapsed(row.id, $event)"
              />
            </template>
            <template #cell-groups="{ row }">
              <AccountGroupsCell :groups="row.groups" :max-display="4" />
            </template>
            <template #header-usage="{ column }">
              <div class="flex items-center">
                <span>{{ column.label }}</span>
                <HelpTooltip :content="t('admin.accounts.usageWindowsHint')" width-class="w-72" />
              </div>
            </template>
            <template #cell-usage="{ row }">
              <div @click.stop>
                <AccountUsageCell
                  :account="row"
                  :today-stats="upstream.todayStatsByAccountId.value[String(row.id)] ?? null"
                  :today-stats-loading="upstream.todayStatsLoading.value"
                  :manual-refresh-token="upstream.usageManualRefreshToken.value"
                  :bulk-openai-quota-result="upstream.bulkOpenAIQuotaResults.get(row.id)"
                  :query-openai-quota="upstream.queryOpenAIQuota"
                  :upstream-quota-result="upstream.upstreamQuotaResults.get(row.id)"
                  :now="upstream.upstreamBillingNow.value"
                  @account-updated="rowActions.handleAccountUpdated"
                  @account-error="rowActions.handleAccountError"
                  @quota-changed="upstream.onQuotaChanged"
                />
              </div>
            </template>
            <template #cell-proxy="{ row }">
              <div class="flex flex-col gap-1">
                <div v-if="row.proxy" class="flex items-center gap-2">
                  <span class="text-sm text-gray-700 dark:text-gray-300">{{ row.proxy.name }}</span>
                  <span v-if="row.proxy.country_code" class="text-xs text-gray-500 dark:text-gray-400">
                    ({{ row.proxy.country_code }})
                  </span>
                </div>
                <span v-else class="text-sm text-gray-400 dark:text-dark-500">-</span>
                <div v-if="row.proxy && row.proxy.expires_at" class="flex items-center gap-2 text-xs">
                  <span class="text-gray-600 dark:text-gray-300">{{ formatDateTime(row.proxy.expires_at) }}</span>
                  <span :class="presentation.proxyExpiryBadge(row.proxy)">{{ presentation.proxyExpiryText(row.proxy) }}</span>
                </div>
                <div v-if="row.proxy_fallback_origin_id" class="flex items-center gap-1" @click.stop>
                  <span
                    class="inline-flex items-center rounded bg-yellow-100 px-1.5 py-0.5 text-xs font-medium text-yellow-800 dark:bg-yellow-900 dark:text-yellow-200"
                    :title="t('admin.accounts.fallbackActiveTip', { origin: row.proxy_fallback_origin_name })"
                  >
                    {{ t('admin.accounts.fallbackActive') }}
                  </span>
                  <button
                    type="button"
                    class="rounded border border-gray-300 px-1.5 py-0.5 text-xs text-gray-600 hover:bg-gray-100 dark:border-dark-600 dark:text-gray-300 dark:hover:bg-dark-700"
                    @click="rowActions.onRevertFallback(row)"
                  >
                    {{ t('admin.accounts.revertProxy') }}
                  </button>
                </div>
              </div>
            </template>
            <template #cell-rate_multiplier="{ row }">
              <span class="inline-flex items-center gap-1 font-mono text-sm text-gray-700 dark:text-gray-300">
                <span>{{ formatMultiplier(row.rate_multiplier ?? 1) }}x</span>
                <span
                  v-if="row.extra?.upstream_billing_rate_sync_enabled === true"
                  class="inline-flex cursor-help text-emerald-600 dark:text-emerald-400"
                  :aria-label="t('admin.accounts.upstreamBilling.syncedRateTooltip')"
                  :title="t('admin.accounts.upstreamBilling.syncedRateTooltip')"
                  data-testid="account-rate-sync-indicator"
                >
                  <Icon name="sync" size="xs" />
                </span>
              </span>
            </template>
            <template #header-upstream_billing_rate="{ column }">
              <div class="flex items-center gap-1">
                <span>{{ column.label }}</span>
                <span @click.stop>
                  <HelpTooltip :content="t('admin.accounts.upstreamBilling.trustWarning')" width-class="w-80" />
                </span>
              </div>
            </template>
            <template #cell-upstream_billing_rate="{ row }">
              <div @click.stop>
                <UpstreamBillingRateCell
                  :account="row"
                  :global-probe-enabled="upstream.upstreamBillingProbeGloballyEnabled.value"
                  :now="upstream.upstreamBillingNow.value"
                  :probing="upstream.probingUpstreamBilling.has(row.id)"
                  :quota-result="upstream.upstreamQuotaResults.get(row.id)"
                  :quota-error="upstream.upstreamQuotaErrors.get(row.id)"
                  :quota-loading="upstream.queryingUpstreamQuota.has(row.id)"
                  :rate-feedback="upstream.upstreamBillingFeedback.get(row.id)"
                  :quota-feedback="upstream.upstreamQuotaFeedback.get(row.id)"
                  @probe="upstream.handleProbeUpstreamBilling(row)"
                  @query-quota="upstream.handleQueryUpstreamQuota(row)"
                />
              </div>
            </template>
            <template #cell-priority="{ row }">
              <div @click.stop>
                <AccountPriorityCell :account="row" @updated="rowActions.handleAccountUpdated" />
              </div>
            </template>
            <template #header-scheduler_score="{ column }">
              <div class="flex items-center">
                <span>{{ column.label }}</span>
                <HelpTooltip :content="t('admin.accounts.schedulerScore.hint')" width-class="w-80" />
              </div>
            </template>
            <template #cell-scheduler_score="{ row }">
              <div v-if="presentation.getSchedulerScoreRows(row).length" class="flex min-w-[7rem] flex-col gap-0.5 font-mono text-[11px] leading-4">
                <div
                  v-for="score in presentation.getSchedulerScoreRows(row)"
                  :key="String(score.group_id)"
                  class="flex items-center gap-1 whitespace-nowrap text-gray-700 dark:text-gray-300"
                  :title="`${presentation.formatSchedulerScoreGroup(score)} / ${presentation.formatSchedulerScore(score.base_score)} / ${presentation.formatStickySchedulerScore(score)}`"
                >
                  <span class="max-w-[4.75rem] truncate text-gray-500 dark:text-dark-400">{{ presentation.formatSchedulerScoreGroup(score) }}</span>
                  <span class="text-gray-300 dark:text-gray-600">/</span>
                  <span>{{ presentation.formatSchedulerScore(score.base_score) }}</span>
                  <span class="text-gray-300 dark:text-gray-600">/</span>
                  <span class="text-primary-700 dark:text-primary-300">{{ presentation.formatStickySchedulerScore(score) }}</span>
                </div>
              </div>
              <span v-else class="text-sm text-gray-400 dark:text-dark-500">-</span>
            </template>
            <template #cell-last_used_at="{ value }">
              <span class="text-sm text-gray-500 dark:text-dark-400">{{ formatRelativeTime(value) }}</span>
            </template>
            <template #cell-created_at="{ value }">
              <span class="text-sm text-gray-500 dark:text-dark-400">{{ formatDateTime(value) }}</span>
            </template>
            <template #cell-expires_at="{ row, value }">
              <div class="flex flex-col items-start gap-1">
                <span class="text-sm text-gray-500 dark:text-dark-400">{{ presentation.formatExpiresAt(value) }}</span>
                <div v-if="presentation.isExpired(value) || (row.auto_pause_on_expired && value)" class="flex items-center gap-1">
                  <span
                    v-if="presentation.isExpired(value)"
                    class="inline-flex items-center rounded-md bg-amber-100 px-2 py-0.5 text-xs font-medium text-amber-700 dark:bg-amber-900/30 dark:text-amber-300"
                  >
                    {{ t('admin.accounts.expired') }}
                  </span>
                  <span
                    v-if="row.auto_pause_on_expired && value"
                    class="inline-flex items-center rounded-md bg-emerald-100 px-2 py-0.5 text-xs font-medium text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300"
                  >
                    {{ t('admin.accounts.autoPauseOnExpired') }}
                  </span>
                </div>
              </div>
            </template>
            <template #cell-actions="{ row }">
              <div class="flex items-center gap-1" @click.stop>
                <button
                  type="button"
                  class="flex flex-col items-center gap-0.5 rounded-lg p-1.5 text-gray-500 transition-colors hover:bg-gray-100 hover:text-primary-600 dark:hover:bg-dark-700 dark:hover:text-primary-400"
                  @click="rowActions.handleEdit(row)"
                >
                  <svg class="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" stroke-width="1.5"><path stroke-linecap="round" stroke-linejoin="round" d="M16.862 4.487l1.687-1.688a1.875 1.875 0 112.652 2.652L10.582 16.07a4.5 4.5 0 01-1.897 1.13L6 18l.8-2.685a4.5 4.5 0 011.13-1.897l8.932-8.931zm0 0L19.5 7.125M18 14v4.75A2.25 2.25 0 0115.75 21H5.25A2.25 2.25 0 013 18.75V8.25A2.25 2.25 0 015.25 6H10" /></svg>
                  <span class="text-xs">{{ t('common.edit') }}</span>
                </button>
                <button
                  type="button"
                  class="flex flex-col items-center gap-0.5 rounded-lg p-1.5 text-gray-500 transition-colors hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-900/20 dark:hover:text-red-400"
                  @click="rowActions.handleDelete(row)"
                >
                  <svg class="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" stroke-width="1.5"><path stroke-linecap="round" stroke-linejoin="round" d="M14.74 9l-.346 9m-4.788 0L9.26 9m9.968-3.21c.342.052.682.107 1.022.166m-1.022-.165L18.16 19.673a2.25 2.25 0 01-2.244 2.077H8.084a2.25 2.25 0 01-2.244-2.077L4.772 5.79m14.456 0a48.108 48.108 0 00-3.478-.397m-12 .562c.34-.059.68-.114 1.022-.165m0 0a48.11 48.11 0 013.478-.397m7.5 0v-.916c0-1.18-.91-2.164-2.09-2.201a51.964 51.964 0 00-3.32 0c-1.18.037-2.09 1.022-2.09 2.201v.916m7.5 0a48.667 48.667 0 00-7.5 0" /></svg>
                  <span class="text-xs">{{ t('common.delete') }}</span>
                </button>
                <button
                  type="button"
                  class="flex flex-col items-center gap-0.5 rounded-lg p-1.5 text-gray-500 transition-colors hover:bg-gray-100 hover:text-gray-900 dark:hover:bg-dark-700 dark:hover:text-white"
                  @click="rowActions.openMenu(row, $event)"
                >
                  <svg class="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="1.5"><path stroke-linecap="round" stroke-linejoin="round" d="M6.75 12a.75.75 0 11-1.5 0 .75.75 0 011.5 0zM12.75 12a.75.75 0 11-1.5 0 .75.75 0 011.5 0zM18.75 12a.75.75 0 11-1.5 0 .75.75 0 011.5 0z" /></svg>
                  <span class="text-xs">{{ t('common.more') }}</span>
                </button>
              </div>
            </template>
          </DataTable>
        </div>
      </template>

      <template v-if="table.pagination.total > 0" #pagination>
        <Pagination
          class="accounts-pagination"
          :page="table.pagination.page"
          :total="table.pagination.total"
          :page-size="table.pagination.page_size"
          :page-size-options="pageSizeOptions"
          show-mobile-page-size
          @update:page="table.handlePageChange"
          @update:pageSize="table.handlePageSizeChange"
        />
      </template>
    </TablePageLayout>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import { useElementSize, useMediaQuery } from '@vueuse/core'
import { useI18n } from 'vue-i18n'
import TablePageLayout from '@/common/widgets/layout/TablePageLayout.vue'
import DataTable from '@/common/widgets/data/DataTable.vue'
import HelpTooltip from '@/common/widgets/feedback/HelpTooltip.vue'
import Pagination from '@/common/widgets/data/Pagination.vue'
import AccountStatusSummaryBar from '@/features/admin-accounts/presentation/widgets/AccountStatusSummaryBar.vue'
import AccountTableActions from '@/features/admin-accounts/presentation/widgets/AccountTableActions.vue'
import AccountTableFilters from '@/features/admin-accounts/presentation/widgets/AccountTableFilters.vue'
import AccountAutoRefreshMenu from '@/features/admin-accounts/presentation/widgets/AccountAutoRefreshMenu.vue'
import AccountViewSettingsPopover from '@/features/admin-accounts/presentation/widgets/AccountViewSettingsPopover.vue'
import AccountToolsMenu from '@/features/admin-accounts/presentation/widgets/AccountToolsMenu.vue'
import AccountBulkActionsBar from '@/features/admin-accounts/presentation/widgets/AccountBulkActionsBar.vue'
import AccountStatusIndicator from '@/features/admin-accounts/presentation/widgets/AccountStatusIndicator.vue'
import AccountNameCell from './AccountNameCell.vue'
import { useAccountTableViewport } from '../composables/useAccountTableViewport'
import AccountProbeSchedule from '@/features/admin-accounts/presentation/widgets/AccountProbeSchedule.vue'
import AccountUsageCell from '@/features/admin-accounts/presentation/widgets/AccountUsageCell.vue'
import AccountTodayStatsCell from '@/features/admin-accounts/presentation/widgets/AccountTodayStatsCell.vue'
import AccountHourlyUsageCell from '@/features/admin-accounts/presentation/widgets/AccountHourlyUsageCell.vue'
import AccountGroupsCell from '@/features/admin-accounts/presentation/widgets/AccountGroupsCell.vue'
import AccountPriorityCell from '@/features/admin-accounts/presentation/widgets/AccountPriorityCell.vue'
import AccountCapacityCell from '@/features/admin-accounts/presentation/widgets/AccountCapacityCell.vue'
import UpstreamBillingRateCell from '@/features/admin-accounts/presentation/widgets/UpstreamBillingRateCell.vue'
import PlatformTypeBadge from '@/common/widgets/icons/PlatformTypeBadge.vue'
import Icon from '@/common/widgets/icons/Icon.vue'
import { formatDateTime, formatRelativeTime } from '@/core/utils/format'
import { formatMultiplier } from '@/core/utils/formatters'
import { getConfiguredTablePageSizeOptions } from '@/core/utils/tablePreferences'
import { useAccountTableViewContext } from '@/features/admin-accounts/presentation/accountTableViewContext'
import { mediaProtocolFromCredentials } from '../seedance'
import type { Account } from '@/types'
import { AuthorizationGuardAccountBadge, isAuthorizationGuardAccount } from '@/features/admin-authorization-guard/authorizationGuardAccounts'

const { t } = useI18n()
const {
  authorizationGuard,
  filters,
  toolbar,
  selection,
  bulk,
  table,
  presentation,
  upstream,
  rowActions
} = useAccountTableViewContext()

const desktop = useMediaQuery('(min-width: 768px)')
const { width: tableWidth } = useElementSize(table.accountTableRef)
const { performance } = presentation
const { visible: performanceVisible, collapsed: performanceCollapsed } = performance
// 窄桌面上先显示账号名和性能，避免固定操作列盖住右对齐的数值。
const displayColumns = computed(() => {
  const columns = table.cols.value
  if (!desktop.value || tableWidth.value >= 1248 || !performanceVisible.value) return columns
  const metric = columns.find(column => column.key === 'hourly_usage')
  if (!metric) return columns
  const ordered = columns.filter(column => column !== metric)
  ordered.splice(ordered.findIndex(column => column.key === 'name') + 1, 0, metric)
  return ordered
})
const estimatedRowHeight = computed(() => {
  if (!desktop.value) return performanceVisible.value ? (performanceCollapsed.value ? 650 : 840) : 600
  if (!performanceVisible.value || performanceCollapsed.value) return table.estimateRowHeight.value
  return table.rowDensity.value === 'compact' ? 164 : 178
})
const performanceToggleLabel = computed(() => performanceCollapsed.value
  ? t('admin.accounts.hourlyUsage.expandAll')
  : t('admin.accounts.hourlyUsage.collapseAll'))

const pageSizeOptions = [...getConfiguredTablePageSizeOptions(), 100, 200]
const virtualizeThreshold = 50
const { controls, scrollMargin } = useAccountTableViewport(
  () => !desktop.value && table.accounts.value.length > virtualizeThreshold ? table.accountTableRef.value : null
)
const hasSelection = computed(() => selection.selIds.value.length > 0)
const { pageSelected } = selection
const bulkBar = ref<InstanceType<typeof AccountBulkActionsBar> | null>(null)
const headerCheck = ref<HTMLInputElement | null>(null)
let lastCheck: HTMLInputElement | null = null

const rememberCheck = (event: FocusEvent) => {
  lastCheck = event.currentTarget as HTMLInputElement
}

const clearFromBar = async () => {
  selection.clearSelection()
  await nextTick()
  const fallback = headerCheck.value ?? table.accountTableRef.value?.querySelector<HTMLInputElement>('.account-check input')
  const target = lastCheck?.isConnected ? lastCheck : fallback
  target?.focus()
}

const toggleAutoRefreshDropdown = () => {
  toolbar.showAutoRefreshDropdown.value = !toolbar.showAutoRefreshDropdown.value
  toolbar.showAccountToolsDropdown.value = false
  toolbar.showViewSettingsPopover.value = false
}

const bindAutoRefreshRef = (instance: any) => {
  toolbar.autoRefreshDropdownRef.value = instance?.containerRef ?? null
}

const bindViewSettingsRef = (instance: any) => {
  toolbar.viewSettingsDropdownRef.value = instance?.containerRef ?? null
}

const bindToolsMenuRef = (instance: any) => {
  toolbar.accountToolsDropdownRef.value = instance?.containerRef ?? null
  toolbar.accountToolsTriggerRef.value = instance?.triggerRef ?? null
}

const bindAccountTableRef = (el: any) => {
  table.accountTableRef.value = el instanceof HTMLElement ? el : null
}

const bindDataTableRef = (instance: any) => {
  table.dataTableRef.value = instance ?? null
}

const handleRowClick = (row: Account) => {
  if (typeof window !== 'undefined' && window.getSelection()?.toString()) return
  table.openInspector(row)
}
</script>

<style scoped>
.accounts-layout {
  --app-header-height: calc(4rem + 1px);
  --section-gap: 1.5rem;
}
.accounts-layout.density-compact {
  --section-gap: 0.75rem;
}
.accounts-toolbar,
.accounts-pagination,
.accounts-workspace.table-page-layout {
  margin-top: var(--section-gap);
}
.accounts-workspace.table-page-layout {
  @apply h-auto gap-0;
}
.accounts-workspace :deep(.layout-section-scrollable) {
  /* 行高改变时不以表体为文档滚动锚点，让底部分页保持可见。 */
  overflow-anchor: none;
}
.accounts-pagination {
  @apply rounded-xl;
}

/* 顶部工具区跟随页面滚动；批量栏和分页按实际高度占位，表体独占剩余空间。 */
@media (min-width: 768px) {
  .accounts-layout {
    --section-gap: 1rem;
    container: accounts / inline-size;
  }
  .accounts-workspace {
    max-height: calc(100dvh - var(--app-header-height) - var(--accounts-bottom-gap));
  }
  /* 账号表从 768px 就是桌面表格，共享布局到 1024px 才退出 mobile-mode。 */
  .accounts-workspace.table-page-layout :deep(.layout-section-scrollable) {
    @apply min-h-0 flex-auto;
  }
  .accounts-workspace.table-page-layout :deep(.table-scroll-container) {
    @apply h-auto min-h-0 flex-auto overflow-hidden border border-solid bg-white dark:bg-dark-800;
  }
  .accounts-workspace.mobile-mode :deep(.table-wrapper table) {
    min-width: max-content;
  }
  .accounts-grid :deep(.table-wrapper) {
    /* 勾选框 1rem，加上共享表格标准/紧凑密度的左右内边距。 */
    --select-col-width: 3.5rem;
    scroll-padding-top: 3.75rem;
  }
  .accounts-layout.density-compact .accounts-grid :deep(.table-wrapper) {
    --select-col-width: 2.75rem;
    scroll-padding-top: 2.75rem;
  }
}

@container accounts (max-width: 50rem) {
  .accounts-layout :deep([role="tablist"] button) {
    @apply gap-1 px-1;
  }
  .accounts-layout :deep([role="tablist"] button > div) {
    @apply gap-1;
  }
}

.account-check {
  @apply -m-2 inline-flex h-8 w-8 cursor-pointer items-center justify-center align-middle;
}
.account-check input {
  @apply h-4 w-4 cursor-pointer rounded border-gray-300 accent-primary-700 focus-visible:ring-2 focus-visible:ring-primary-500;
}
.accounts-grid :deep(tr:has(.account-check input:checked) > td) {
  @apply bg-primary-50 dark:bg-primary-950;
}
.accounts-grid :deep(tr:has(.account-check input:checked) > td:first-child) {
  @apply shadow-[inset_3px_0] shadow-primary-600 dark:shadow-primary-400;
}
.jump-to-batch {
  @apply sr-only;
}
.jump-to-batch:focus {
  @apply not-sr-only fixed left-1/2 top-20 z-50 -translate-x-1/2 rounded-lg bg-white px-3 py-2 text-sm text-primary-800 ring-2 ring-primary-500 dark:bg-dark-900 dark:text-primary-200;
}

@media (max-width: 767px) {
  .accounts-grid {
    scroll-margin-top: var(--app-header-height);
  }
  .accounts-grid :deep([data-field="name"] > span) {
    flex-shrink: 0;
  }
  .accounts-layout.has-selection {
    padding-bottom: calc(4.5rem + env(safe-area-inset-bottom));
  }
  .account-check {
    @apply -m-3 h-11 w-11;
  }
  .accounts-grid :deep(.space-y-3 > div:has([data-field="select"] .account-check input:checked)) {
    @apply border-primary-400 bg-primary-50 shadow-[inset_3px_0] shadow-primary-600 dark:border-primary-700 dark:bg-primary-950;
  }
  .accounts-layout.has-selection :deep(:is(input, button, a, [tabindex])) {
    scroll-margin-bottom: calc(4.75rem + env(safe-area-inset-bottom));
  }
}

/* 手机卡片优先让性能摘要和标题同行，窄屏或长翻译时整组换行。 */
.accounts-grid :deep([data-field="hourly_usage"]) {
  align-items: baseline;
  flex-wrap: wrap;
  gap: 0.25rem 0.5rem;
}
.accounts-grid :deep([data-field="hourly_usage"] > div) {
  margin-left: auto;
}
.accounts-grid :deep([data-field="usage"]) {
  flex-direction: column;
  align-items: stretch;
  gap: 0.375rem;
}
.accounts-grid :deep([data-field="usage"] > div) {
  text-align: left;
}

@keyframes accounts-progress-slide {
  0% {
    transform: translateX(-100%);
  }
  100% {
    transform: translateX(400%);
  }
}

.accounts-refresh-bar-indicator {
  animation: accounts-progress-slide 1.1s ease-in-out infinite;
}
</style>
