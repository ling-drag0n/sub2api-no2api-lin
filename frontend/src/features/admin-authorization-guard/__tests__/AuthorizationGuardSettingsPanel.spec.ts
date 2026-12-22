import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import AuthorizationGuardSettingsPanel from '../presentation/widgets/AuthorizationGuardSettingsPanel.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key }),
}))

describe('AuthorizationGuardSettingsPanel', () => {
  it('saves a complete POST endpoint without the removed protocol and capability controls', async () => {
    const wrapper = mount(AuthorizationGuardSettingsPanel, {
      props: {
        saving: false,
        settings: {
          version: 2, enabled: true, endpoint_url: 'https://auth.example.test/api/v1/relogin',
          allow_private: false, auto_recover: true, inspection_enabled: false,
          interval_minutes: 30, concurrency: 2, max_attempts: 3,
          has_key: true, encryption_ready: true,
        },
      },
    })

    expect(wrapper.findAll('button')).toHaveLength(1)
    await wrapper.get('#authorization-guard-endpoint-url')
      .setValue('https://other.example.test/api/v1/relogin')
    await wrapper.get('#authorization-guard-service-key').setValue('fixture-key')
    await wrapper.get('button').trigger('click')

    const input = wrapper.emitted('save')![0][0]
    expect(input).toMatchObject({
      endpoint_url: 'https://other.example.test/api/v1/relogin', key: 'fixture-key',
    })
    expect(input).not.toHaveProperty('protocol')
    expect(input).not.toHaveProperty('base_url')
    wrapper.unmount()
  })
})
