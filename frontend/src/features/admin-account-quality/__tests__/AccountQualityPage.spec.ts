import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { getOverview, runQualityMonitoring, updateSettings, getAllGroups, showSuccess } = vi.hoisted(() => ({
  getOverview: vi.fn(),
  runQualityMonitoring: vi.fn(),
  updateSettings: vi.fn(),
  getAllGroups: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('../data/datasources/accountQualityDatasource', () => ({ getOverview, runQualityMonitoring, updateSettings }))
vi.mock('@/features/admin-groups/data/datasources/adminGroupQueries', () => ({ getAll: getAllGroups }))
vi.mock('@/core/stores/appStore', () => ({ useAppStore: () => ({ showSuccess }) }))
vi.mock('@/core/utils/apiError', () => ({ extractApiErrorMessage: (_error: unknown, fallback: string) => fallback }))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

import AccountQualityPage from '../presentation/pages/AccountQualityPage.vue'
import type { AccountQualityProbePlatform, AccountQualitySettings } from '../data/dtos/accountQualityDtos'

function probeOverview(settings: Partial<AccountQualitySettings> = {}, platforms?: AccountQualityProbePlatform[]) {
  return {
    probe_platforms: platforms,
    settings: {
      enabled: true, stage1_enabled: true, stage1_prompt: 'Custom question', stage1_answer: 'A',
      source_group_id: null, degraded_group_id: null, ...settings,
    },
    question_presets: [
      { id: 'candy', prompt: 'Candy question', answer: '21' },
      { id: 'tibo', prompt: 'Tibo question', answer: 'True' },
    ],
    run: { status: 'succeeded', summary: { inspected: 1 } },
    results: { items: [{ account_id: 1, quality_action: 'auto_resumed', quality_answer_outcome: 'passed', quality_stage1_status: 'wrong' }], total: 1 },
  }
}

async function mountProbePage(settings: Partial<AccountQualitySettings> = {}) {
  getOverview.mockResolvedValueOnce(probeOverview(settings))
  updateSettings.mockImplementation(async (payload) => payload)
  const wrapper = mount(AccountQualityPage, {
    global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
  })
  await flushPromises()
  return wrapper
}

describe('AccountQualityPage', () => {
  beforeEach(() => {
    getOverview.mockReset().mockResolvedValue({
      settings: { enabled: true, interval_minutes: 10, timeout_seconds: 120, model: '', effort: 'medium', prompt: '', failure_threshold: 2, recovery_threshold: 2, degraded_group_id: null, source_group_id: null, max_concurrent: 4, min_confidence: 0.85, inject_turn_state: false, public_enabled: false },
      run: { status: 'succeeded', summary: { inspected: 1, passed: 1, degraded: 0, uncertain: 0, errors: 0, switched: 0 } },
      results: { items: [{ account_id: 1, name: 'quality-account', platform: 'openai', type: 'oauth', quality_status: 'healthy', observed_at: '2026-09-12T00:00:00Z' }], total: 1, page: 1, page_size: 50, pages: 1 },
    })
    getAllGroups.mockResolvedValue([])
    runQualityMonitoring.mockReset()
    updateSettings.mockReset()
    showSuccess.mockReset()
  })

  it('shows captured and injected turn states and exposes the test toggle', async () => {
    getOverview.mockResolvedValueOnce({
      settings: { inject_turn_state: true },
      run: { status: 'succeeded', summary: { inspected: 1, passed: 1, degraded: 0, uncertain: 0, errors: 0, switched: 0 } },
      results: { items: [{ account_id: 2, name: 'state-account', platform: 'openai', quality_status: 'healthy', quality_turn_states: ['captured-state'], quality_injected_turn_states: ['injected-state'] }], total: 1 },
    })
    const wrapper = mount(AccountQualityPage, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: { template: '<span />' }, Toggle: { props: ['modelValue'], template: '<input type="checkbox" :checked="modelValue" />' } } } })
    await flushPromises()
    expect(wrapper.get('[data-testid="quality-captured-turn-states"]').text()).toContain('captured-state')
    expect(wrapper.get('[data-testid="quality-injected-turn-states"]').text()).toContain('injected-state')
    expect((wrapper.get('[data-testid="quality-inject-turn-state"]').element as HTMLInputElement).checked).toBe(true)
  })

  it('renders an independent quality overview', async () => {
    const wrapper = mount(AccountQualityPage, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: { template: '<span />' }, Toggle: { template: '<button />' } } } })
    await flushPromises()
    expect(getOverview).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('quality-account')
    expect(wrapper.text()).toContain('admin.accountQuality.title')
    expect(wrapper.find('input[type="number"][max="200"]').exists()).toBe(true)
    const publicLink = wrapper.find('a[href="/monitor/quality/public"]')
    expect(publicLink.exists()).toBe(true)
    expect(publicLink.attributes('target')).toBe('_blank')
  })

  it('suggests scoped probe models, keeps custom IDs, and exposes model-default effort', async () => {
    const overview = probeOverview({ model: '', effort: 'medium', account_scope: 'oauth' }, [
      { platform: 'openai', models: ['gpt-5.4', 'shared-model'], oauth: true, supports_effort: true },
      { platform: 'gemini', models: ['gemini-3-flash', 'shared-model'], oauth: true, supports_effort: true },
      { platform: 'kimi', models: ['kimi-k3'], oauth: false, supports_effort: false },
    ])
    getOverview.mockResolvedValueOnce(overview)
    updateSettings.mockImplementation(async payload => payload)
    const wrapper = mount(AccountQualityPage, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } } })
    await flushPromises()
    const model = wrapper.get<HTMLInputElement>('input[list="quality-model-suggestions"]')
    expect(wrapper.findAll('datalist option').map(option => option.attributes('value'))).toEqual(['gpt-5.4', 'shared-model', 'gemini-3-flash'])
    expect(wrapper.get('[data-testid="quality-effort"]').text()).toContain('common.accountQuality.effortDefault')
    await model.setValue('  custom-alias  ')
    await wrapper.get('[data-testid="quality-effort"]').setValue('xhigh')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({ model: 'custom-alias', effort: 'xhigh' }))
    await model.setValue('   ')
    await wrapper.get('[data-testid="quality-effort"]').setValue('default')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenLastCalledWith(expect.objectContaining({ model: '', effort: 'default' }))
    wrapper.unmount()
  })

  it('uses the advertised platform flags, keeps the draft when switching scope, and saves the displayed effort', async () => {
    getAllGroups.mockResolvedValue([
      { id: 7, status: 'active', platform: 'openai', name: 'OpenAI' },
      { id: 8, status: 'active', platform: 'other', name: 'Other' },
    ])
    getOverview.mockResolvedValueOnce(probeOverview({ account_scope: 'oauth', effort: 'high' }, [
      { platform: 'openai', models: ['chat'], oauth: true, supports_effort: true },
      { platform: 'other', models: ['text-only'], oauth: false, supports_effort: false },
    ]))
    updateSettings.mockImplementation(async payload => payload)
    const wrapper = mount(AccountQualityPage, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } } })
    await flushPromises()
    const scope = wrapper.get('[data-testid="quality-account-scope"]')
    const effort = wrapper.get<HTMLSelectElement>('[data-testid="quality-effort"]')
    expect(wrapper.get('[data-testid="quality-source-group"]').text()).not.toContain('Other')
    await scope.setValue('all')
    expect(wrapper.text()).toContain('admin.accountQuality.effortMixedHint')
    await scope.setValue('group')
    const source = wrapper.get('[data-testid="quality-source-group"]')
    await source.setValue('8')
    expect(wrapper.findAll('datalist option').map(option => option.attributes('value'))).toEqual(['text-only'])
    expect(effort.element.disabled).toBe(true)
    expect(effort.element.value).toBe('default')
    expect(wrapper.text()).toContain('admin.accountQuality.effortUnsupportedHint')
    await source.setValue('7')
    expect(effort.element.disabled).toBe(false)
    expect(effort.element.value).toBe('high')
    await source.setValue('8')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({ source_group_id: 8, effort: 'default' }))
    wrapper.unmount()
  })

  it('renders a failed quality probe as an error rather than healthy', async () => {
    getOverview.mockResolvedValueOnce({
      settings: {},
      run: { status: 'succeeded', summary: { inspected: 1, passed: 0, degraded: 0, uncertain: 0, errors: 1, switched: 0 } },
      results: { items: [{ account_id: 478, name: 'timeout-account', platform: 'openai', quality_status: 'error', quality_error: 'Stream read error: context deadline exceeded', quality_latency_ms: 120000 }], total: 1 },
    })
    const wrapper = mount(AccountQualityPage, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: { template: '<span />' }, Toggle: { template: '<button />' } } } })
    await flushPromises()
    const row = wrapper.find('tbody tr')
    expect(row.text()).toContain('admin.accountQuality.errors')
    expect(row.text()).not.toContain('healthy')
    expect(row.find('span.text-red-600').exists()).toBe(true)
  })

  it('prefills server presets, keeps them editable, and does not overwrite drafts while polling', async () => {
    vi.useFakeTimers()
    const wrapper = await mountProbePage()
    try {
      const preset = wrapper.get('[data-testid="quality-question-preset"]')
      const prompt = wrapper.get<HTMLTextAreaElement>('[data-testid="quality-question-prompt"]')
      const answer = wrapper.get<HTMLInputElement>('[data-testid="quality-question-answer"]')
      await preset.setValue('candy')
      expect(prompt.element.value).toBe('Candy question')
      expect(answer.element.value).toBe('21')
      await preset.setValue('custom')
      expect(prompt.element.value).toBe('Custom question')
      await preset.setValue('tibo')
      expect(prompt.element.value).toBe('Tibo question')
      expect(answer.element.value).toBe('True')
      await prompt.setValue('Edited question')
      await answer.setValue('False')
      runQualityMonitoring.mockResolvedValueOnce({ ...probeOverview(), run: { status: 'running', summary: {} } })
      getOverview.mockResolvedValueOnce(probeOverview())
      await wrapper.get('header button.btn-primary').trigger('click')
      await flushPromises()
      await vi.advanceTimersByTimeAsync(5000)
      expect(getOverview).toHaveBeenCalledTimes(2)
      expect(prompt.element.value).toBe('Edited question')
      await wrapper.get('form').trigger('submit')
      await flushPromises()
      expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
        question_preset: 'tibo', stage1_prompt: 'Edited question', stage1_answer: 'False',
      }))
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('keeps legacy group switching, then enables text-only scheduling with explicit targets', async () => {
    getAllGroups.mockResolvedValue([
      { id: 1, status: 'active', platform: 'gemini', name: 'Source' },
      { id: 2, status: 'active', platform: 'gemini', name: 'Degraded' },
    ])
    const wrapper = await mountProbePage({ source_group_id: 1, degraded_group_id: 2, stage1_enabled: false })
    const action = wrapper.get<HTMLSelectElement>('[data-testid="quality-action-mode"]')
    const scope = wrapper.get<HTMLSelectElement>('[data-testid="quality-account-scope"]')
    expect(scope.element.value).toBe('oauth')
    expect(action.element.value).toBe('switch_group')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
      account_scope: 'oauth', source_group_id: 1, action_mode: 'switch_group', degraded_group_id: 2,
    }))
    await action.setValue('auto_pause')
    expect(wrapper.get('[data-testid="quality-stage1-switch"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.get('[data-testid="quality-stage1-switch"]').attributes('disabled')).toBeDefined()
    await scope.setValue('accounts')
    const ids = wrapper.get('[data-testid="quality-account-ids"]')
    for (const invalid of ['', '-1, 3', '5.2, 6', '1e2', '9007199254740992', Array.from({ length: 1001 }, (_, i) => i + 1).join(',')]) {
      await ids.setValue(invalid)
      await wrapper.get('form').trigger('submit')
    }
    expect(updateSettings).toHaveBeenCalledTimes(1)
    await ids.setValue('3, 4，4 7')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenLastCalledWith(expect.objectContaining({
      account_scope: 'accounts', account_ids: [3, 4, 7], source_group_id: null,
      action_mode: 'auto_pause', degraded_group_id: null, stage1_enabled: true,
    }))
    const row = wrapper.get('tbody tr')
    expect(row.text()).toContain('admin.accountQuality.autoResumed')
    expect(row.text()).toContain('admin.accountQuality.answerCorrect')
    expect(row.text()).toContain('admin.accountQuality.stageWrong')
    wrapper.unmount()
  })

  it('opts in to resuming manual pauses with the existing recovery threshold', async () => {
    const wrapper = await mountProbePage({ action_mode: 'auto_pause', recovery_threshold: 3 })
    const toggle = wrapper.get('[data-testid="quality-auto-resume-manual"]')
    expect(toggle.attributes('aria-checked')).toBe('false')
    expect(wrapper.get('form').text()).not.toContain('admin.accountQuality.autoResumeManualHint')
    await toggle.trigger('click')
    expect(wrapper.get('form').text()).toContain('admin.accountQuality.autoResumeManualHint')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
      action_mode: 'auto_pause', auto_resume_manual: true, recovery_threshold: 3,
    }))
    expect(toggle.attributes('aria-checked')).toBe('true')
    wrapper.unmount()
  })

  it.each(['record', 'switch_group'])('disables manual recovery when switching to %s', async mode => {
    getAllGroups.mockResolvedValue([{ id: 5, status: 'active', platform: 'openai', name: 'Degraded' }])
    const wrapper = await mountProbePage({ action_mode: 'auto_pause', auto_resume_manual: true })
    const selector = '[data-testid="quality-auto-resume-manual"]'
    expect(wrapper.get(selector).attributes('aria-checked')).toBe('true')
    await wrapper.get('[data-testid="quality-action-mode"]').setValue(mode)
    expect(wrapper.find(selector).exists()).toBe(false)
    if (mode === 'switch_group') await wrapper.get('[data-testid="quality-degraded-group"]').setValue('5')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({ action_mode: mode, auto_resume_manual: false }))
    wrapper.unmount()
  })

  it('shows a wrong answer and why the last available account stayed in rotation', async () => {
    const overview = probeOverview({ action_mode: 'auto_pause' })
    overview.results.items[0].quality_action = 'kept_last_account'
    overview.results.items[0].quality_answer_outcome = 'wrong'
    getOverview.mockResolvedValueOnce(overview)
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    await flushPromises()
    const row = wrapper.get('tbody tr')
    expect(row.text()).toContain('admin.accountQuality.answerWrong')
    expect(row.text()).toContain('admin.accountQuality.keptLastAccount')
    wrapper.unmount()
  })

  it('distinguishes skipped probes from disabled stages and request failures', async () => {
    const overview = probeOverview()
    getOverview.mockResolvedValueOnce({
      ...overview,
      results: { items: [{ account_id: 7, quality_phase: 'skipped', quality_status: 'skipped',
        quality_stage1_status: 'skipped', quality_stage2_status: 'disabled' }], total: 1 },
    })
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    await flushPromises()
    const row = wrapper.get('tbody tr').text()
    expect(row).toContain('S1 admin.accountQuality.skipped')
    expect(row).toContain('S2 admin.accountQuality.stageDisabled')
    expect(row).not.toContain('admin.accountQuality.errors')
    wrapper.unmount()
  })

  it('distinguishes cross-platform recording from a failed group update', async () => {
    const overview = probeOverview({ account_scope: 'all', action_mode: 'switch_group', degraded_group_id: 2 })
    overview.results.items[0].quality_action = 'group_platform_skipped'
    getOverview.mockResolvedValueOnce(overview)
    getAllGroups.mockResolvedValue([{ id: 2, status: 'active', platform: 'gemini', name: 'Degraded' }])
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    await flushPromises()
    expect(wrapper.get('form').text()).toContain('admin.accountQuality.switchGroupHint')
    expect(wrapper.get('tbody tr').text()).toContain('admin.accountQuality.groupPlatformSkipped')
    wrapper.unmount()
  })

  it('requires an active group for group scope and drops inactive filters on record-only saves', async () => {
    getAllGroups.mockResolvedValue([
      { id: 5, status: 'active', platform: 'antigravity', name: 'Other' },
      { id: 6, status: 'active', platform: 'deepseek', name: 'CN group' },
      { id: 7, status: 'active', platform: 'anthropic', name: 'Connection only' },
      { id: 9, status: 'inactive', platform: 'openai', name: 'Inactive' },
    ])
    const wrapper = await mountProbePage({
      account_scope: 'accounts', account_ids: [9], action_mode: 'auto_pause',
    })
    const scope = wrapper.get('[data-testid="quality-account-scope"]')
    await scope.setValue('group')
    const groups = wrapper.get('[data-testid="quality-source-group"]')
    expect(groups.text()).toContain('Other')
    expect(groups.text()).toContain('CN group')
    expect(groups.text()).not.toContain('Connection only')
    expect(groups.text()).not.toContain('Inactive')
    await wrapper.get('form').trigger('submit')
    expect(updateSettings).not.toHaveBeenCalled()
    await groups.setValue('5')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
      account_scope: 'group', source_group_id: 5, account_ids: [],
    }))
    await scope.setValue('all')
    await wrapper.get('[data-testid="quality-action-mode"]').setValue('record')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenLastCalledWith(expect.objectContaining({
      account_scope: 'all', source_group_id: null, account_ids: [], action_mode: 'record', degraded_group_id: null,
    }))
    wrapper.unmount()
  })
})
