<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatDateTime } from '@/core/utils/format'
import { getFloatingPanelPosition } from '@/core/utils/floatingPanel'

const props = defineProps<{ history: unknown; summary?: boolean }>()
const { t } = useI18n()
const id = useId()
const strip = ref<HTMLElement>()
const selected = ref<number>()
const panelStyle = ref({})

// 旧历史的综合结果和阶段状态还包含绘图、推理量等判断，不能推断答题正误。
const samples = computed(() => {
  if (!Array.isArray(props.history)) return []
  return props.history.slice(-24).flatMap((entry: unknown) => {
    if (!entry || typeof entry !== 'object') return []
    const item = entry as Record<string, unknown>
    const outcome = item.answer_outcome
    if (outcome !== 'passed' && outcome !== 'wrong' && outcome !== 'error' && outcome !== 'uncertain') return []
    const text = (key: string) => typeof item[key] === 'string' ? item[key] : ''
    return [{
      outcome, preset: text('question_preset'), question: text('question'), at: text('checked_at'),
      expected: text('expected_answer'), actual: text('actual_answer'),
    }]
  })
})
const latest = computed(() => samples.value.length - 1)
const newest = computed(() => samples.value[latest.value])
const current = computed(() => props.summary || selected.value == null ? undefined : samples.value[selected.value])
function questionName(preset: string, short = false) {
  switch (preset) {
    case 'candy': return short ? t('admin.accounts.answerProbe.candyShort') : t('admin.accounts.answerProbe.candy')
    case 'tibo': return t('admin.accounts.answerProbe.tibo')
    case 'custom': return short ? t('admin.accounts.answerProbe.customShort') : t('admin.accounts.answerProbe.custom')
    default: return t('common.unknown')
  }
}
function verdict(outcome: string) {
  switch (outcome) {
    case 'passed': return t('admin.accounts.answerProbe.passed')
    case 'wrong': return t('admin.accounts.answerProbe.wrong')
    case 'error': return t('admin.accounts.answerProbe.error')
    default: return t('admin.accounts.answerProbe.uncertain')
  }
}

function move(delta: number) {
  selected.value = Math.max(0, Math.min(latest.value, (selected.value ?? latest.value) + delta))
}

// 表格和移动端卡片都可能裁切内容。只在查看时定位一个浮层，滚动时跟随当前行。
watch(() => !!current.value, (open, _, onCleanup) => {
  if (!open) return
  function place() {
    if (!strip.value) return
    const anchor = strip.value.getBoundingClientRect()
    const pos = getFloatingPanelPosition(anchor, window.innerWidth, window.innerHeight, { maxWidth: 288 })
    panelStyle.value = {
      left: `${pos.left}px`, width: `${pos.width}px`, maxHeight: `${pos.maxHeight}px`,
      top: pos.top == null ? 'auto' : `${pos.top}px`,
      bottom: pos.bottom == null ? 'auto' : `${pos.bottom}px`,
    }
  }
  place()
  window.addEventListener('scroll', place, true)
  window.addEventListener('resize', place)
  onCleanup(() => {
    window.removeEventListener('scroll', place, true)
    window.removeEventListener('resize', place)
  })
})
</script>

<template>
  <div
    v-if="newest"
    class="flex min-w-0 max-w-full items-center gap-x-1.5 text-xs"
    :class="summary ? 'flex-wrap' : 'flex-1'"
  >
    <slot v-if="summary" name="prefix" />
    <span
      class="shrink-0 font-medium text-gray-800 dark:text-gray-100"
      :class="{ 'w-10 text-center text-[11px] tracking-tight': !summary }"
      :title="questionName(newest.preset)"
    >{{ questionName(newest.preset, true) }}</span>
    <template v-if="summary">
      <span
        :class="newest.outcome === 'passed' ? 'text-emerald-700 dark:text-emerald-400'
          : newest.outcome === 'wrong' ? 'text-red-600 dark:text-red-400' : 'text-gray-500 dark:text-gray-400'"
      >{{ verdict(newest.outcome) }}</span>
      <time class="whitespace-nowrap tabular-nums text-gray-500 dark:text-gray-400" :datetime="newest.at" :title="formatDateTime(newest.at)">
        {{ formatDateTime(newest.at, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }) || '—' }}
      </time>
    </template>
    <div
      v-else
      ref="strip"
      role="listbox"
      tabindex="0"
      aria-orientation="horizontal"
      :aria-label="t('admin.accounts.answerProbe.history')"
      :aria-activedescendant="current ? `${id}-${selected}` : undefined"
      :aria-describedby="current ? id : undefined"
      class="flex min-w-0 cursor-help rounded focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-500"
      @click.stop
      @focus="selected ??= latest"
      @blur="selected = undefined"
      @mouseleave="selected = undefined"
      @keydown.left.prevent="move(-1)"
      @keydown.right.prevent="move(1)"
      @keydown.home.prevent="selected = 0"
      @keydown.end.prevent="selected = latest"
      @keydown.esc.stop="selected = undefined"
    >
      <span
        v-for="(sample, index) in samples"
        :id="`${id}-${index}`"
        :key="index"
        role="option"
        :aria-label="verdict(sample.outcome)"
        :aria-selected="selected === index"
        :data-outcome="sample.outcome"
        class="grid h-5 w-2.5 min-w-0 place-items-center"
        @mouseenter="selected = index"
        @click="strip?.focus(); selected = index"
      >
        <span
          class="aspect-square w-3/4 max-w-1.5 rounded-full"
          :class="[
            sample.outcome === 'passed' ? 'bg-emerald-500' : sample.outcome === 'wrong' ? 'bg-red-500' : 'bg-gray-400 dark:bg-gray-500',
            selected === index && 'ring-1 ring-gray-700 dark:ring-white',
          ]"
        />
      </span>
    </div>
    <Teleport v-if="current" to="body">
      <div
        :id="id"
        role="tooltip"
        :style="panelStyle"
        class="pointer-events-none fixed z-[99999] overflow-hidden whitespace-normal break-words rounded-lg bg-gray-900 p-3 text-left text-xs leading-relaxed text-white shadow-xl ring-1 ring-white/10 dark:bg-gray-800"
      >
        <div class="flex justify-between gap-2 font-medium">
          <span>{{ questionName(current.preset) }}</span>
          <span>{{ verdict(current.outcome) }}</span>
        </div>
        <time class="text-gray-300" :datetime="current.at">{{ formatDateTime(current.at) || '—' }}</time>
        <div class="mt-1 line-clamp-2">{{ t('admin.accounts.answerProbe.expected') }}: {{ current.expected || '—' }}</div>
        <div class="line-clamp-4">{{ t('admin.accounts.answerProbe.actual') }}: {{ current.actual || '—' }}</div>
        <p v-if="current.question" class="mt-1 line-clamp-2 text-gray-300">{{ current.question }}</p>
      </div>
    </Teleport>
  </div>
  <slot v-else name="empty" />
</template>
