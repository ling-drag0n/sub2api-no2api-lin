<template>
  <BaseDialog :show="show" :title="t('admin.users.userApiKeys')" width="wide" @close="handleClose">
    <div v-if="user" class="space-y-4">
      <div class="flex items-center gap-3 rounded-xl bg-gray-50 p-4 dark:bg-dark-700">
        <div class="flex h-10 w-10 items-center justify-center rounded-full bg-primary-100 dark:bg-primary-900/30">
          <span class="text-lg font-medium text-primary-700 dark:text-primary-300">{{ user.email.charAt(0).toUpperCase() }}</span>
        </div>
        <div><p class="font-medium text-gray-900 dark:text-white">{{ user.email }}</p><p class="text-sm text-gray-500 dark:text-dark-400">{{ user.username }}</p></div>
      </div>
      <p data-testid="api-key-group-hint" class="rounded-lg border border-blue-100 bg-blue-50 px-3 py-2 text-xs text-blue-700 dark:border-blue-500/30 dark:bg-blue-500/10 dark:text-blue-300">
        {{ t('admin.users.apiKeyGroupHint') }}
      </p>
      <div v-if="loading" class="flex justify-center py-8"><svg class="h-8 w-8 animate-spin text-primary-500" fill="none" viewBox="0 0 24 24"><circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle><path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path></svg></div>
      <div v-else-if="loadError" class="space-y-3 py-8 text-center">
        <p class="text-sm text-gray-500">{{ t('admin.users.failedToLoadApiKeys') }}</p>
        <button class="btn btn-secondary px-3 py-1 text-sm" @click="load(currentPage)">{{ t('common.retry') }}</button>
      </div>
      <div v-else-if="apiKeys.length === 0" class="py-8 text-center"><p class="text-sm text-gray-500">{{ t('admin.users.noApiKeys') }}</p></div>
      <div v-else ref="scrollContainerRef" class="max-h-96 space-y-3 overflow-y-auto" @scroll="closeGroupSelector">
        <div v-for="key in apiKeys" :key="key.id" class="rounded-xl border border-gray-200 bg-white p-4 dark:border-dark-600 dark:bg-dark-800">
          <div class="flex items-start justify-between">
            <div class="min-w-0 flex-1">
              <div class="mb-1 flex items-center gap-2"><span class="font-medium text-gray-900 dark:text-white">{{ key.name }}</span><span :class="['badge text-xs', key.status === 'active' ? 'badge-success' : 'badge-danger']">{{ key.status }}</span></div>
              <p class="truncate font-mono text-sm text-gray-500">{{ key.key.substring(0, 20) }}...{{ key.key.substring(key.key.length - 8) }}</p>
            </div>
          </div>
          <div class="mt-3 flex flex-wrap gap-4 text-xs text-gray-500">
            <span>{{ t('admin.users.columns.id') }}: <span class="select-all font-mono">{{ key.id }}</span></span>
            <div class="flex items-center gap-1">
              <span>{{ t('admin.users.group') }}:</span>
              <button
                :ref="(el) => setGroupButtonRef(key.id, el)"
                @click="openGroupSelector(key)"
                class="-mx-1 -my-0.5 flex cursor-pointer items-center gap-1 rounded-md px-1 py-0.5 transition-colors hover:bg-gray-100 dark:hover:bg-dark-700"
                :disabled="updatingKeyId !== null || !groupsReady"
              >
                <GroupBadge
                  v-if="key.group_id && key.group?.id === key.group_id"
                  :name="key.group.name"
                  :platform="key.group.platform"
                  :subscription-type="key.group.subscription_type"
                  :rate-multiplier="key.group.rate_multiplier"
                  :peak-rate-enabled="key.group.peak_rate_enabled"
                  :peak-start="key.group.peak_start"
                  :peak-end="key.group.peak_end"
                  :peak-rate-multiplier="key.group.peak_rate_multiplier"
                />
                <span v-else-if="key.group_id" class="text-gray-500">{{ groupName(key.group_id, key.group_binding_names) }}</span>
                <span v-else class="text-gray-400 italic">{{ t('admin.users.none') }}</span>
                <svg v-if="updatingKeyId === key.id" class="h-3 w-3 animate-spin text-primary-500" fill="none" viewBox="0 0 24 24"><circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle><path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path></svg>
                <svg v-else class="h-3 w-3 text-gray-400" fill="none" stroke="currentColor" viewBox="0 0 24 24" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M8.25 15L12 18.75 15.75 15m-7.5-6L12 5.25 15.75 9" /></svg>
              </button>
            </div>
            <div class="flex items-center gap-1"><span>{{ t('admin.users.columns.created') }}: {{ formatDateTime(key.created_at) }}</span></div>
          </div>
          <p v-if="hasMismatch(key)" class="mt-2 text-xs text-amber-600 dark:text-amber-400">
            {{ t('admin.users.apiKeyGroupMismatch') }}
          </p>
          <p v-if="hasMismatch(key) || hasRoutingDetails(key)" class="mt-2 break-words text-xs text-gray-500 dark:text-dark-400">
            {{ t('admin.users.apiKeyBindings', { bindings: formatBindings(key) }) }}
          </p>
        </div>
      </div>
      <div v-if="!loading && !loadError && totalPages > 1" class="flex items-center justify-center gap-2">
        <button :disabled="currentPage <= 1 || updatingKeyId !== null" class="btn btn-secondary px-3 py-1 text-sm" @click="load(currentPage - 1)">
          {{ t('pagination.previous') }}
        </button>
        <span class="text-sm text-gray-500 dark:text-dark-400">{{ currentPage }} / {{ totalPages }}</span>
        <button :disabled="currentPage >= totalPages || updatingKeyId !== null" class="btn btn-secondary px-3 py-1 text-sm" @click="load(currentPage + 1)">
          {{ t('pagination.next') }}
        </button>
      </div>
    </div>
  </BaseDialog>

  <!-- Group Selector Dropdown -->
  <Teleport to="body">
    <div
      v-if="groupSelectorKeyId !== null && dropdownPosition"
      ref="dropdownRef"
      class="animate-in fade-in slide-in-from-top-2 fixed z-[100000020] w-64 overflow-hidden rounded-xl bg-white shadow-lg ring-1 ring-black/5 duration-200 dark:bg-dark-800 dark:ring-white/10"
      :style="{ top: dropdownPosition.top + 'px', left: dropdownPosition.left + 'px' }"
    >
      <div class="max-h-64 overflow-y-auto p-1.5">
        <!-- Unbind option -->
        <button
          @click="changeGroup(selectedKeyForGroup!, null)"
          :class="[
            'flex w-full items-center rounded-lg px-3 py-2 text-sm transition-colors',
            !selectedKeyForGroup?.group_id
              ? 'bg-primary-50 dark:bg-primary-900/20'
              : 'hover:bg-gray-100 dark:hover:bg-dark-700'
          ]"
        >
          <span class="text-gray-500 italic">{{ t('admin.users.none') }}</span>
          <svg
            v-if="!selectedKeyForGroup?.group_id"
            class="ml-auto h-4 w-4 shrink-0 text-primary-600 dark:text-primary-400"
            fill="none" stroke="currentColor" viewBox="0 0 24 24" stroke-width="2"
          ><path stroke-linecap="round" stroke-linejoin="round" d="M5 13l4 4L19 7" /></svg>
        </button>
        <!-- Group options -->
        <button
          v-for="group in allGroups"
          :key="group.id"
          @click="changeGroup(selectedKeyForGroup!, group.id)"
          :class="[
            'flex w-full items-center justify-between rounded-lg px-3 py-2 text-sm transition-colors',
            selectedKeyForGroup?.group_id === group.id
              ? 'bg-primary-50 dark:bg-primary-900/20'
              : 'hover:bg-gray-100 dark:hover:bg-dark-700'
          ]"
        >
          <GroupOptionItem
            :name="group.name"
            :platform="group.platform"
            :subscription-type="group.subscription_type"
            :rate-multiplier="group.rate_multiplier"
            :peak-rate-enabled="group.peak_rate_enabled"
            :peak-start="group.peak_start"
            :peak-end="group.peak_end"
            :peak-rate-multiplier="group.peak_rate_multiplier"
            :description="group.description"
            :selected="selectedKeyForGroup?.group_id === group.id"
          />
        </button>
      </div>
    </div>
  </Teleport>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, onUnmounted, type ComponentPublicInstance } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/core/stores/appStore'
import { getAll as getAllAdminGroups } from '@/features/admin-groups/data/datasources/adminGroupQueries'
import { updateApiKeyGroup } from '@/features/admin-usage/data/datasources/apiKeysDatasource'
import { getUserApiKeys } from '@/features/admin-users/data/datasources/adminUsersDatasource'
import { formatDateTime } from '@/core/utils/format'
import type { AdminUser, AdminGroup, ApiKey } from '@/types'
import BaseDialog from '@/common/widgets/feedback/BaseDialog.vue'
import GroupBadge from '@/common/widgets/data/GroupBadge.vue'
import GroupOptionItem from '@/common/widgets/data/GroupOptionItem.vue'

const props = defineProps<{ show: boolean; user: AdminUser | null }>()
const emit = defineEmits(['close', 'success'])
const { t } = useI18n()
const appStore = useAppStore()

const apiKeys = ref<ApiKey[]>([])
const allGroups = ref<AdminGroup[]>([])
const loading = ref(false)
const loadError = ref(false)
const groupsReady = ref(false)
const currentPage = ref(1)
const totalPages = ref(1)
let requestVersion = 0
const updatingKeyId = ref<number | null>(null)
const groupSelectorKeyId = ref<number | null>(null)
const dropdownPosition = ref<{ top: number; left: number } | null>(null)
const dropdownRef = ref<HTMLElement | null>(null)
const scrollContainerRef = ref<HTMLElement | null>(null)
const groupButtonRefs = ref<Map<number, HTMLElement>>(new Map())

const selectedKeyForGroup = computed(() => {
  if (groupSelectorKeyId.value === null) return null
  return apiKeys.value.find((k) => k.id === groupSelectorKeyId.value) || null
})

const groupNames = computed(() => new Map(allGroups.value.map(group => [group.id, group.name])))
const groupName = (groupId: number, names?: Record<number, string>) =>
  groupNames.value.get(groupId) ?? names?.[groupId] ?? `#${groupId}`

const hasMismatch = (key: ApiKey) =>
  !!key.group_bindings?.length && key.group_bindings[0]?.group_id !== key.group_id
const hasRoutingDetails = (key: ApiKey) =>
  key.group_bindings?.length > 1 || key.group_bindings?.[0]?.max_rate_multiplier != null

const formatBindings = (key: ApiKey) => {
  return (key.group_bindings ?? []).map((binding) => {
    const suffix = binding.max_rate_multiplier == null
      ? ''
      : ' (≤' + binding.max_rate_multiplier + '×)'
    return groupName(binding.group_id, key.group_binding_names) + suffix
  }).join(' → ')
}

const setGroupButtonRef = (keyId: number, el: Element | ComponentPublicInstance | null) => {
  if (el instanceof HTMLElement) {
    groupButtonRefs.value.set(keyId, el)
  } else {
    groupButtonRefs.value.delete(keyId)
  }
}

const load = async (page: number) => {
  if (!props.show || !props.user) return
  const version = ++requestVersion
  closeGroupSelector()
  currentPage.value = page
  apiKeys.value = []
  loading.value = true
  loadError.value = false
  groupButtonRefs.value.clear()
  try {
    const result = await getUserApiKeys(props.user.id, page)
    if (version !== requestVersion) return
    totalPages.value = Math.max(1, result.pages || 1)
    if (page > totalPages.value) {
      await load(totalPages.value)
      return
    }
    apiKeys.value = result.items || []
  } catch {
    if (version === requestVersion) loadError.value = true
  } finally {
    if (version === requestVersion) loading.value = false
  }
}

const DROPDOWN_HEIGHT = 272 // max-h-64 = 16rem = 256px + padding
const DROPDOWN_GAP = 4

const openGroupSelector = (key: ApiKey) => {
  if (groupSelectorKeyId.value === key.id) {
    closeGroupSelector()
  } else {
    const buttonEl = groupButtonRefs.value.get(key.id)
    if (buttonEl) {
      const rect = buttonEl.getBoundingClientRect()
      const spaceBelow = window.innerHeight - rect.bottom
      const openUpward = spaceBelow < DROPDOWN_HEIGHT && rect.top > spaceBelow
      dropdownPosition.value = {
        top: openUpward ? rect.top - DROPDOWN_HEIGHT - DROPDOWN_GAP : rect.bottom + DROPDOWN_GAP,
        left: rect.left
      }
    }
    groupSelectorKeyId.value = key.id
  }
}

const closeGroupSelector = () => {
  groupSelectorKeyId.value = null
  dropdownPosition.value = null
}

watch([() => props.show, () => props.user?.id], async ([show, id], _, onCleanup) => {
  let active = true
  onCleanup(() => {
    active = false
    requestVersion++
  })
  closeGroupSelector()
  apiKeys.value = []
  allGroups.value = []
  groupsReady.value = false
  updatingKeyId.value = null
  if (!show || !id) return
  void load(1)
  try {
    const groups = await getAllAdminGroups()
    if (!active) return
    allGroups.value = groups
    groupsReady.value = true
  } catch {
    if (active) appStore.showError(t('admin.users.failedToLoadGroups'))
  }
}, { immediate: true })

const changeGroup = async (key: ApiKey, newGroupId: number | null) => {
  closeGroupSelector()
  const version = requestVersion
  const bindings = key.group_bindings ?? []
  const hasBindingConflict = newGroupId === null
    ? bindings.length > 0
    : bindings.length === 0 || bindings[0]?.group_id !== newGroupId
  const samePrimary = key.group_id === newGroupId || (!key.group_id && newGroupId === null)

  // 选择已经一致的主分组时保留备选绑定和倍率；仅在主列与绑定列表冲突时规范化。
  if (samePrimary && !hasBindingConflict) return

  if (hasRoutingDetails(key) || hasMismatch(key) || newGroupId === null || samePrimary) {
    const target = newGroupId === null
      ? t('admin.users.none')
      : groupName(newGroupId)
    const confirmed = window.confirm(
      newGroupId === null
        ? t('admin.users.apiKeyGroupUnbindConfirm', { count: bindings.length })
        : t('admin.users.apiKeyGroupReplaceConfirm', { target, count: bindings.length })
    )
    if (!confirmed) return
  }

  updatingKeyId.value = key.id
  try {
    const result = await updateApiKeyGroup(key.id, newGroupId, key.group_version)
    // 迟到成功也要让父列表重新读取；当前弹窗仍有效时再更新本地行。
    if (version !== requestVersion) {
      emit('success')
      return
    }
    // Update local data
    const idx = apiKeys.value.findIndex((k) => k.id === key.id)
    if (idx !== -1) {
      apiKeys.value[idx] = result.api_key
    }
    if (result.auto_granted_group_access && result.granted_group_name) {
      appStore.showSuccess(t('admin.users.groupChangedWithGrant', { group: result.granted_group_name }))
    } else {
      appStore.showSuccess(t('admin.users.groupChangedSuccess'))
    }
    emit('success')
  } catch (error: any) {
    if (version !== requestVersion) return
    if (
      error?.status === 409 &&
      (error?.reason === 'API_KEY_GROUP_CONFLICT' || error?.code === 'API_KEY_GROUP_CONFLICT')
    ) {
      appStore.showError(t('admin.users.apiKeyGroupConflict'))
      updatingKeyId.value = null
      await load(currentPage.value)
      return
    }
    appStore.showError(error?.message || t('admin.users.groupChangeFailed'))
  } finally {
    if (version === requestVersion) updatingKeyId.value = null
  }
}

const handleKeyDown = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && groupSelectorKeyId.value !== null) {
    event.stopPropagation()
    closeGroupSelector()
  }
}

const handleClickOutside = (event: MouseEvent) => {
  const target = event.target as HTMLElement
  if (dropdownRef.value && !dropdownRef.value.contains(target)) {
    // Check if the click is on one of the group trigger buttons
    for (const el of groupButtonRefs.value.values()) {
      if (el.contains(target)) return
    }
    closeGroupSelector()
  }
}

const handleClose = () => {
  closeGroupSelector()
  emit('close')
}

onMounted(() => {
  document.addEventListener('click', handleClickOutside)
  document.addEventListener('keydown', handleKeyDown, true)
})

onUnmounted(() => {
  document.removeEventListener('click', handleClickOutside)
  document.removeEventListener('keydown', handleKeyDown, true)
})
</script>
