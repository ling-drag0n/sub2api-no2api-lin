import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { openAIUsageIdentity } from '@/core/utils/accountUsageRefresh'
import type { Account } from '@/types'
import { bulkUpdate } from '../../data/datasources/adminAccountActions'
import { autoResetCreditError, readAutoResetCredit } from '../accountAutoResetCredit'

/** 列表只改总开关。触发窗口、阈值和运行状态仍分别由编辑页和服务端维护。 */
export function useAutoResetCreditSwitch(account: () => Account, updated: (next: Account) => void) {
  const { t } = useI18n()
  const config = computed(() => readAutoResetCredit(account().extra))
  const eligible = computed(() => account().platform === 'openai' && account().type === 'oauth' && account().parent_account_id == null)
  const conditions = computed(() => {
    const { selected5h, threshold5h, selected7d, threshold7d } = config.value
    return [
      ...(selected5h ? [{ window: '5h', threshold: threshold5h }] : []),
      ...(selected7d ? [{ window: '7d', threshold: threshold7d }] : []),
    ]
  })
  const valid = computed(() => !autoResetCreditError({ ...config.value, enabled: true }))
  const autoEnabled = computed(() => eligible.value && config.value.enabled)
  const autoLabel = computed(() => autoEnabled.value
    ? t('admin.accounts.autoResetCredit.on', { windows: conditions.value.map(c => c.window).join('/') })
    : t('admin.accounts.autoResetCredit.off'))
  const autoConditions = computed(() => valid.value
    ? conditions.value.map(c => `${c.window} ≥ ${Number(c.threshold.toFixed(8))}%`).join(t('admin.accounts.autoResetCredit.or'))
    : t('admin.accounts.autoResetCredit.adjust'))

  const showAutoConfirm = ref(false)
  const savingAuto = ref(false)
  const autoError = ref('')
  let generation = 0
  onBeforeUnmount(() => { generation++ })
  watch(() => openAIUsageIdentity(account()), () => {
    generation++
    savingAuto.value = false
    showAutoConfirm.value = false
    autoError.value = ''
  })
  // 自动刷新改变触发条件后，不能拿原来的确认继续开启。
  watch([autoEnabled, autoConditions], () => {
    showAutoConfirm.value = false
    autoError.value = ''
  })

  async function save(enabled: boolean) {
    if (!eligible.value || savingAuto.value || (enabled && !valid.value)) return
    savingAuto.value = true
    autoError.value = ''
    const request = ++generation
    const id = account().id
    const patch = { auto_reset_credit_enabled: enabled }
    try {
      // 单账号 PUT 会替换 extra。此接口在服务端按键合并并校验已有阈值。
      const result = await bulkUpdate([id], { extra: patch })
      if (request !== generation || id !== account().id) return
      const row = result.results?.find(item => item.account_id === id)
      if (result.success !== 1 || result.failed !== 0 || !row?.success) {
        autoError.value = row?.error || t('admin.accounts.autoResetCredit.saveFailed')
        return
      }
      updated({ ...account(), extra: { ...account().extra, ...patch } })
    } catch {
      if (request === generation) autoError.value = t('admin.accounts.autoResetCredit.saveFailed')
    } finally {
      if (request === generation) savingAuto.value = false
    }
  }

  function toggleAuto() {
    if (!eligible.value || savingAuto.value) return
    if (autoEnabled.value) return save(false)
    if (!valid.value) {
      autoError.value = t('admin.accounts.autoResetCredit.adjust')
      return
    }
    showAutoConfirm.value = true
  }

  function confirmAuto() {
    if (!showAutoConfirm.value) return
    showAutoConfirm.value = false
    return save(true)
  }

  return { autoEnabled, autoLabel, autoConditions, autoError, showAutoConfirm, savingAuto, toggleAuto, confirmAuto }
}
