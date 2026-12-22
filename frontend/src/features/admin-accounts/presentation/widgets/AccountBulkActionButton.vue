<template>
  <button
    type="button"
    class="bulk-button"
    :class="variant"
    :title="label"
    :aria-label="label"
    :aria-expanded="expanded"
    :aria-busy="busy"
  >
    <Icon
      :name="busy ? 'refresh' : icon"
      size="sm"
      :class="{ 'animate-spin motion-reduce:animate-none': busy, 'menu-icon': !busy && expanded !== undefined }"
      aria-hidden="true"
    />
    <span class="full-label">{{ label }}</span>
    <span class="short-label">{{ shortLabel }}</span>
    <Icon
      v-if="expanded !== undefined"
      name="chevronDown"
      size="xs"
      class="hidden transition-transform motion-reduce:transition-none md:block"
      :class="{ 'rotate-180': expanded }"
      aria-hidden="true"
    />
  </button>
</template>

<script setup lang="ts">
import Icon from '@/common/widgets/icons/Icon.vue'
import type { IconName } from '@/common/widgets/icons/iconPaths'

withDefaults(defineProps<{
  icon: IconName
  label: string
  shortLabel: string
  variant?: 'primary' | 'danger'
  busy?: boolean
  expanded?: boolean
}>(), { expanded: undefined })
</script>

<style scoped>
.bulk-button {
  @apply inline-flex h-8 items-center justify-center gap-1.5 whitespace-nowrap rounded-lg border border-slate-700 bg-slate-800 px-2.5 font-medium text-slate-100 transition-colors hover:bg-slate-700 disabled:cursor-not-allowed disabled:opacity-60;
}
.bulk-button.primary {
  @apply border-primary-600 bg-primary-700 text-white hover:bg-primary-600;
}
.bulk-button.danger {
  @apply border-rose-500/40 bg-rose-700 text-white hover:bg-rose-600;
}
.short-label, .menu-icon {
  @apply hidden;
}

@container bulk-actions (max-width: 55rem) {
  .bulk-button {
    @apply gap-1 px-1.5;
  }
  .bulk-button:lang(en) .full-label {
    @apply hidden;
  }
  .bulk-button:lang(en) .short-label {
    @apply inline;
  }
}
@container bulk-actions (max-width: 41rem) {
  .full-label {
    @apply hidden;
  }
  .short-label {
    @apply inline;
  }
}
@container bulk-actions (max-width: 32rem) {
  .bulk-button:not([aria-expanded]) :deep(svg) {
    @apply hidden;
  }
  .bulk-button {
    @apply gap-0.5 px-1;
  }
}

@media (max-width: 767px) {
  .bulk-button {
    @apply h-11 w-full flex-col gap-1 border-0 bg-transparent p-0 text-[11px] leading-3;
  }
  .bulk-button.danger {
    @apply bg-transparent text-rose-300 hover:bg-rose-950;
  }
  .menu-icon, .short-label {
    @apply block;
  }
  .full-label {
    @apply hidden;
  }
}
@media (max-width: 410px) {
  .bulk-button:lang(en) {
    @apply text-[10px];
  }
}
@media (max-width: 354px) {
  .bulk-button:lang(en) .short-label {
    @apply hidden;
  }
}
</style>
