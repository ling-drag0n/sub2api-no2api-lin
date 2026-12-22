<template>
  <div class="account-actions relative flex w-full flex-wrap items-center gap-3 md:w-auto">
    <slot name="before"></slot>
    <button v-if="!batchActive" type="button" @click="$emit('refresh')" :disabled="loading" :aria-label="t('common.refresh')" class="btn btn-secondary">
      <Icon name="refresh" size="md" :class="[loading ? 'animate-spin' : '']" />
    </button>
    <slot name="after"></slot>
    <slot name="beforeCreate"></slot>
    <button v-if="!batchActive" type="button" @click="$emit('create')" class="btn btn-primary">{{ t('admin.accounts.createAccount') }}</button>
    <slot name="afterCreate"></slot>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/common/widgets/icons/Icon.vue'

defineProps<{ loading?: boolean; batchActive?: boolean }>()
defineEmits(['refresh', 'create'])

const { t } = useI18n()
</script>

<style scoped>
@container accounts (max-width: 54rem) {
  .account-actions {
    @apply gap-2;
  }
  .account-actions :deep(.btn) {
    @apply gap-1 px-2;
  }
}
@media (max-width: 410px) {
  .account-actions {
    @apply gap-1.5;
  }
  .account-actions :deep(.btn) {
    @apply px-2;
  }
}
@media (max-width: 360px) {
  .account-actions :deep(.btn) {
    @apply px-1.5 text-xs;
  }
}
</style>
