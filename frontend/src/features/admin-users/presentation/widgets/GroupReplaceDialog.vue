<template>
  <BaseDialog :show="show" :title="t('admin.users.replaceGroupTitle')" width="narrow" @close="$emit('close')">
    <div v-if="oldGroup" class="space-y-4">
      <!-- 提示信息 -->
      <p class="text-sm text-gray-600 dark:text-gray-400">
        {{ t('admin.users.replaceGroupHint', { old: oldGroup.name }) }}
      </p>

      <!-- 当前分组 -->
      <div class="rounded-lg border border-gray-200 bg-gray-50 p-3 dark:border-dark-600 dark:bg-dark-800">
        <div class="flex items-center gap-2">
          <Icon name="shield" size="sm" class="text-purple-500" />
          <span class="font-medium text-gray-900 dark:text-white">{{ oldGroup.name }}</span>
          <Icon name="arrowRight" size="sm" class="ml-auto text-gray-400" />
          <span v-if="selectedGroup" class="font-medium text-primary-600 dark:text-primary-400">
            {{ selectedGroup.name }}
          </span>
          <span v-else class="text-sm text-gray-400">?</span>
        </div>
      </div>

      <!-- 可选分组列表 -->
      <div v-if="availableGroups.length > 0" class="max-h-64 space-y-2 overflow-y-auto">
        <label
          v-for="group in availableGroups"
          :key="group.id"
          class="flex cursor-pointer items-center gap-3 rounded-lg border-2 p-3 transition-all"
          :class="selectedGroupId === group.id
            ? 'border-primary-400 bg-primary-50/50 dark:border-primary-500 dark:bg-primary-900/20'
            : 'border-gray-200 hover:border-gray-300 dark:border-dark-600 dark:hover:border-dark-500'"
        >
          <input
            type="radio"
            :value="group.id"
            :disabled="submitting"
            v-model="selectedGroupId"
            class="sr-only"
          />
          <div
            class="flex h-5 w-5 items-center justify-center rounded-full border-2 transition-all"
            :class="selectedGroupId === group.id
              ? 'border-primary-500 bg-primary-500'
              : 'border-gray-300 dark:border-dark-500'"
          >
            <div v-if="selectedGroupId === group.id" class="h-2 w-2 rounded-full bg-white"></div>
          </div>
          <div class="flex-1">
            <span class="font-medium text-gray-900 dark:text-white">{{ group.name }}</span>
            <span class="ml-2 text-xs text-gray-400">{{ group.platform }}</span>
          </div>
        </label>
      </div>

      <!-- 无可选分组 -->
      <div v-else class="py-6 text-center text-sm text-gray-400">
        {{ t('admin.users.noOtherGroups') }}
      </div>
    </div>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button @click="$emit('close')" class="btn btn-secondary px-5">{{ t('common.cancel') }}</button>
        <button
          @click="handleReplace"
          :disabled="!selectedGroup || submitting"
          class="btn btn-primary px-6"
        >
          <svg v-if="submitting" class="-ml-1 mr-2 h-4 w-4 animate-spin" fill="none" viewBox="0 0 24 24">
            <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
            <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
          </svg>
          {{ submitting ? t('common.saving') : t('admin.users.replaceGroupConfirm') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref, watch, computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/core/stores/appStore'
import { extractApiErrorMessage } from '@/core/utils/apiError'
import { replaceGroup } from '@/features/admin-users/data/datasources/adminUsersDatasource'
import type { AdminUser, AdminGroup } from '@/types'
import BaseDialog from '@/common/widgets/feedback/BaseDialog.vue'
import Icon from '@/common/widgets/icons/Icon.vue'

interface Props {
  show: boolean
  user: AdminUser | null
  oldGroup: { id: number; name: string } | null
  allGroups: AdminGroup[]
}

const props = defineProps<Props>()
const emit = defineEmits(['close', 'success', 'refresh'])
const { t } = useI18n()
const appStore = useAppStore()

const selectedGroupId = ref<number | null>(null)
const submitting = ref(false)
let dialogVersion = 0

// 允许从停用分组迁出，目标必须与来源同平台且仍处于启用状态。
const availableGroups = computed(() => {
  const source = props.allGroups.find(group => group.id === props.oldGroup?.id)
  if (!source?.platform || !source.is_exclusive || source.subscription_type !== 'standard') return []
  if (!props.user?.allowed_groups?.includes(source.id)) return []
  return props.allGroups.filter(group =>
    group.id !== source.id && group.platform === source.platform &&
    group.status === 'active' && group.is_exclusive && group.subscription_type === 'standard'
  )
})

const selectedGroup = computed(() => availableGroups.value.find(group => group.id === selectedGroupId.value))

watch([() => props.show, () => props.user?.id, () => props.oldGroup?.id], () => {
  dialogVersion++
  selectedGroupId.value = null
  submitting.value = false
})

watch(selectedGroup, (group) => {
  if (!group) selectedGroupId.value = null
})

const handleReplace = async () => {
  if (!props.show || !props.user || !props.oldGroup || !selectedGroup.value || submitting.value) return
  const version = dialogVersion
  submitting.value = true

  try {
    const result = await replaceGroup(props.user.id, props.oldGroup.id, selectedGroup.value.id)
    emit('success')
    if (version !== dialogVersion) return
    appStore.showSuccess(t('admin.users.replaceGroupSuccess', { count: result.migrated_keys }))
    emit('close')
  } catch (error) {
    if (version === dialogVersion) {
      const failure = error as { status?: number; reason?: string; code?: string }
      if (failure.status === 409 && (failure.reason === 'GROUP_ACCESS_CHANGED' || failure.code === 'GROUP_ACCESS_CHANGED')) {
        appStore.showError(extractApiErrorMessage(error, t('common.error')))
        emit('refresh')
        emit('close')
        return
      }
      appStore.showError(extractApiErrorMessage(error, t('common.error')))
    }
  } finally {
    if (version === dialogVersion) submitting.value = false
  }
}
</script>
