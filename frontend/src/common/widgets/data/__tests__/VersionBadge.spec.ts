import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import VersionBadge from '../VersionBadge.vue'

const { appStore, getRollbackVersions } = vi.hoisted(() => ({
  appStore: {
    currentVersion: '1.2.3',
    latestVersion: '',
    buildType: '',
    deploymentMode: '',
    hasUpdate: false,
    fetchVersion: vi.fn()
  },
  getRollbackVersions: vi.fn()
}))

vi.mock('@/core/stores/appStore', () => ({ useAppStore: () => appStore }))
vi.mock('@/core/networks/client', () => ({ probeGatewayHealth: vi.fn() }))
vi.mock('@/features/auth', () => ({ useAuthStore: () => ({ isAdmin: true }) }))
vi.mock('@/features/admin-settings/data/datasources/systemDatasource', () => ({ getRollbackVersions }))
vi.mock('@/common/composables/useClipboard', () => ({ useClipboard: () => ({}) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('vue-router', () => ({ useRouter: () => ({}) }))

enableAutoUnmount(afterEach)

function mountBadge(buildType: string, latestVersion = '', deploymentMode = 'standalone') {
  Object.assign(appStore, {
    buildType, latestVersion, deploymentMode,
    hasUpdate: latestVersion === '1.2.4'
  })
  return mount(VersionBadge, { props: { version: '1.2.3' }, global: { stubs: { Icon: true } } })
}

async function openBadge(buildType: string, latestVersion = '') {
  const wrapper = mountBadge(buildType, latestVersion)
  await wrapper.get('button').trigger('click')
  return wrapper
}

describe('VersionBadge deployment actions', () => {
  it.each([
    ['standalone', ''],
    ['multi_instance', ''],
    ['standalone', '1.2.4'],
    ['multi_instance', '1.2.4']
  ])('shows only plain version text for Docker (%s, cached release: %s)', (mode, latestVersion) => {
    const wrapper = mountBadge('docker', latestVersion, mode)
    expect(wrapper.text()).toBe('v1.2.3')
    expect(wrapper.find('button, a, [title], [role="button"], [role="dialog"], .absolute').exists()).toBe(false)
  })

  it.each(['source', 'release'])('allows refresh without claiming a release status for %s', async buildType => {
    const wrapper = await openBadge(buildType)
    expect(wrapper.get('button').attributes('title')).toBeUndefined()
    expect(wrapper.text()).not.toContain('version.upToDate')
    appStore.fetchVersion.mockClear()
    await wrapper.get('button[title="version.refresh"]').trigger('click')
    expect(appStore.fetchVersion).toHaveBeenCalledWith(true)
  })

  it.each([
    ['source', 'version.sourceModeHint'],
    ['release', 'version.updateNow']
  ])('keeps the %s update path for a newer release', async (buildType, action) => {
    const wrapper = await openBadge(buildType, '1.2.4')
    expect(wrapper.text()).toContain(action)
  })

  it('uses this fork in both rollback instructions for binary releases', async () => {
    getRollbackVersions.mockResolvedValueOnce({ versions: [{ version: '1.2.2' }] })
    const wrapper = await openBadge('release', '1.2.3')
    expect(wrapper.text()).toContain('version.upToDate')
    const click = (text: string) =>
      wrapper.findAll('button').find(button => button.text().includes(text))!.trigger('click')
    await click('version.rollback')
    await flushPromises()
    await click('v1.2.2')
    expect(wrapper.get('code').text()).toContain(
      'https://raw.githubusercontent.com/ling-drag0n/sub2api-no2api-lin/v1.2.2/deploy/install.sh'
    )
    await click('version.deployDocker')
    expect(wrapper.get('code').text()).toContain(
      'SUB2API_IMAGE=ghcr.io/ling-drag0n/sub2api-no2api-lin:1.2.2 docker compose up -d --no-deps sub2api'
    )
  })
})
