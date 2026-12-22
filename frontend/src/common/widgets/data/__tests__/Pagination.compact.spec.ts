import { afterEach, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import Pagination from '@/common/widgets/data/Pagination.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

enableAutoUnmount(afterEach)

const globalStubs = {
  stubs: {
    Icon: true,
    Select: {
      props: ['modelValue', 'options', 'ariaLabel'],
      emits: ['update:modelValue'],
      template: `<button data-test="compact-select" type="button" @click="$emit('update:modelValue', 50)">{{ modelValue }}</button>`
    }
  }
}

it('keeps the existing desktop pagination markup when compact is omitted', () => {
  const wrapper = mount(Pagination, {
    props: { total: 100, page: 2, pageSize: 20 },
    global: globalStubs
  })

  expect(wrapper.find('[data-test="pagination-compact"]').exists()).toBe(false)
  expect(wrapper.find('nav[aria-label="Pagination"]').exists()).toBe(true)
})

it('renders a bounded one-line compact control with range, page size and arrows', async () => {
  const wrapper = mount(Pagination, {
    props: { total: 100, page: 2, pageSize: 20, compact: true },
    global: globalStubs
  })

  expect(wrapper.get('[data-test="pagination-compact-range"]').text()).toBe('21–40 / 100')
  expect(wrapper.get('[data-test="pagination-compact-page-size"]').exists()).toBe(true)
  expect(wrapper.get('[data-test="compact-select"]').text()).toBe('20')
  expect(wrapper.findAll('[data-test="pagination-compact-prev"], [data-test="pagination-compact-next"]')).toHaveLength(2)

  await wrapper.get('[data-test="pagination-compact-prev"]').trigger('click')
  await wrapper.get('[data-test="pagination-compact-next"]').trigger('click')
  await wrapper.get('[data-test="pagination-compact-picker"]').setValue('4')
  expect(wrapper.emitted('update:page')).toEqual([[1], [3], [4]])
  await wrapper.get('[data-test="compact-select"]').trigger('click')
  expect(wrapper.emitted('update:pageSize')).toEqual([[50]])
  expect(localStorage.getItem('table-page-size')).toBe('50')
  localStorage.removeItem('table-page-size')
})

it('disables navigation at each boundary and shows the final partial range', async () => {
  const wrapper = mount(Pagination, {
    props: { total: 41, page: 1, pageSize: 20, compact: true, showPageSizeSelector: false },
    global: globalStubs
  })
  expect(wrapper.find('[data-test="compact-select"]').exists()).toBe(false)
  expect(wrapper.get('[data-test="pagination-compact-prev"]').attributes('disabled')).toBeDefined()
  await wrapper.setProps({ page: 3 })
  expect(wrapper.get('[data-test="pagination-compact-next"]').attributes('disabled')).toBeDefined()
  expect(wrapper.get('[data-test="pagination-compact-range"]').text()).toBe('41–41 / 41')
})

it('supports direct page entry with Enter without rendering every page number', async () => {
  const wrapper = mount(Pagination, {
    props: { total: 1_000_000, page: 2, pageSize: 20, compact: true },
    global: globalStubs
  })

  const jump = wrapper.get('[data-test="pagination-compact-jump"]')
  await jump.setValue('12345')
  await jump.trigger('keyup.enter')

  await jump.setValue('80000')
  await jump.trigger('keyup.enter')
  await jump.setValue('0')
  await jump.trigger('keyup.enter')
  expect(wrapper.emitted('update:page')).toEqual([[12345], [50000], [1]])
  expect(wrapper.findAll('[data-test="pagination-compact-prev"], [data-test="pagination-compact-next"]')).toHaveLength(2)
  expect(wrapper.find('[data-test="pagination-compact-picker"]').exists()).toBe(false)
})
