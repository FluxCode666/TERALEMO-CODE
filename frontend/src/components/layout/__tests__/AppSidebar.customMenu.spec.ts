import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

const item = (id: string, visibility: string, sort_order: number) =>
  ({ id, label: id, icon_svg: '', url: 'https://example.com', visibility, sort_order })

const mocks = vi.hoisted(() => ({
  auth: { user: { enterprise: null }, isAdmin: false, isSimpleMode: false, restrictedMenuItems: [] as unknown[] },
  app: { sidebarCollapsed: false, mobileOpen: false, sidebarScrollTop: 0, siteName: 'Test', siteLogo: '', siteVersion: '', publicSettingsLoaded: true, cachedPublicSettings: { custom_menu_items: [] as unknown[] }, toggleSidebar: vi.fn(), setMobileOpen: vi.fn() },
  admin: { customMenuItems: [] as unknown[], fetch: vi.fn(), paymentEnabled: true, opsMonitoringEnabled: true }
}))
vi.mock('vue-i18n', async () => ({ ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'), useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('vue-router', () => ({ useRoute: () => ({ path: '/dashboard' }), useRouter: () => ({ push: vi.fn() }) }))
vi.mock('@/stores', () => ({ useAuthStore: () => mocks.auth, useAppStore: () => mocks.app, useAdminSettingsStore: () => mocks.admin, useOnboardingStore: () => ({ isCurrentStep: () => false }) }))
vi.mock('@/utils/featureFlags', () => ({ FeatureFlags: {}, makeSidebarFlag: () => () => true, resolveFeatureFlag: () => true }))
vi.mock('@/composables/useBatchImageAccess', () => ({ useBatchImageAccess: () => ({ canUseBatchImage: { value: true }, refreshBatchImageAccess: vi.fn() }) }))
vi.mock('@/stores/enterprise', () => ({ useEnterpriseStore: () => ({ tabs: [], ensureLoaded: vi.fn() }) }))

import AppSidebar from '../AppSidebar.vue'

function customLinks() {
  const wrapper = mount(AppSidebar, { global: { stubs: { VersionBadge: true, RouterLink: { props: ['to'], template: '<a :href="to"><slot /></a>' } } } })
  const links = wrapper.findAll('nav a').map((link) => link.attributes('href')).filter((href) => href?.startsWith('/custom/'))
  wrapper.unmount()
  return links
}

describe('AppSidebar 自定义菜单可见范围', () => {
  beforeEach(() => {
    mocks.auth.isAdmin = false
    mocks.auth.isSimpleMode = false
    mocks.auth.restrictedMenuItems = []
    mocks.admin.customMenuItems = []
    mocks.app.cachedPublicSettings.custom_menu_items = [item('first', 'user', 0), item('last', 'user', 2)]
  })

  it('普通用户只看到公开菜单', () => {
    expect(customLinks()).toEqual(['/custom/first', '/custom/last'])
  })

  it('被指定的用户按排序看到受限菜单', () => {
    mocks.auth.restrictedMenuItems = [item('vip', 'selected_users', 1)]
    expect(customLinks()).toEqual(['/custom/first', '/custom/vip', '/custom/last'])
  })

  it.each([false, true])('管理员能看到全部受限菜单且不重复（简易模式=%s）', (isSimpleMode) => {
    mocks.auth.isAdmin = true
    mocks.auth.isSimpleMode = isSimpleMode
    mocks.admin.customMenuItems = [
      item('first', 'user', 0), item('vip', 'selected_users', 1), item('last', 'user', 2), item('ops', 'admin', 3)
    ]
    const links = customLinks()
    expect(links.filter((href) => href === '/custom/vip')).toHaveLength(1)
    expect(links.filter((href) => href === '/custom/ops')).toHaveLength(1)
    expect(new Set(links).size).toBe(links.length)
  })
})
