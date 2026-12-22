<template>
  <div class="flex min-w-0 max-w-64 flex-col">
    <div class="flex min-w-0 items-center justify-end gap-0.5 md:justify-start">
      <HelpTooltip
        v-if="homepageUrl && name?.trim()"
        :content="homepageUrl"
        width-class="w-max max-w-sm break-all"
        class="-ml-1 mt-1 min-w-0 self-start md:mt-0"
      >
        <template #trigger>
          <a
            :href="homepageUrl"
            target="_blank"
            rel="noopener noreferrer"
            :title="name"
            class="min-w-0 border-b border-dotted border-gray-300 font-medium text-gray-900 dark:border-dark-600 dark:text-white max-md:line-clamp-2 md:truncate"
            @click.stop
          >
            {{ name }}
          </a>
        </template>
      </HelpTooltip>
      <span v-else :title="name" class="min-w-0 font-medium text-gray-900 dark:text-white max-md:line-clamp-2 md:truncate">
        {{ name }}
      </span>
      <button
        v-if="name?.trim()"
        type="button"
        data-testid="copy-account-name"
        :title="copied ? t('common.copied') : copyLabel"
        :aria-label="copyLabel"
        class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded text-gray-500 transition-colors hover:bg-primary-50 hover:text-primary-700 focus-visible:ring-2 focus-visible:ring-primary-500 dark:text-gray-400 dark:hover:bg-primary-950/40 dark:hover:text-primary-300 md:-my-0.5 md:h-6 md:w-6"
        @click.stop="copyToClipboard(name)"
      >
        <Icon
          :name="copied ? 'check' : 'copy'"
          size="sm"
          :class="{ 'text-emerald-600 dark:text-emerald-400': copied }"
          aria-hidden="true"
        />
      </button>
    </div>
    <span
      v-if="email"
      class="max-w-[200px] truncate text-xs text-gray-500 dark:text-gray-400"
      :title="email + (parentId ? ' · ' + parentId : '')"
    >
      {{ email }}
    </span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useClipboard } from '@/common/composables/useClipboard'
import HelpTooltip from '@/common/widgets/feedback/HelpTooltip.vue'
import Icon from '@/common/widgets/icons/Icon.vue'

const props = defineProps<{
  name: string
  homepageUrl?: string | null
  email?: string | null
  parentId?: number | string | null
}>()

const { t } = useI18n()
const { copied, copyToClipboard } = useClipboard()
const copyLabel = computed(() => t('admin.accounts.copyName', { name: props.name }))
</script>
