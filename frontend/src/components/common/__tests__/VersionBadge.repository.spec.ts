import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import VersionBadge from '../VersionBadge.vue'

const { fetchVersion, getRollbackVersions } = vi.hoisted(() => ({
  fetchVersion: vi.fn(),
  getRollbackVersions: vi.fn().mockResolvedValue({
    versions: [{ version: '0.2.30', published_at: '2026-12-17T14:58:19Z' }]
  })
}))

vi.mock('@/api/admin/system', () => ({
  getRollbackVersions,
  performUpdate: vi.fn(),
  restartService: vi.fn(),
  rollback: vi.fn()
}))
vi.mock('@/stores', () => ({
  useAuthStore: () => ({ isAdmin: true }),
  useAppStore: () => ({
    currentVersion: '0.2.32',
    latestVersion: '0.2.32',
    hasUpdate: false,
    versionLoading: false,
    buildType: 'release',
    releaseInfo: { html_url: 'https://github.com/leavingnow/sub2api/releases/tag/v0.2.32' },
    fetchVersion,
    clearVersionCache: vi.fn()
  })
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copied: false, copyToClipboard: vi.fn() })
}))

enableAutoUnmount(afterEach)

describe('VersionBadge personal release repository', () => {
  it('keeps the personal release link and rollback commands at the current version', async () => {
    const wrapper = mount(VersionBadge)
    await wrapper.get('button').trigger('click')

    expect(wrapper.get('a').attributes('href')).toBe(
      'https://github.com/leavingnow/sub2api/releases/tag/v0.2.32'
    )
    await wrapper.get('button[title="version.refresh"]').trigger('click')
    expect(fetchVersion).toHaveBeenLastCalledWith(true)

    const rollbackButton = wrapper.findAll('button').find((button) => button.text() === 'version.rollback')
    expect(rollbackButton).toBeDefined()
    await rollbackButton!.trigger('click')
    await flushPromises()
    expect(getRollbackVersions).toHaveBeenCalledOnce()

    const versionButton = wrapper.findAll('button').find((button) => button.text().includes('v0.2.30'))
    expect(versionButton).toBeDefined()
    await versionButton!.trigger('click')
    expect(wrapper.get('code').text()).toBe(
      'curl -fsSL https://raw.githubusercontent.com/leavingnow/sub2api/v0.2.32/deploy/install.sh | sudo bash -s -- rollback v0.2.30'
    )

    const dockerButton = wrapper.findAll('button').find((button) => button.text() === 'version.deployDocker')
    expect(dockerButton).toBeDefined()
    await dockerButton!.trigger('click')
    expect(wrapper.get('code').text()).toContain('image: ghcr.io/leavingnow/sub2api:0.2.30')
  })
})
