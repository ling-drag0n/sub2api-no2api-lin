<template>
  <AccountProbeHistory
    v-if="account.extra?.account_quality_history || fallback"
    :key="account.id"
    :history="account.extra?.account_quality_history"
    :summary="summary"
  >
    <template #prefix>
      <span class="mr-auto text-[11px] text-gray-500 dark:text-gray-400">{{ t('admin.accounts.openaiQuotaReset.latestAnswer') }}</span>
    </template>
    <template v-if="fallback" #empty>
      <span class="mr-auto text-gray-500 dark:text-gray-400">{{ fallback }}</span>
    </template>
  </AccountProbeHistory>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { Account } from '@/types'
import AccountProbeHistory from './AccountProbeHistory.vue'

const { t } = useI18n()
defineProps<{
  account: Pick<Account, 'id' | 'extra'>
  summary?: boolean
  fallback?: string
}>()
</script>
