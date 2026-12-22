import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { afterEach, describe, expect, it } from 'vitest'
import en from '@/core/i18n/locales/en/admin/accounts'
import zh from '@/core/i18n/locales/zh/admin/accounts'
import AccountProbeHistory from '../presentation/widgets/AccountProbeHistory.vue'

enableAutoUnmount(afterEach)

const sample = {
  checked_at: '2026-12-19T03:04:05Z',
  question_preset: 'tibo',
  expected_answer: 'True',
  actual_answer: 'true',
  answer_outcome: 'passed',
  stage1_status: 'wrong',
  outcome: 'wrong',
}

function render(history: unknown, locale = 'zh', summary = false) {
  const i18n = createI18n({
    legacy: false, locale, messages: { zh: { admin: zh }, en: { admin: en } },
  })
  return mount(AccountProbeHistory, {
    props: { history, summary },
    global: { plugins: [i18n], stubs: { teleport: true } },
  })
}

describe('AccountProbeHistory', () => {
  it('does not infer answers from the combined verdict, old stages or malformed entries', () => {
    for (const history of [null, {}, [], [null, { outcome: 'passed', stage1_status: 'passed' }, { answer_outcome: 'future' }]]) {
      for (const summary of [false, true]) {
        const wrapper = render(history, 'zh', summary)
        expect(wrapper.find('[role="listbox"]').exists()).toBe(false)
        expect(wrapper.find('time').exists()).toBe(false)
        expect(wrapper.text()).toBe('')
      }
    }
  })

  it('labels the strip with the latest valid question while each dot keeps its own details', async () => {
    const wrapper = render([sample, { ...sample, question_preset: 'custom' }, { outcome: 'passed' }])
    expect(wrapper.text()).toBe('自定义')
    const [first, last] = wrapper.findAll('[role="option"]')
    await first.trigger('click')
    expect(wrapper.get('[role="tooltip"]').text()).toContain('Tibo')
    expect(wrapper.text()).toContain('自定义')
    await last.trigger('click')
    expect(wrapper.get('[role="tooltip"]').text()).toContain('自定义题目')
    await wrapper.setProps({ history: [{ ...sample, question_preset: 'candy' }] })
    expect(wrapper.text()).toBe('糖果题')
  })

  it('summarizes just the latest answer and its timestamp, without dots or answer contents', async () => {
    const recent = { ...sample, checked_at: '2026-12-20T02:10:00Z', question_preset: 'custom', answer_outcome: 'wrong' }
    const wrapper = render([sample, recent, { stage1_status: 'passed' }], 'zh', true)
    expect(wrapper.text()).toContain('自定义')
    expect(wrapper.text()).toContain('答错')
    expect(wrapper.text()).not.toContain('Tibo')
    expect(wrapper.text()).not.toContain('True')
    expect(wrapper.get('time').attributes('datetime')).toBe(recent.checked_at)
    expect(wrapper.get('time').text()).toMatch(/\d{2}:\d{2}/)
    expect(wrapper.find('[role="listbox"]').exists()).toBe(false)
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
    await wrapper.setProps({ history: [sample] })
    expect(wrapper.text()).toContain('答对')
    expect(wrapper.text()).toContain('Tibo')
  })

  it('renders a compact English label and drops an open tooltip when switched to summary', async () => {
    const wrapper = render([{ ...sample, question_preset: 'candy' }], 'en')
    expect(wrapper.text()).toBe('Candy')
    await wrapper.get('[role="option"]').trigger('mouseenter')
    expect(wrapper.get('[role="tooltip"]').text()).toContain('Candy question')
    await wrapper.setProps({ summary: true })
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('Correct')
  })

  it('keeps the last 24 definitive answers even when later rounds were inconclusive', () => {
    const history = [
      { ...sample, answer_outcome: 'wrong' },
      ...Array(23).fill(sample),
      { ...sample, answer_outcome: 'wrong' },
      ...Array(24).fill({ answer_outcome: 'error', error: 'HTTP 429' }),
      { answer_outcome: 'uncertain' },
    ]
    const wrapper = render(history)
    const dots = wrapper.findAll('[role="option"]')
    expect(dots).toHaveLength(24)
    expect(dots.map(dot => dot.attributes('data-outcome'))).toEqual([...Array(23).fill('passed'), 'wrong'])
    expect(dots[0].get('span').classes()).toContain('bg-emerald-500')
    expect(dots[23].get('span').classes()).toContain('bg-red-500')
    expect(wrapper.findAll('[tabindex="0"]')).toHaveLength(1)
  })

  it('keeps the previous answer, question and timestamp across failed, ambiguous and drawing-only rounds', async () => {
    const later = { checked_at: '2026-12-20T03:04:05Z', question_preset: 'custom' }
    const skipped = [
      { ...later, answer_outcome: 'error', error: 'API returned 429: private-details' },
      { ...later, answer_outcome: 'uncertain' },
      { ...later, stage2_status: 'passed', outcome: 'passed' },
    ]
    const wrapper = render([sample, ...skipped])
    expect(wrapper.findAll('[role="option"]')).toHaveLength(1)
    await wrapper.get('[role="listbox"]').trigger('focus')
    expect(wrapper.get('[role="tooltip"]').text()).toContain('Tibo')
    expect(wrapper.get('time').attributes('datetime')).toBe(sample.checked_at)
    expect(wrapper.html()).not.toMatch(/429|private-details/)
    await wrapper.setProps({ summary: true })
    expect(wrapper.text()).toContain('答对')
    expect(wrapper.get('time').attributes('datetime')).toBe(sample.checked_at)
    await wrapper.setProps({ history: skipped })
    expect(wrapper.text()).toBe('')
    expect(wrapper.find('time').exists()).toBe(false)
    await wrapper.setProps({ summary: false })
    expect(wrapper.find('[role="listbox"]').exists()).toBe(false)
  })

  it('shows each answer on hover without interpreting a question or answer as HTML', async () => {
    const wrapper = render([sample, { ...sample, question_preset: 'custom', question: '1+1?', expected_answer: '2', actual_answer: '<b>3</b>', answer_outcome: 'wrong' }])
    const [first, last] = wrapper.findAll('[role="option"]')
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
    await last.trigger('mouseenter')
    const detail = wrapper.get('[role="tooltip"]')
    expect(detail.text()).toContain('自定义题目')
    expect(detail.text()).toContain('1+1?')
    expect(detail.text()).toContain('2')
    expect(detail.text()).toContain('<b>3</b>')
    expect(detail.find('b').exists()).toBe(false)
    expect(detail.text()).toContain('答错')
    await first.trigger('mouseenter')
    const firstDetail = wrapper.get('[role="tooltip"]')
    expect(firstDetail.text()).toContain('Tibo')
    expect(firstDetail.text()).toContain('答对')
    expect(firstDetail.text()).toContain('True')
    expect(firstDetail.text()).toContain('true')
    expect(firstDetail.get('time').attributes('datetime')).toBe(sample.checked_at)
    await wrapper.get('[role="listbox"]').trigger('mouseleave')
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
  })

  it('starts at the latest on focus, navigates with arrows, and closes on Escape or refresh', async () => {
    const wrapper = render([{ ...sample, question_preset: 'candy' }, { ...sample, answer_outcome: 'wrong' }, { answer_outcome: 'error' }], 'en')
    const strip = wrapper.get('[role="listbox"]')
    await strip.trigger('focus')
    expect(wrapper.get('[role="tooltip"]').text()).toContain('Incorrect')
    await strip.trigger('keydown', { key: 'ArrowLeft' })
    expect(wrapper.get('[role="tooltip"]').text()).toContain('Candy')
    expect(strip.attributes('aria-activedescendant')).toBe(wrapper.get('[role="option"]').attributes('id'))
    await strip.trigger('keydown', { key: 'Escape' })
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
    await strip.trigger('keydown', { key: 'ArrowRight' })
    expect(wrapper.get('[role="tooltip"]').text()).toContain('Incorrect')
    await wrapper.setProps({ history: [] })
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
  })
})
