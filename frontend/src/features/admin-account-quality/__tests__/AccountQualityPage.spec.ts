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

  it('keeps raw turn states out of the summary and opens them on demand', async () => {
    getOverview.mockResolvedValueOnce({
      settings: { inject_turn_state: true },
      run: { status: 'succeeded', summary: { inspected: 1, passed: 1, degraded: 0, uncertain: 0, errors: 0, switched: 0 } },
      results: { items: [{ account_id: 2, name: 'state-account', platform: 'openai', quality_status: 'healthy', quality_turn_states: ['captured-state'], quality_injected_turn_states: ['injected-state'] }], total: 1 },
    })
    const wrapper = mount(AccountQualityPage, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: { template: '<span />' }, Toggle: { props: ['modelValue'], template: '<input type="checkbox" :checked="modelValue" />' } } } })
    await flushPromises()
    const toggle = wrapper.get('tbody button[aria-expanded]')
    expect(toggle.attributes('aria-expanded')).toBe('false')
    expect(wrapper.get('tbody').text()).not.toContain('captured-state')
    await toggle.trigger('click')
    expect(toggle.attributes('aria-expanded')).toBe('true')
    expect(wrapper.get('[data-testid="quality-captured-turn-states"]').text()).toContain('captured-state')
    expect(wrapper.get('[data-testid="quality-injected-turn-states"]').text()).toContain('injected-state')
    await toggle.trigger('click')
    expect(wrapper.get('tbody').text()).not.toContain('injected-state')
    expect((wrapper.get('[data-testid="quality-inject-turn-state"]').element as HTMLInputElement).checked).toBe(true)
    wrapper.unmount()
  })

  it('keeps expanded rows while polling and resets them for the next run', async () => {
    vi.useFakeTimers()
    const overview = probeOverview()
    const result = {
      ...overview,
      run: { ...overview.run, run_id: 'first', status: 'running' },
      results: { ...overview.results, page: 1, page_size: 50, pages: 1 },
    }
    getOverview.mockResolvedValue(result)
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    try {
      await flushPromises()
      const details = () => wrapper.get('tbody button[aria-expanded]')
      await details().trigger('click')
      await vi.advanceTimersByTimeAsync(5000)
      expect(getOverview).toHaveBeenCalledTimes(2)
      expect(details().attributes('aria-expanded')).toBe('true')
      getOverview.mockResolvedValueOnce({ ...result, run: { ...result.run, run_id: 'second' } })
      await vi.advanceTimersByTimeAsync(5000)
      expect(details().attributes('aria-expanded')).toBe('false')
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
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
      results: { items: [{ account_id: 478, name: 'timeout-account', platform: 'openai', quality_status: 'error', quality_error: 'Stream read error: context deadline exceeded', quality_latency_ms: 120000, quality_reasoning_tokens: 0 }], total: 1 },
    })
    const wrapper = mount(AccountQualityPage, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: { template: '<span />' }, Toggle: { template: '<button />' } } } })
    await flushPromises()
    const row = wrapper.find('tbody tr')
    expect(row.text()).toContain('admin.accountQuality.errors')
    expect(row.text()).not.toContain('healthy')
    expect(row.find('.badge-danger').exists()).toBe(true)
    expect(row.text()).not.toContain('common.unknown')
    expect(row.text()).toContain('Stream read error')
    await row.get('button[aria-expanded]').trigger('click')
    expect(wrapper.get('tbody tr:nth-child(2)').text()).toContain('Stream read error: context deadline exceeded')
    wrapper.unmount()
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
    expect(row).toContain('admin.accountQuality.textStage admin.accountQuality.skipped')
    expect(row).toContain('admin.accountQuality.drawingStage admin.accountQuality.stageDisabled')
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

  it('sends debounced result-table search and applies combined filters and sorting', async () => {
    vi.useFakeTimers()
    const first = probeOverview()
    const second = {
      ...first,
      results: {
        items: [{ account_id: 9, name: 'filtered-account', platform: 'gemini', quality_status: 'degraded' }],
        total: 1, page: 1, page_size: 20, pages: 1,
      },
    }
    getOverview.mockReset()
    getOverview.mockResolvedValueOnce(first).mockResolvedValue(second)
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    try {
      await flushPromises()
      const search = wrapper.get<HTMLInputElement>('.result-table input[type="search"]')
      await search.setValue('filtered')
      expect(getOverview).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(299)
      expect(getOverview).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(1)
      await flushPromises()
      expect(getOverview).toHaveBeenCalledWith(
        expect.objectContaining({ page: 1, search: 'filtered' }),
        expect.any(AbortSignal),
      )

      await wrapper.get('.result-table select[name="status"]').setValue('degraded')
      await wrapper.get('.result-table select[name="answer"]').setValue('wrong')
      await wrapper.get('.result-table select[name="action"]').setValue('auto_paused')
      await wrapper.get('.result-table thead button[data-sort="quality_latency_ms"]').trigger('click')
      await flushPromises()
      expect(getOverview).toHaveBeenLastCalledWith(
        expect.objectContaining({
          page: 1, search: 'filtered', status: 'degraded', answer: 'wrong',
          action: 'auto_paused', sort_by: 'quality_latency_ms', sort_order: 'asc',
        }),
        expect.any(AbortSignal),
      )
      await wrapper.get('.result-table thead button[data-sort="quality_latency_ms"]').trigger('click')
      await flushPromises()
      expect(getOverview).toHaveBeenLastCalledWith(
        expect.objectContaining({ sort_by: 'quality_latency_ms', sort_order: 'desc' }),
        expect.any(AbortSignal),
      )
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('keeps the current query across pages, size changes and a new manual run', async () => {
    const data = probeOverview()
    getOverview.mockImplementation(async ({ page, page_size }) => ({
      ...data, results: { ...data.results, total: 126, page, page_size, pages: Math.ceil(126 / page_size) },
    }))
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    try {
      await flushPromises()
      await wrapper.get('select[name="answer"]').setValue('wrong')
      const sort = wrapper.get('thead button[data-sort="quality_reasoning_tokens"]')
      await sort.trigger('click')
      await flushPromises()
      expect(wrapper.get('th[aria-sort="ascending"] button').attributes('data-sort')).toBe('quality_reasoning_tokens')
      await wrapper.get('[data-test="pagination-compact-picker"]').setValue('3')
      await flushPromises()
      const filters = { answer: 'wrong', sort_by: 'quality_reasoning_tokens', sort_order: 'asc' }
      expect(getOverview).toHaveBeenLastCalledWith({ ...filters, page: 3, page_size: 50 }, expect.any(AbortSignal))
      await wrapper.get('.mobile-page-sizes select').setValue('20')
      await flushPromises()
      expect(getOverview).toHaveBeenLastCalledWith({ ...filters, page: 1, page_size: 20 }, expect.any(AbortSignal))
      runQualityMonitoring.mockResolvedValueOnce(data)
      await wrapper.get('header button.btn-primary').trigger('click')
      await flushPromises()
      expect(runQualityMonitoring).toHaveBeenCalledWith({ ...filters, page: 1, page_size: 20 })
      expect(runQualityMonitoring).toHaveBeenCalledTimes(1)
    } finally {
      wrapper.unmount()
    }
  })

  it('submits search on Enter, resets query and restores the first page', async () => {
    vi.useFakeTimers()
    getOverview.mockReset().mockResolvedValue({
      ...probeOverview(),
      results: { items: [], total: 0, page: 1, page_size: 20, pages: 0 },
    })
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    try {
      await flushPromises()
      const search = wrapper.get<HTMLInputElement>('.result-table input[type="search"]')
      await search.setValue('typed')
      await search.trigger('keydown.enter')
      await flushPromises()
      expect(getOverview).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, search: 'typed' }),
        expect.any(AbortSignal),
      )
      expect(wrapper.get('tbody').text()).toContain('common.noMatchingResults')
      await wrapper.get('.result-table button[data-test="reset-query"]').trigger('click')
      await flushPromises()
      expect(getOverview).toHaveBeenLastCalledWith({ page: 1, page_size: 50 }, expect.any(AbortSignal))
      expect(wrapper.get('tbody').text()).toContain('admin.accountInspection.results.noResults')
      await vi.advanceTimersByTimeAsync(300)
      expect(getOverview).toHaveBeenCalledTimes(3)
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('distinguishes a truncated snapshot and retries a failed filter without showing stale matches', async () => {
    const snapshot = probeOverview()
    getOverview.mockResolvedValueOnce({ ...snapshot, run: { ...snapshot.run, results_truncated: true } })
      .mockRejectedValueOnce(new Error('unavailable'))
      .mockResolvedValueOnce(snapshot)
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    try {
      await flushPromises()
      expect(wrapper.text()).toContain('admin.accountQuality.storedResultsOnly')
      await wrapper.get('select[name="status"]').setValue('error')
      await flushPromises()
      expect(wrapper.get('tbody').text()).toContain('admin.accountQuality.loadFailed')
      expect(wrapper.find('tbody .result-row').exists()).toBe(false)
      await wrapper.get('tbody [role="alert"] button').trigger('click')
      await flushPromises()
      expect(getOverview).toHaveBeenLastCalledWith({ status: 'error', page: 1, page_size: 50 }, expect.any(AbortSignal))
      expect(wrapper.text()).not.toContain('admin.accountQuality.storedResultsOnly')
      expect(wrapper.find('tbody .result-row').exists()).toBe(true)
    } finally {
      wrapper.unmount()
    }
  })

  it('keeps settings drafts while result queries reload and ignores stale responses', async () => {
    vi.useFakeTimers()
    let resolveOld!: (value: unknown) => void
    const oldResponse = new Promise(resolve => { resolveOld = resolve })
    getOverview.mockReset().mockResolvedValueOnce(probeOverview()).mockReturnValueOnce(oldResponse).mockResolvedValueOnce({
      ...probeOverview(),
      results: { items: [{ account_id: 99, name: 'new-result' }], total: 1, page: 1, page_size: 20, pages: 1 },
    })
    const wrapper = mount(AccountQualityPage, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    try {
      await flushPromises()
      const prompt = wrapper.get<HTMLTextAreaElement>('[data-testid="quality-question-prompt"]')
      await prompt.setValue('draft that survives query')
      const search = wrapper.get<HTMLInputElement>('.result-table input[type="search"]')
      await search.setValue('old')
      await search.trigger('keydown.enter')
      await flushPromises()
      await search.setValue('new')
      await search.trigger('keydown.enter')
      await flushPromises()
      resolveOld({ ...probeOverview(), results: { items: [{ account_id: 1, name: 'stale-result' }], total: 1, page: 1, page_size: 20, pages: 1 } })
      await flushPromises()
      expect(wrapper.text()).toContain('new-result')
      expect(wrapper.text()).not.toContain('stale-result')
      expect(prompt.element.value).toBe('draft that survives query')
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })
})
