import { afterEach, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import Pagination from '@/common/widgets/data/Pagination.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)

it('offers page sizes on mobile only when requested and uses the desktop option rules', async () => {
  const wrapper = mount(Pagination, {
    props: { total: 400, page: 1, pageSize: 25, pageSizeOptions: [25, 100, 200, 100] },
    global: { stubs: { Icon: true, Select: true } }
  })
  expect(wrapper.find('select').exists()).toBe(false)
  await wrapper.setProps({ showMobilePageSize: true })
  const selector = wrapper.get('select')
  expect(selector.findAll('option').map(option => option.text())).toEqual(['25', '100', '200'])
  await selector.setValue('200')
  expect(wrapper.emitted('update:pageSize')).toEqual([[200]])
  await wrapper.setProps({ showPageSizeSelector: false })
  expect(wrapper.find('select').exists()).toBe(false)
  localStorage.removeItem('table-page-size')
})

it('accepts a numeric value from the number input model', async () => {
  const wrapper = mount(Pagination, {
    props: { total: 200, page: 1, pageSize: 20, showJump: true, showPageSizeSelector: false },
    global: { stubs: { Icon: true, Select: true } }
  })
  const input = wrapper.get('input[type="number"]')
  await input.setValue('3')
  await wrapper.get('.btn').trigger('click')
  expect(wrapper.emitted('update:page')).toEqual([[3]])
})
