<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Toggle from '@/common/widgets/forms/Toggle.vue'
import type { AccountPerformancePolicy } from '../../data/dtos/accountInspectionDtos'
import { performanceMetrics, type MetricKey } from './performancePolicy'

const policy = defineModel<AccountPerformancePolicy>({ required: true })
const props = defineProps<{
  errors: string | null
  canDisable: boolean
}>()
const { t } = useI18n()
const details = ref<HTMLDetailsElement>()
const summary = ref<HTMLElement>()
const toggles = ['enabled', 'auto_disable', 'scheduling_enabled'] as const
const bounds = ['min', 'max'] as const
const limits = [
  { key: 'window_minutes', min: 1, max: 1440, step: 1 },
  { key: 'min_samples', min: 1, max: 10000, step: 1 },
  { key: 'target_tps', min: 0, max: undefined, step: 'any' },
  { key: 'target_ttft_ms', min: 0, max: undefined, step: 'any' },
] as const
const summaryLabel = computed(() => {
  const active: string[] = []
  if (policy.value.enabled) active.push(t('admin.accountInspection.performance.monitor'))
  if (policy.value.scheduling_enabled) active.push(t('admin.accountInspection.performance.scheduling'))
  return active.join(' · ') || t('admin.accountInspection.performance.off')
})
function setBound(key: MetricKey, bound: 'min' | 'max', event: Event) {
  const input = event.target as HTMLInputElement
  policy.value[key][bound] = input.value === '' && !input.validity.badInput ? null : input.valueAsNumber
}
onMounted(() => {
  if (window.location.hash !== '#account-performance' || !details.value) return
  details.value.open = true
  // 等路由重置页面滚动位置后，再把面板定位到固定顶栏下方。
  window.requestAnimationFrame(() => {
    if (window.location.hash !== '#account-performance' || !details.value?.open) return
    details.value.scrollIntoView({ block: 'start' })
    summary.value?.focus({ preventScroll: true })
  })
})
watch(() => props.errors, (error, previous) => {
  if (!error || previous || !details.value) return
  details.value.open = true
  summary.value?.focus()
})
</script>

<template>
  <details id="account-performance" ref="details" class="mt-5 scroll-mt-24 rounded-lg border border-gray-200 dark:border-dark-700" data-test="performance-panel">
    <summary ref="summary" class="cursor-pointer px-4 py-3 text-sm font-semibold text-gray-900 dark:text-white">
      {{ t('admin.accountInspection.performance.title') }}
      <span class="ml-2 inline-block text-xs font-normal text-gray-500 dark:text-gray-400">{{ summaryLabel }}</span>
    </summary>
    <div class="space-y-4 border-t border-gray-100 p-4 text-xs text-gray-600 dark:border-dark-700 dark:text-gray-300">
      <p v-if="errors" role="alert" class="rounded-md bg-red-50 px-3 py-2 text-red-700 dark:bg-red-950/40 dark:text-red-300">
        {{ t(`admin.accountInspection.performance.validation.${errors}`) }}
      </p>
      <div class="grid gap-3 md:grid-cols-3">
        <label v-for="key in toggles" :key="key" class="flex items-center justify-between gap-2 rounded-md bg-gray-50 px-3 py-2 text-sm dark:bg-dark-800">
          {{ t(`admin.accountInspection.performance.${key}`) }}
          <Toggle v-model="policy[key]" :aria-label="t(`admin.accountInspection.performance.${key}`)" :data-test="`performance-${key}`" />
        </label>
      </div>
      <div class="space-y-1 leading-relaxed">
        <p>{{ t('admin.accountInspection.performance.monitorHint') }}</p>
        <p v-if="policy.auto_disable && (!policy.enabled || !canDisable)" class="text-amber-700 dark:text-amber-400">
          {{ t('admin.accountInspection.performance.disableInactive') }}
        </p>
        <p>{{ t('admin.accountInspection.performance.schedulingHint') }}</p>
      </div>
      <div class="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <label v-for="field in limits" :key="field.key" class="flex min-w-0 flex-col justify-between gap-1.5">
          {{ t(`admin.accountInspection.performance.${field.key}`) }}
          <input
            v-model.number="policy[field.key]" :data-test="`performance-${field.key}`"
            class="input min-w-0" type="number" required :step="field.step" :min="field.min" :max="field.max"
          />
        </label>
      </div>
      <div class="divide-y divide-gray-100 dark:divide-dark-700">
        <div class="hidden grid-cols-4 gap-x-4 pb-2 text-gray-500 dark:text-gray-400 sm:grid">
          <span>{{ t('admin.accountInspection.performance.metric') }}</span>
          <span v-for="key in bounds" :key="key">{{ t(`admin.accountInspection.performance.${key}`) }}</span>
          <span>{{ t('admin.accountInspection.performance.weight') }}</span>
        </div>
        <div v-for="{ key, weight } in performanceMetrics" :key="key" class="grid grid-cols-3 items-center gap-2 py-2 sm:grid-cols-4 sm:gap-x-4">
          <span class="col-span-3 font-medium text-gray-800 dark:text-gray-200 sm:col-span-1">
            {{ t(`admin.accountInspection.performance.metrics.${key}`) }}
          </span>
          <label v-for="bound in bounds" :key="bound" class="min-w-0">
            <span class="sr-only">{{ t(`admin.accountInspection.performance.metrics.${key}`) }}</span>
            <span class="mb-1 block sm:sr-only">{{ t(`admin.accountInspection.performance.${bound}`) }}</span>
            <input
              class="input min-w-0" type="number" min="0" step="any" :max="key.endsWith('_percent') ? 100 : undefined"
              :data-test="`performance-${key}-${bound}`" :value="policy[key][bound]" placeholder="—"
              @input="setBound(key, bound, $event)"
            />
          </label>
          <label class="min-w-0">
            <span class="sr-only">{{ t(`admin.accountInspection.performance.metrics.${key}`) }}</span>
            <span class="mb-1 block sm:sr-only">{{ t('admin.accountInspection.performance.weight') }}</span>
            <input v-model.number="policy[weight]" :data-test="`performance-${weight}`" class="input min-w-0" type="number" required min="0" max="100" step="any" />
          </label>
        </div>
      </div>
      <p class="leading-relaxed text-gray-500 dark:text-gray-400">{{ t('admin.accountInspection.performance.sourceHint') }}</p>
    </div>
  </details>
</template>
