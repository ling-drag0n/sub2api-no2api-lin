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
vi.mock('@/features/auth', () => ({ useAuthStore: () => ({ isAdmin: true }) }))
vi.mock('@/features/admin-settings/data/datasources/systemDatasource', () => ({ getRollbackVersions }))
vi.mock('@/common/composables/useClipboard', () => ({ useClipboard: () => ({}) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('vue-router', () => ({ useRouter: () => ({}) }))

enableAutoUnmount(afterEach)

async function openBadge(buildType: string, latestVersion = '', deploymentMode = 'standalone') {
  Object.assign(appStore, {
    buildType, latestVersion, deploymentMode,
    hasUpdate: latestVersion === '1.2.4'
  })
  const wrapper = mount(VersionBadge, { global: { stubs: { Icon: true } } })
  await wrapper.get('button').trigger('click')
  return wrapper
}

describe('VersionBadge deployment actions', () => {
  it.each(['standalone', 'multi_instance'])('uses only the image channel for Docker (%s)', async mode => {
    const wrapper = await openBadge('docker', '', mode)
    expect(wrapper.get('button').attributes('title')).toBe('version.dockerManaged')
    expect(wrapper.get('a').attributes('href')).toBe(
      'https://github.com/ling-drag0n/sub2api-no2api-lin/pkgs/container/sub2api-no2api-lin'
    )
    expect(wrapper.text()).toContain('version.dockerUpdateHint')
    expect(wrapper.text()).toContain('version.dockerRollbackHint')
    expect(wrapper.text()).not.toContain('version.upToDate')
    expect(wrapper.text()).not.toContain('version.sourceModeHint')
    expect(wrapper.findAll('button')).toHaveLength(1)
  })

  it('does not claim the current version is up to date without a release', async () => {
    const wrapper = await openBadge('release')
    expect(wrapper.get('button').attributes('title')).toBe('version.releaseUnknown')
    expect(wrapper.text()).not.toContain('version.upToDate')
  })

  it.each([
    ['source', 'version.sourceModeHint'],
    ['release', 'version.updateNow']
  ])('keeps the %s update path for a newer release', async (buildType, action) => {
    const wrapper = await openBadge(buildType, '1.2.4')
    expect(wrapper.text()).toContain(action)
    expect(wrapper.text()).not.toContain('version.dockerUpdateHint')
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
