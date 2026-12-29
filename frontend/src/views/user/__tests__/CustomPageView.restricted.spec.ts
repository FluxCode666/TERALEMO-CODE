import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import CustomPageView from '../CustomPageView.vue'

const mocks = vi.hoisted(() => ({ auth: {} as Record<string, any> }))

vi.mock('vue-router', () => ({ useRoute: () => ({ params: { id: 'vip' } }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } }) }))
vi.mock('@/stores', () => ({ useAppStore: () => ({ publicSettingsLoaded: true, cachedPublicSettings: { custom_menu_items: [] } }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => mocks.auth }))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<div><slot /></div>' } }))
vi.mock('@/api/client', () => ({ buildApiUrl: (path: string) => `/api/v1${path}` }))

describe('受限自定义页面', () => {
  let resolveRefresh: (items: unknown[]) => void

  beforeEach(() => {
    mocks.auth = reactive({ isAdmin: false, user: { id: 7 }, token: 't', restrictedMenuItems: [] as unknown[] })
    mocks.auth.refreshUser = vi.fn(() => new Promise<void>((resolve) => {
      resolveRefresh = (items) => { mocks.auth.restrictedMenuItems = items; resolve() }
    }))
  })

  it('直接打开时先等权限数据，不闪“页面不存在”', async () => {
    const wrapper = mount(CustomPageView, { global: { stubs: { Icon: true } } })
    await flushPromises()
    expect(wrapper.text()).not.toContain('customPage.notFoundTitle')

    resolveRefresh([{ id: 'vip', url: 'https://example.com/vip', visibility: 'selected_users' }])
    await flushPromises()
    expect(wrapper.get('iframe').attributes('src')).toContain('https://example.com/vip')

    // 权限被收回后页面立即失效
    mocks.auth.restrictedMenuItems = []
    await flushPromises()
    expect(wrapper.find('iframe').exists()).toBe(false)
    expect(wrapper.text()).toContain('customPage.notFoundTitle')
    wrapper.unmount()
  })

  it('未被指定的用户看到“页面不存在”', async () => {
    const wrapper = mount(CustomPageView, { global: { stubs: { Icon: true } } })
    await flushPromises()
    resolveRefresh([])
    await flushPromises()
    expect(wrapper.text()).toContain('customPage.notFoundTitle')
    wrapper.unmount()
  })
})
