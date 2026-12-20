<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatDateTime } from '@/core/utils/format'
import type { Account } from '@/types'

const props = defineProps<{ account: Account }>()
const { t } = useI18n()
// 人工接管后仍保留探针历史，当前停调归属只看服务端标记。
const paused = computed(() => props.account.quality_auto_paused && !props.account.schedulable)
const actions = computed(() => {
  const extra = props.account.extra
  const items = []
  if (extra?.account_quality_paused_at) {
    items.push({ at: extra.account_quality_paused_at, label: t('admin.accounts.answerProbe.lastPaused'), current: paused.value })
  }
  if (extra?.account_quality_resumed_at) {
    items.push({ at: extra.account_quality_resumed_at, label: t('admin.accounts.answerProbe.lastResumed'), current: false })
  }
  return items.sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
    .map(item => ({ ...item, time: formatDateTime(item.at) }))
    .filter(item => item.time)
})
const latest = computed(() => actions.value[0])
const fullTimes = computed(() => actions.value.map(item => `${item.label} ${item.time}`).join('\n'))
</script>

<template>
  <span
    v-if="paused && !latest?.current"
    class="mt-0.5 block text-xs font-medium text-amber-700 dark:text-amber-300"
  >{{ t('admin.accounts.answerProbe.paused') }}</span>
  <details v-if="latest" class="group mt-0.5 text-[11px] leading-4 text-gray-500 dark:text-gray-400" @click.stop>
    <summary class="cursor-pointer select-none" :title="fullTimes">
      <span v-if="latest.current" class="font-medium text-amber-700 dark:text-amber-300">{{ t('admin.accounts.answerProbe.paused') }}</span>
      <span v-else>{{ latest.label }}</span>
      <time :datetime="latest.at" class="block tabular-nums group-open:hidden">
        {{ formatDateTime(latest.at, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }) }}
      </time>
    </summary>
    <div v-for="(action, index) in actions" :key="action.label" class="mx-auto w-24 whitespace-normal">
      <span v-if="index" class="mt-1 block font-medium">{{ action.label }}</span>
      <time :datetime="action.at" class="block tabular-nums">{{ action.time }}</time>
    </div>
  </details>
</template>
