import { afterAll, afterEach, beforeAll, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import en from '@/core/i18n/locales/en/dashboard'
import enCommon from '@/core/i18n/locales/en/common'
import zh from '@/core/i18n/locales/zh/dashboard'
import zhCommon from '@/core/i18n/locales/zh/common'
import { bodyScrollLocked } from '@/core/utils/bodyScrollLock'
import { formatDateTime } from '@/core/utils/format'
import type { AdminUsageLog } from '@/types'
import type { CacheDiagnostic } from '../data/dtos/cacheDiagnostic'
import UsageTable from '../presentation/widgets/UsageTable.vue'
import UsageDetailDialog from '../presentation/widgets/UsageDetailDialog.vue'

enableAutoUnmount(afterEach)

// jsdom 对原生 dialog 只实现了 open 属性。
beforeAll(() => {
  HTMLDialogElement.prototype.showModal = function () { this.open = true }
  HTMLDialogElement.prototype.close = function () {
    if (!this.open) return
    this.open = false
    this.dispatchEvent(new Event('close'))
  }
})
afterAll(() => {
  Reflect.deleteProperty(HTMLDialogElement.prototype, 'showModal')
  Reflect.deleteProperty(HTMLDialogElement.prototype, 'close')
})

const trigger = '[data-testid="cache-diagnostic-trigger"]'
const diagnostic = {
  state: 'hit', route: 'native_responses', transport: 'http_ws',
  completed_at: '2027-01-01T15:34:07Z',
  previous: {
    completed_at: '2027-01-01T15:33:25Z', account_id: 3, total_input: 100352, cache_read: 96256,
    state: 'hit', model: 'prior-model', transport: 'http_http',
  },
  changed: ['account', 'session', 'model', 'transport'], unchanged: ['prefix', 'tools', 'key'],
} satisfies CacheDiagnostic

function usage(id: number, observation?: CacheDiagnostic) {
  return {
    id, request_id: 'request-' + id, account_id: 8, created_at: '2027-01-01T15:40:07Z',
    session_id: 'sensitive-session', model: 'requested', upstream_model: 'sent-model',
    input_tokens: 89000, cache_creation_tokens: 600, output_tokens: 382,
    cache_read_tokens: !observation || observation.state === 'hit' ? 12800 : 0,
    image_count: 0, cache_diagnostic: observation,
    input_cost: 0, output_cost: 0, cache_creation_cost: 0, cache_read_cost: 0,
    total_cost: 0, actual_cost: 0, rate_multiplier: 1, billing_mode: 'token',
  } as AdminUsageLog
}

function table(data: AdminUsageLog[], audience: 'admin' | 'user' = 'admin', locale = 'zh') {
  const i18n = createI18n({
    legacy: false, locale,
    messages: { en: { ...enCommon, ...en }, zh: { ...zhCommon, ...zh } },
  })
  return mount(UsageTable, {
    props: { data, audience, columns: [{ key: 'tokens', label: 'Token' }] },
    global: { plugins: [i18n, createPinia()], stubs: { Teleport: true } },
  })
}

describe('usage cache diagnostics', () => {
  it.each([
    ['admin', 'absent', '未返回'],
    ['admin', 'zero', '0'],
    ['admin', 'hit', '12,800'],
    ['admin', undefined, '12,800'],
    ['user', 'absent', '0'],
  ] as const)('shows the correct read count in %s details for %s', (audience, state, value) => {
    const i18n = createI18n({ legacy: false, locale: 'zh', messages: { zh: { ...zhCommon, ...zh } } })
    const wrapper = mount(UsageDetailDialog, {
      props: { show: true, audience, usage: usage(1, state ? { ...diagnostic, state } : undefined) },
      global: { plugins: [i18n, createPinia()], stubs: { BaseDialog: { template: '<div><slot /></div>' }, Icon: true } },
    })
    const field = wrapper.findAll('dl > div').find(item => item.find('dt').text() === '缓存读取 Token')
    expect(field?.get('dd').text()).toBe(value)
  })

  it.each([
    ['admin', 'absent', '未返回'],
    ['admin', 'zero', '0'],
    ['admin', 'hit', '12,800'],
    ['user', 'absent', undefined],
  ] as const)('shows the correct read count in the %s Token tooltip for %s', async (audience, state, value) => {
    const wrapper = table([usage(1, { ...diagnostic, state })], audience)
    await wrapper.get('.group.relative:has(> .cursor-help)').trigger('mouseenter')
    expect(wrapper.text()).toContain('Token 明细')
    const label = wrapper.findAll('span').find(item => item.text() === '缓存读取 Token')
    expect(label?.element.nextElementSibling?.textContent).toBe(value)
  })

  it('does not infer a change in misses when the current turn has no input', async () => {
    const row = usage(1, { ...diagnostic, state: 'zero' })
    row.input_tokens = row.cache_creation_tokens = 0
    const wrapper = table([row])
    await wrapper.get(trigger).trigger('click')
    expect(wrapper.get('dialog').text()).not.toContain(zh.usage.cacheDiagnostic.misses)
  })

  it.each(['absent', 'zero'] as const)('excludes unavailable previous reads or input from change calculations (%s)', async state => {
    const previous = { ...diagnostic.previous, state, cache_read: 0, total_input: state === 'zero' ? 0 : 100352 }
    const wrapper = table([usage(1, { ...diagnostic, previous })])
    await wrapper.get(trigger).trigger('click')
    const text = wrapper.get('dialog').text()
    expect(text).not.toContain(zh.usage.cacheDiagnostic.misses)
    expect(text).not.toContain('0.00%')
  })

  it('compares actual completion times even if asynchronous billing was delayed', async () => {
    const wrapper = table([usage(1, diagnostic), usage(2)])
    const button = wrapper.get(trigger)
    expect(button.text()).toContain('12.50%')
    await button.trigger('focusin')
    const tip = wrapper.get('[role="tooltip"]')
    expect(tip.attributes('style')).not.toContain('display: none')
    expect(tip.text()).toContain('上轮 95.92%')
    await button.trigger('click')
    const drawer = wrapper.get('dialog[open]')
    expect(bodyScrollLocked.value).toBe(true)
    const clock = { timeStyle: 'medium', hour12: false } as const
    expect(drawer.findAll('time').map(time => time.text())).toEqual([
      formatDateTime(diagnostic.completed_at),
      formatDateTime(diagnostic.previous.completed_at, clock),
      formatDateTime(diagnostic.completed_at, clock),
    ])
    for (const value of ['95.92%', '12.50%', '+85,504', '间隔 42 秒', '#3', '#8', 'prior-model', 'sent-model', 'HTTP → HTTP', 'HTTP → WS', '与上轮不同']) {
      expect(drawer.text()).toContain(value)
    }
    expect(drawer.text()).not.toContain('sensitive-session')
    expect(drawer.get('details').attributes('open')).toBeUndefined()
    await drawer.get('header button').trigger('click')
    expect(wrapper.find('dialog').exists()).toBe(false)
    expect(bodyScrollLocked.value).toBe(false)
  })

  it('keeps zero, absent and historical records distinct and navigates only the observed rows on this page', async () => {
    const wrapper = table([
      usage(4, { state: 'zero', route: 'siwc_chat' }), usage(5),
      usage(6, { ...diagnostic, state: 'absent', route: 'siwc_responses' }),
    ], 'admin', 'en')
    const buttons = wrapper.findAll(trigger)
    expect(buttons).toHaveLength(2)
    expect(buttons[0].text()).toContain('0.00%')
    expect(buttons[1].text()).toContain('Not reported')
    expect(wrapper.get('[title^="No diagnostics"]').text()).toContain('12.50%')
    await buttons[0].trigger('click')
    const dialog = wrapper.get('dialog')
    expect(dialog.get('time').text()).toBe(formatDateTime('2027-01-01T15:40:07Z'))
    expect(dialog.text()).toContain('No comparable previous turn')
    expect(dialog.text()).not.toContain('95.92%')
    const [prev, next] = dialog.findAll('footer button')
    expect(prev.attributes('disabled')).toBeDefined()
    await next.trigger('click')
    expect(dialog.text()).toContain('SIWC Responses')
    expect(dialog.text()).toContain('Not reported')
    expect(dialog.text()).not.toContain('Uncached input tokens')
    expect(next.attributes('disabled')).toBeDefined()
    await prev.trigger('click')
    expect(dialog.text()).toContain('SIWC Chat')
    await wrapper.setProps({ data: [usage(9)] })
    expect(wrapper.find('dialog').exists()).toBe(false)
    expect(bodyScrollLocked.value).toBe(false)
  })

  it('does not render admin observations for user audience, even if the server supplied them', () => {
    const wrapper = table([usage(1, diagnostic)], 'user')
    expect(wrapper.find(trigger).exists()).toBe(false)
    expect(wrapper.find('dialog').exists()).toBe(false)
    expect(wrapper.text()).toContain('12.50%')
    expect(wrapper.text()).not.toContain('95.92%')
  })

  it('shows dispatch evidence without joining anonymous turns or treating false and zero as missing', async () => {
    const wrapper = table([usage(1, {
      state: 'zero', route: 'siwc_responses', transport: 'http_ws', identified: false,
      client_key_present: false, key_source: 'derived', session_present: true, affinity_source: 'content',
      sticky_hit: 'none', account_switches: 0, dispatch_attempts: 2, connection_reused: false,
      mode: 'full', plan: 'history_prefix_changed',
    })])
    const button = wrapper.get(trigger)
    await button.trigger('focusin')
    const { cacheDiagnostic: labels, analysis } = zh.usage
    expect(wrapper.get('[role="tooltip"]').text()).toContain(labels.noConversation)
    await button.trigger('click')
    const drawer = wrapper.get('dialog')
    expect(drawer.text()).toContain(labels.noConversation)
    expect(drawer.text()).not.toContain(labels.provider)
    expect(drawer.text()).not.toContain(labels.misses)
    const rows = Object.fromEntries(drawer.findAll('dl > div').map(item => [item.get('dt').text(), item.get('dd').text()]))
    expect(rows).toMatchObject({
      [analysis.conversation]: analysis.conversations.unidentified,
      [analysis.keySource]: analysis.keySources.derived,
      [analysis.mode]: analysis.modes.full,
      [labels.affinity]: labels.sources.content, [labels.sticky]: labels.stickyHits.none,
      [labels.clientKey]: '否', [labels.sessionSent]: '是', [labels.reused]: '否',
      [labels.switches]: '0', [labels.attempts]: '2', [labels.plan]: labels.reasons.history_prefix_changed,
    })
    expect(drawer.text()).not.toContain('sensitive-session')
  })

  it.each([[0, '0 ms'], [800, '800 ms'], [-1, undefined], [801, undefined], [null, undefined]] as const)(
    'matches the analysis clock for local TTFT %s rather than the projected upstream value',
    async (local, expected) => {
      const wrapper = table([{
        ...usage(1, diagnostic), local_first_token_ms: local, local_duration_ms: 800, first_token_ms: 42,
      }])
      await wrapper.get(trigger).trigger('click')
      const fact = wrapper.get('dialog').findAll('dl > div').find(item => item.get('dt').text() === zh.usage.timingLocalFirst)
      expect(fact?.get('dd').text()).toBe(expected)
    },
  )

  it('shows a confirmed WS fallback separately from the final HTTP transport', async () => {
    const wrapper = table([usage(1, {
      state: 'zero', route: 'native_responses', transport: 'http_http', ws_fallback: 'size',
    })])
    await wrapper.get(trigger).trigger('click')
    const drawer = wrapper.get('dialog')
    expect(drawer.text()).toContain(zh.usage.cacheDiagnostic.fallback)
    expect(drawer.text()).toContain(zh.usage.cacheDiagnostic.fallbackReasons.size)
  })

  it('keeps an upstream comparison independent of local conversation pairing and token usage', async () => {
    const wrapper = table([usage(1, {
      state: 'absent', route: 'native_chat', identified: true, key_source: 'empty',
      upstream: { type: 'cache_miss', reason: 'tools_changed', comparison_reusable_tokens: 12345, cache_missed_tokens: 0 },
    })], 'admin', 'en')
    await wrapper.get(trigger).trigger('click')
    const drawer = wrapper.get('dialog')
    const labels = en.usage.cacheDiagnostic
    for (const expected of [labels.noMatch, labels.upstreamTypes.cache_miss, labels.reasons.tools_changed,
      labels.absent, en.usage.analysis.keySources.empty, '12,345']) expect(drawer.text()).toContain(expected)
    expect(drawer.text()).not.toContain('0.00%')
    expect(drawer.findAll('dd').some(item => item.text() === '0')).toBe(true)
  })

  it('compares client and outbound fields separately without exposing private input', async () => {
    const wrapper = table([usage(1, {
      ...diagnostic, identified: true,
      changed: ['tools', 'client_key', 'instructions'], unchanged: ['client_tools', 'client_instructions'],
    })])
    await wrapper.get(trigger).trigger('click')
    const drawer = wrapper.get('dialog')
    expect(drawer.get('table').text()).toContain('出站 · 工具定义')
    expect(drawer.get('table').text()).toContain('客户端 · 缓存键')
    expect(drawer.get('details').text()).toContain('客户端 · 工具定义')
    expect(drawer.text()).toContain(zh.usage.analysis.missedHint)
    expect(drawer.text()).not.toContain('sensitive-session')
  })

  it('shows actual non-sensitive dispatch values instead of a generic change marker', async () => {
    const row = usage(1, {
      ...diagnostic, mode: 'delta', key_source: 'derived',
      previous: { ...diagnostic.previous, route: 'siwc_responses', mode: 'full', key_source: 'client', service_tier: 'flex', reasoning_effort: 'low' },
      changed: ['route', 'mode', 'key_source', 'service_tier', 'reasoning_effort'],
    })
    row.service_tier = 'priority'
    row.reasoning_effort = 'medium'
    row.upstream_reasoning_effort = 'high'
    const wrapper = table([row])
    await wrapper.get(trigger).trigger('click')
    const rows = wrapper.findAll('dialog tbody tr').map(tr => tr.findAll('td').map(td => td.text()))
    const { analysis } = zh.usage
    expect(rows).toEqual([
      [analysis.route, analysis.routes.siwc_responses, analysis.routes.native_responses],
      [analysis.mode, analysis.modes.full, analysis.modes.delta],
      [analysis.keySource, analysis.keySources.client, analysis.keySources.derived],
      [zh.usage.serviceTier, 'Flex', 'Fast'],
      [zh.usage.reasoningEffort, 'Low', 'High'],
    ])
  })

  it('localizes unknown protocol values without displaying them or guessing a hit', async () => {
    const unknown = {
      state: 'future-state', route: 'future-route', transport: 'test-transport',
      key_source: 'test-key', plan: 'test-plan', upstream: { type: 'test-type', reason: 'test-reason' },
    } as unknown as CacheDiagnostic
    const wrapper = table([usage(3, unknown)], 'admin', 'en')
    await wrapper.get(trigger).trigger('click')
    const text = wrapper.get('dialog').text()
    expect(text).toContain('Unknown')
    expect(text).toContain('Not reported')
    expect(text).not.toContain('future-route')
    expect(text).not.toContain('test-transport')
    expect(text).not.toMatch(/test-(?:key|plan|type|reason)/)
  })
})
