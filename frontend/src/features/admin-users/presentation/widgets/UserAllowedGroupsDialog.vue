<template>
  <BaseDialog :show="show" :title="t('admin.users.groupConfig')" width="wide" @close="handleClose">
    <div v-if="user" class="space-y-6">
      <!-- 用户信息头部 -->
      <div class="flex items-center gap-4 rounded-2xl bg-gradient-to-r from-primary-50 to-primary-100 p-5 dark:from-primary-900/30 dark:to-primary-800/20">
        <div class="flex h-14 w-14 items-center justify-center rounded-full bg-white shadow-sm dark:bg-dark-700">
          <span class="text-2xl font-semibold text-primary-600 dark:text-primary-400">{{ user.email.charAt(0).toUpperCase() }}</span>
        </div>
        <div class="flex-1">
          <p class="text-lg font-semibold text-gray-900 dark:text-white">{{ user.email }}</p>
          <p class="mt-1 text-sm text-gray-600 dark:text-gray-400">{{ t('admin.users.groupConfigHint', { email: user.email }) }}</p>
          <p class="mt-2 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.users.groupConfigScopeHint') }}</p>
        </div>
      </div>

      <!-- 加载状态 -->
      <div v-if="loading" class="flex justify-center py-12">
        <svg class="h-10 w-10 animate-spin text-primary-500" fill="none" viewBox="0 0 24 24">
          <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
          <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
        </svg>
      </div>

      <div v-else-if="loadError" class="space-y-3 py-12 text-center">
        <p class="text-sm text-gray-500 dark:text-gray-400">{{ t('admin.users.failedToLoadGroups') }}</p>
        <button class="btn btn-secondary px-4 py-2" @click="load">{{ t('common.retry') }}</button>
      </div>

      <fieldset v-else :disabled="submitting" class="min-w-0 space-y-6">
        <!-- 专属分组区域 -->
        <div v-if="exclusiveGroupConfigs.length > 0">
          <div class="mb-3 flex items-center gap-2">
            <div class="h-1.5 w-1.5 rounded-full bg-purple-500"></div>
            <h4 class="text-sm font-semibold text-gray-700 dark:text-gray-300">{{ t('admin.users.exclusiveGroups') }}</h4>
            <span class="text-xs text-gray-400">({{ exclusiveGroupConfigs.filter(c => c.isSelected).length }}/{{ exclusiveGroupConfigs.length }})</span>
          </div>
          <div class="grid gap-3">
            <div
              v-for="config in exclusiveGroupConfigs"
              :key="config.groupId"
              class="group relative overflow-hidden rounded-xl border-2 p-4 transition-all duration-200"
              :class="config.isSelected
                ? 'border-primary-400 bg-primary-50/50 shadow-sm dark:border-primary-500 dark:bg-primary-900/20'
                : 'border-gray-200 bg-white hover:border-gray-300 dark:border-dark-600 dark:bg-dark-800 dark:hover:border-dark-500'"
            >
              <div class="flex items-center gap-4">
                <!-- 复选框 -->
                <div class="flex-shrink-0">
                  <label class="relative flex h-6 w-6 cursor-pointer items-center justify-center">
                    <input
                      type="checkbox"
                      :checked="config.isSelected"
                      :data-testid="`exclusive-group-${config.groupId}`"
                      @change="config.isSelected = !config.isSelected"
                      class="peer sr-only"
                    />
                    <div class="h-5 w-5 rounded-md border-2 border-gray-300 transition-all peer-checked:border-primary-500 peer-checked:bg-primary-500 dark:border-dark-500 peer-checked:dark:border-primary-500">
                      <svg v-if="config.isSelected" class="h-full w-full text-white" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="3">
                        <path stroke-linecap="round" stroke-linejoin="round" d="M5 13l4 4L19 7" />
                      </svg>
                    </div>
                  </label>
                </div>

                <!-- 分组信息 -->
                <div class="min-w-0 flex-1">
                  <div class="flex items-center gap-2">
                    <span class="text-base font-semibold text-gray-900 dark:text-white">{{ config.groupName }}</span>
                    <span class="inline-flex items-center rounded-full bg-purple-100 px-2 py-0.5 text-xs font-medium text-purple-700 dark:bg-purple-900/40 dark:text-purple-300">
                      {{ t('admin.groups.exclusive') }}
                    </span>
                  </div>
                  <div class="mt-1.5 flex items-center gap-3 text-sm">
                    <span class="inline-flex items-center gap-1 text-gray-500 dark:text-gray-400">
                      <PlatformIcon :platform="config.platform" size="xs" />
                      <span>{{ config.platform }}</span>
                    </span>
                    <span class="text-gray-300 dark:text-dark-500">•</span>
                    <span class="text-gray-500 dark:text-gray-400">
                      {{ t('admin.users.defaultRate') }}: <span class="font-medium text-gray-700 dark:text-gray-300">{{ config.defaultRate }}x</span>
                    </span>
                  </div>
                </div>

                <!-- 专属倍率输入 -->
                <div class="flex flex-shrink-0 items-center gap-3">
                  <label class="text-sm font-medium text-gray-600 dark:text-gray-400">{{ t('admin.users.customRate') }}</label>
                  <input
                    type="number"
                    step="0.001"
                    min="0.001"
                    :value="config.customRate ?? ''"
                    :aria-invalid="config.invalidRate"
                    @input="updateCustomRate(config, $event.target as HTMLInputElement)"
                    :placeholder="String(config.defaultRate)"
                    class="hide-spinner w-24 rounded-lg border border-gray-300 bg-white px-3 py-2 text-sm font-medium transition-colors focus:border-primary-500 focus:outline-none focus:ring-2 focus:ring-primary-500/20 dark:border-dark-500 dark:bg-dark-700 dark:focus:border-primary-500"
                  />
                </div>
              </div>
            </div>
          </div>
        </div>

        <!-- 公开分组区域 -->
        <div v-if="publicGroupConfigs.length > 0">
          <div class="mb-3 flex flex-wrap items-center gap-2">
            <div class="h-1.5 w-1.5 rounded-full bg-green-500"></div>
            <h4 class="text-sm font-semibold text-gray-700 dark:text-gray-300">
              {{ restrictPublicGroups ? t('admin.users.publicGroupsRestricted') : t('admin.users.publicGroups') }}
            </h4>
            <span class="text-xs text-gray-400" data-testid="public-groups-count">
              ({{ restrictPublicGroups ? `${selectedPublicCount}/${publicGroupConfigs.length}` : publicGroupConfigs.length }})
            </span>
            <label class="ml-auto flex cursor-pointer items-center gap-2 text-sm text-gray-600 dark:text-gray-400">
              <input
                type="checkbox"
                :checked="restrictPublicGroups"
                data-testid="restrict-public-groups"
                class="h-4 w-4 cursor-pointer rounded border-gray-300 text-primary-600 focus:ring-primary-500 dark:border-dark-500"
                @change="restrictPublicGroups = !restrictPublicGroups"
              />
              {{ t('admin.users.restrictPublicGroups') }}
            </label>
          </div>
          <p class="mb-3 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.users.restrictPublicGroupsHint') }}</p>
          <div class="grid gap-3">
            <div
              v-for="config in publicGroupConfigs"
              :key="config.groupId"
              :data-testid="`public-group-card-${config.groupId}`"
              class="relative overflow-hidden rounded-xl border-2 p-4 transition-all duration-200"
              :class="
                restrictPublicGroups
                  ? config.isSelected
                    ? 'border-green-400 bg-green-50/50 shadow-sm dark:border-green-600 dark:bg-green-900/20'
                    : 'border-gray-200 bg-white hover:border-gray-300 dark:border-dark-600 dark:bg-dark-800 dark:hover:border-dark-500'
                  : 'border-green-200 bg-green-50/50 dark:border-green-800/50 dark:bg-green-900/10'
              "
            >
              <div class="flex items-center gap-4">
                <!-- 未开启限制时公开分组恒可用，仅作展示；开启后才是真实开关 -->
                <div class="flex-shrink-0">
                  <label
                    v-if="restrictPublicGroups"
                    class="relative flex h-6 w-6 cursor-pointer items-center justify-center"
                  >
                    <input
                      type="checkbox"
                      :checked="config.isSelected"
                      :data-testid="`public-group-${config.groupId}`"
                      class="peer sr-only"
                      @change="config.isSelected = !config.isSelected"
                    />
                    <div class="h-5 w-5 rounded-md border-2 border-gray-300 transition-all peer-checked:border-primary-500 peer-checked:bg-primary-500 dark:border-dark-500 peer-checked:dark:border-primary-500">
                      <svg v-if="config.isSelected" class="h-full w-full text-white" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="3">
                        <path stroke-linecap="round" stroke-linejoin="round" d="M5 13l4 4L19 7" />
                      </svg>
                    </div>
                  </label>
                  <div v-else class="flex h-5 w-5 items-center justify-center rounded-md border-2 border-green-400 bg-green-500 dark:border-green-600 dark:bg-green-600">
                    <svg class="h-full w-full text-white" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="3">
                      <path stroke-linecap="round" stroke-linejoin="round" d="M5 13l4 4L19 7" />
                    </svg>
                  </div>
                </div>

                <!-- 分组信息 -->
                <div class="min-w-0 flex-1">
                  <div class="flex items-center gap-2">
                    <span class="text-base font-semibold text-gray-900 dark:text-white">{{ config.groupName }}</span>
                  </div>
                  <div class="mt-1.5 flex items-center gap-3 text-sm">
                    <span class="inline-flex items-center gap-1 text-gray-500 dark:text-gray-400">
                      <PlatformIcon :platform="config.platform" size="xs" />
                      <span>{{ config.platform }}</span>
                    </span>
                    <span class="text-gray-300 dark:text-dark-500">•</span>
                    <span class="text-gray-500 dark:text-gray-400">
                      {{ t('admin.users.defaultRate') }}: <span class="font-medium text-gray-700 dark:text-gray-300">{{ config.defaultRate }}x</span>
                    </span>
                  </div>
                </div>

                <!-- 专属倍率输入 -->
                <div class="flex flex-shrink-0 items-center gap-3">
                  <label class="text-sm font-medium text-gray-600 dark:text-gray-400">{{ t('admin.users.customRate') }}</label>
                  <input
                    type="number"
                    step="0.001"
                    min="0.001"
                    :value="config.customRate ?? ''"
                    :aria-invalid="config.invalidRate"
                    @input="updateCustomRate(config, $event.target as HTMLInputElement)"
                    :placeholder="String(config.defaultRate)"
                    class="hide-spinner w-24 rounded-lg border border-gray-300 bg-white px-3 py-2 text-sm font-medium transition-colors focus:border-primary-500 focus:outline-none focus:ring-2 focus:ring-primary-500/20 dark:border-dark-500 dark:bg-dark-700 dark:focus:border-primary-500"
                  />
                </div>
              </div>
            </div>
          </div>
        </div>

        <!-- 无分组提示 -->
        <div v-if="groupConfigs.length === 0" class="flex flex-col items-center justify-center py-12 text-center">
          <div class="mb-4 flex h-16 w-16 items-center justify-center rounded-full bg-gray-100 dark:bg-dark-700">
            <svg class="h-8 w-8 text-gray-400" fill="none" viewBox="0 0 24 24" stroke="currentColor">
              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 11H5m14 0a2 2 0 012 2v6a2 2 0 01-2 2H5a2 2 0 01-2-2v-6a2 2 0 012-2m14 0V9a2 2 0 00-2-2M5 11V9a2 2 0 012-2m0 0V5a2 2 0 012-2h6a2 2 0 012 2v2M7 7h10" />
            </svg>
          </div>
          <p class="text-gray-500 dark:text-gray-400">{{ t('common.noGroupsAvailable') }}</p>
        </div>
      </fieldset>
    </div>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button @click="handleClose" class="btn btn-secondary px-5">{{ t('common.cancel') }}</button>
        <button @click="handleSave" :disabled="!canSave" class="btn btn-primary px-6">
          <svg v-if="submitting" class="-ml-1 mr-2 h-4 w-4 animate-spin" fill="none" viewBox="0 0 24 24">
            <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
            <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
          </svg>
          {{ submitting ? t('common.saving') : t('common.save') }}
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
import { getAll as getAllAdminGroups } from '@/features/admin-groups/data/datasources/adminGroupQueries'
import { update as updateAdminUser } from '@/features/admin-users/data/datasources/adminUsersDatasource'
import type { AdminUser, GroupPlatform, UpdateUserRequest } from '@/types'
import BaseDialog from '@/common/widgets/feedback/BaseDialog.vue'
import PlatformIcon from '@/common/widgets/icons/PlatformIcon.vue'

interface GroupRateConfig {
  groupId: number
  groupName: string
  platform: GroupPlatform
  isExclusive: boolean
  defaultRate: number
  customRate: number | null
  invalidRate?: boolean
  isSelected: boolean
}

const props = defineProps<{ show: boolean; user: AdminUser | null }>()
const emit = defineEmits(['close', 'success', 'refresh'])
const { t } = useI18n()
const appStore = useAppStore()

const groupConfigs = ref<GroupRateConfig[]>([])
const loading = ref(false)
const loaded = ref(false)
const loadError = ref(false)
const submitting = ref(false)
const restrictPublicGroups = ref(false)
let requestVersion = 0
let originalAllowedGroups = new Set<number>()
let originalRestrictPublicGroups = false
let originalGroupRates: Record<number, number> = {}

const exclusiveGroupConfigs = computed(() => groupConfigs.value.filter((c) => c.isExclusive))
const publicGroupConfigs = computed(() => groupConfigs.value.filter((c) => !c.isExclusive))
const selectedPublicCount = computed(() => publicGroupConfigs.value.filter((c) => c.isSelected).length)

const load = async () => {
  const user = props.user
  if (!user || !props.show) return
  const version = ++requestVersion
  loading.value = true
  loaded.value = false
  loadError.value = false
  originalAllowedGroups = new Set(user.allowed_groups ?? [])
  originalRestrictPublicGroups = user.restrict_public_groups ?? false
  originalGroupRates = { ...user.group_rates }
  try {
    const allGroups = await getAllAdminGroups()
    if (version !== requestVersion) return
    restrictPublicGroups.value = originalRestrictPublicGroups
    groupConfigs.value = allGroups
      .filter(g => g.subscription_type === 'standard' && g.status === 'active')
      .map(g => ({
        groupId: g.id,
        groupName: g.name,
        platform: g.platform,
        isExclusive: g.is_exclusive,
        defaultRate: g.rate_multiplier,
        customRate: originalGroupRates[g.id] ?? null,
        isSelected: (!g.is_exclusive && !originalRestrictPublicGroups) || originalAllowedGroups.has(g.id),
      }))
    loaded.value = true
  } catch {
    if (version === requestVersion) loadError.value = true
  } finally {
    if (version === requestVersion) loading.value = false
  }
}

watch([() => props.show, () => props.user?.id], ([show, userId], _, onCleanup) => {
  onCleanup(() => { requestVersion++ })
  loaded.value = false
  loading.value = false
  loadError.value = false
  submitting.value = false
  groupConfigs.value = []
  if (show && userId) void load()
}, { immediate: true })

const updateCustomRate = (config: GroupRateConfig, input: HTMLInputElement) => {
  config.invalidRate = !input.validity.valid
  if (!config.invalidRate) config.customRate = input.value === '' ? null : input.valueAsNumber
}

const updates = computed<UpdateUserRequest>(() => {
  if (!loaded.value) return {}
  const result: UpdateUserRequest = {}
  const rates: Record<number, number | null> = {}
  // 只修改当前可编辑的授权，保留停用、订阅及目录之外的原有授权。
  const allowedGroups = new Set(originalAllowedGroups)
  const restricted = restrictPublicGroups.value
  if (restricted !== originalRestrictPublicGroups) result.restrict_public_groups = restricted

  for (const config of groupConfigs.value) {
    if (config.invalidRate) return {}
    const { groupId, isExclusive, isSelected, customRate } = config
    if (customRate !== (originalGroupRates[groupId] ?? null)) rates[groupId] = customRate
    // 公开组已默认可用时不碰历史授权；只有明确关闭限制时才清理可见的公开组。
    if (!isExclusive && !restricted && !originalRestrictPublicGroups) continue
    if (isSelected && (isExclusive || restricted)) allowedGroups.add(groupId)
    else allowedGroups.delete(groupId)
  }

  if (allowedGroups.size !== originalAllowedGroups.size || [...allowedGroups].some(id => !originalAllowedGroups.has(id))) {
    result.allowed_groups = [...allowedGroups]
  }
  if (result.allowed_groups !== undefined || result.restrict_public_groups !== undefined) {
    result.expected_group_access = {
      allowed_groups: [...originalAllowedGroups],
      restrict_public_groups: originalRestrictPublicGroups,
    }
  }
  // 空对象会清空用户所有倍率；仅显式清除的单项使用 null。
  if (Object.keys(rates).length) result.group_rates = rates
  return result
})

const canSave = computed(() => props.show && loaded.value && !submitting.value && Object.keys(updates.value).length > 0)

const handleSave = async () => {
  if (!props.user || !canSave.value) return
  const version = requestVersion
  submitting.value = true
  try {
    await updateAdminUser(props.user.id, updates.value)
    // 弹窗已关闭或切换用户时，仍必须刷新父列表；正常路径由 success 统一刷新一次。
    if (version !== requestVersion) {
      emit('refresh')
      return
    }
    appStore.showSuccess(t('admin.users.groupConfigUpdated'))
    emit('success')
    emit('close')
  } catch (error) {
    if (version !== requestVersion) return
    const failure = error as { status?: number; reason?: string }
    if (failure?.status === 409 && failure.reason === 'GROUP_ACCESS_CHANGED') {
      appStore.showError(t('admin.users.groupAccessConflict'))
      emit('refresh')
      handleClose()
      return
    }
    appStore.showError(extractApiErrorMessage(error, t('common.error')))
  } finally {
    if (version === requestVersion) submitting.value = false
  }
}

const handleClose = () => {
  requestVersion++
  submitting.value = false
  loaded.value = false
  emit('close')
}
</script>

<style scoped>
/* 隐藏数字输入框的箭头按钮 */
.hide-spinner::-webkit-outer-spin-button,
.hide-spinner::-webkit-inner-spin-button {
  -webkit-appearance: none;
  margin: 0;
}
.hide-spinner {
  -moz-appearance: textfield;
}
</style>
