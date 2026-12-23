import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import Icon from '@/common/widgets/icons/Icon.vue'
import labels from '@/core/i18n/locales/zh/admin/accounts.shared'
import AccountNameCell from '../presentation/widgets/AccountNameCell.vue'

const { showSuccess, showError } = vi.hoisted(() => ({ showSuccess: vi.fn(), showError: vi.fn() }))
vi.mock('@/core/stores/appStore', () => ({ useAppStore: () => ({ showSuccess, showError }) }))
vi.mock('@/core/i18n', () => ({ i18n: { global: { t: (key: string) => key } } }))

const writeText = vi.fn()

function mountName(props: InstanceType<typeof AccountNameCell>['$props']) {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh',
    messages: { zh: { admin: { accounts: labels }, common: { copied: '已复制' } } },
  })
  return mount(AccountNameCell, { props, global: { plugins: [i18n] } })
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.useFakeTimers()
  vi.clearAllMocks()
  writeText.mockResolvedValue(undefined)
  vi.stubGlobal('isSecureContext', true)
  vi.stubGlobal('navigator', { clipboard: { writeText } })
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('AccountNameCell', () => {
  it('copies the full raw name without opening the link or triggering the row', async () => {
    const name = '分组 A / ' + '长名称'.repeat(40)
    const wrapper = mountName({ name, homepageUrl: 'https://relay.example.test', email: 'user@example.test', parentId: 19 })
    const rowClick = vi.fn()
    const linkClick = vi.fn()
    wrapper.element.addEventListener('click', rowClick)
    wrapper.get('a').element.addEventListener('click', linkClick)

    expect(wrapper.get('a').attributes()).toMatchObject({
      href: 'https://relay.example.test', target: '_blank', rel: 'noopener noreferrer', title: name,
    })
    expect(wrapper.get('[title="user@example.test · 19"]').text()).toBe('user@example.test')
    const button = wrapper.get('button')
    expect(button.attributes()).toMatchObject({ type: 'button', 'aria-label': '复制账号名称：' + name })
    await button.trigger('click')
    await flushPromises()
    expect(writeText).toHaveBeenCalledTimes(1)
    expect(writeText).toHaveBeenCalledWith(name)
    expect(rowClick).not.toHaveBeenCalled()
    expect(linkClick).not.toHaveBeenCalled()
  })

  it('shows success on only the copied row and resets the icon', async () => {
    const first = mountName({ name: '账号一' })
    const second = mountName({ name: '账号二' })
    expect(first.find('a').exists()).toBe(false)
    await first.get('button').trigger('click')
    await flushPromises()
    expect(first.getComponent(Icon).props('name')).toBe('check')
    expect(first.get('button').attributes('title')).toBe('已复制')
    expect(second.getComponent(Icon).props('name')).toBe('copy')
    await vi.advanceTimersByTimeAsync(2000)
    expect(first.getComponent(Icon).props('name')).toBe('copy')
  })

  it('keeps the copy icon and reports a failed write', async () => {
    writeText.mockRejectedValueOnce(new Error('clipboard unavailable'))
    const wrapper = mountName({ name: '账号' })
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.getComponent(Icon).props('name')).toBe('copy')
    expect(showError).toHaveBeenCalledWith('common.copyFailed')
    expect(showSuccess).not.toHaveBeenCalled()
  })

  it.each(['', '   '])('does not offer a copy action for a blank name %j', name => {
    const wrapper = mountName({ name, homepageUrl: 'https://relay.example.test', email: 'user@example.test' })
    expect(wrapper.find('a').exists()).toBe(false)
    expect(wrapper.find('button').exists()).toBe(false)
    expect(wrapper.text()).toBe('user@example.test')
  })
})
