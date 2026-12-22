<template>
  <div class="space-y-2 border-t border-gray-100 pt-4 dark:border-dark-700">
    <label class="input-label">{{ t('admin.accounts.openai.planType') }}</label>
    <Select
      v-model="planType"
      :aria-label="t('admin.accounts.openai.planType')"
      :options="planTypeOptions"
    />
    <p class="input-hint">{{ t('admin.accounts.providerSetup.oauthPlanHint') }}</p>
  </div>
  <div class="flex items-center justify-between gap-4 border-t border-gray-100 pt-4 dark:border-dark-700">
    <div class="min-w-0">
      <label class="input-label mb-0">{{ t('admin.accounts.openai.excelBpsEnabled') }}</label>
      <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.openai.excelBpsEnabledDesc') }}</p>
    </div>
    <Toggle
      v-model="excelBpsEnabled"
      data-testid="create-excel-bps"
      :aria-label="t('admin.accounts.openai.excelBpsEnabled')"
    />
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Select, { type SelectOption } from '@/common/widgets/forms/Select.vue'
import Toggle from '@/common/widgets/forms/Toggle.vue'

defineProps<{ planTypeOptions: SelectOption[] }>()
const planType = defineModel<string>('planType', { required: true })
const excelBpsEnabled = defineModel<boolean>('excelBpsEnabled', { required: true })
const { t } = useI18n()
</script>
