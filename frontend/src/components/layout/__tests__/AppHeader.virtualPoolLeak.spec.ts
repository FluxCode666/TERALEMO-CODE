import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import type * as VueI18n from 'vue-i18n'

// User-side desensitization guard: even if a backend regression leaks virtual
// pool fields into the public settings payload, user-facing chrome must not
// render pool names/ids or simulation wording.
const leakedPublicSettings = {
  site_subtitle: 'Subscription platform',
  custom_menu_items: [],
  virtual_pool_registrations: [{ id: 'web-claude', name: '虚拟号池验收', enabled: true }],
  virtual_pool_enabled: true,
  simulation_quota_hint: '模拟额度',
  virtual_consumption_label: '虚拟消耗',
}

vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof VueI18n>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('vue-router', () => ({
  useRouter: () => ({ push: vi.fn() }),
  useRoute: () => ({ name: 'Dashboard', meta: {}, params: {} }),
}))
vi.mock('@/stores', () => ({
  useAuthStore: () => ({ user: null, isAdmin: false, isSimpleMode: false }),
  useAppStore: () => ({
    contactInfo: '',
    docUrl: '',
    cachedPublicSettings: leakedPublicSettings,
    toggleMobileSidebar: vi.fn(),
  }),
  useOnboardingStore: () => ({ replay: vi.fn() }),
}))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))
vi.mock('@/utils/featureFlags', () => ({
  FeatureFlags: { subscription: 'subscription', modelPlaza: 'modelPlaza' },
  isFeatureFlagEnabled: () => false,
  resolveFeatureFlag: () => false,
}))

import AppHeader from '../AppHeader.vue'

describe('user-facing chrome never renders virtual pool fields', () => {
  it('ignores leaked virtual pool keys in public settings', () => {
    const wrapper = mount(AppHeader, {
      global: { stubs: { LocaleSwitcher: true, SubscriptionProgressMini: true, AnnouncementBell: true, Icon: true, RouterLink: true } },
    })
    const text = wrapper.text()
    expect(text).not.toContain('虚拟号池')
    expect(text).not.toContain('模拟额度')
    expect(text).not.toContain('web-claude')
    expect(text).not.toContain('virtual_pool')
  })
})