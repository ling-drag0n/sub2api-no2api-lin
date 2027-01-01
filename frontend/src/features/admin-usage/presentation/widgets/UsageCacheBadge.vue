<template>
  <div>
    <HelpTooltip :content="hint" width-class="w-max !px-3 !py-1.5" class="!ml-0">
      <template #trigger="{ close }">
        <button
          type="button"
          data-testid="cache-diagnostic-trigger"
          aria-haspopup="dialog"
          :aria-label="t('usage.cacheDiagnostic.open') + ' · ' + label"
          class="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-xs font-semibold tabular-nums hover:ring-1 hover:ring-current focus-visible:outline-primary-500"
          :class="comparison.current.rate === null
            ? 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-dark-300'
            : comparison.dropped
              ? 'bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-300'
              : 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-300'"
          @click.stop="close(); emit('open')"
        >
          {{ t('usage.cacheHitRate') }} {{ label }}
          <Icon name="chevronRight" size="xs" />
        </button>
      </template>
    </HelpTooltip>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import HelpTooltip from '@/common/widgets/feedback/HelpTooltip.vue'
import Icon from '@/common/widgets/icons/Icon.vue'
import { compareCache, noPreviousKey, type ObservedUsage } from '../cacheComparison'
import { formatCacheRate } from '../cacheMetrics'

const props = defineProps<{ row: ObservedUsage }>()
const emit = defineEmits<{ open: [] }>()
const { t } = useI18n()
const comparison = computed(() => compareCache(props.row))
const label = computed(() => comparison.value.current.read === null
  ? t('usage.cacheDiagnostic.missing')
  : formatCacheRate(comparison.value.current.rate))
const hint = computed(() => {
  const { prior } = comparison.value
  return prior
    ? t('usage.cacheDiagnostic.hover', { rate: prior.read === null ? t('usage.cacheDiagnostic.missing') : formatCacheRate(prior.rate) })
    : t(noPreviousKey(props.row.cache_diagnostic))
})
</script>
