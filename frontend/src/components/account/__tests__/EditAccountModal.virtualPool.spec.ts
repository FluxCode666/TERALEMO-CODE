import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type * as VueI18n from 'vue-i18n'
import type { Account } from '@/types'

const { updateAccountMock, checkMixedChannelRiskMock } = vi.hoisted(() => ({
  updateAccountMock: vi.fn(),
  checkMixedChannelRiskMock: vi.fn(),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() }),
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: { update: updateAccountMock, checkMixedChannelRisk: checkMixedChannelRiskMock },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({}),
    },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) },
  },
}))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn() }))
vi.mock('@/api/admin/virtualPools', () => ({ getVirtualPools: vi.fn().mockResolvedValue([]) }))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof VueI18n>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key }),
}))

import EditAccountModal from '../EditAccountModal.vue'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>',
})

const VirtualPoolSelectStub = defineComponent({
  name: 'VirtualPoolSelect',
  props: { modelValue: { type: String, default: '' } },
  emits: ['update:modelValue'],
  template: `
    <select data-testid="virtual-pool-select" :value="modelValue" @change="$emit('update:modelValue', $event.target.value)">
      <option value="">unbound</option>
      <option value="pool-a">pool-a</option>
      <option value="pool-b">pool-b</option>
    </select>
  `,
})

// Test fixture: omits server-managed fields the modal never reads.
function buildAccount(overrides: Record<string, unknown> = {}): Account {
  return {
    id: 1,
    name: 'Claude account',
    notes: '',
    platform: 'anthropic',
    type: 'apikey',
    credentials: { api_key: 'key', base_url: 'https://api.anthropic.com' },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false,
    ...overrides,
  } as unknown as Account
}

function mountModal(account: Account = buildAccount()) {
  return mount(EditAccountModal, {
    props: { show: true, account, proxies: [], groups: [] },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        Select: true,
        Icon: true,
        ProxySelector: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        VirtualPoolSelect: VirtualPoolSelectStub,
      },
    },
  })
}

beforeEach(() => {
  updateAccountMock.mockReset().mockImplementation(async (_id: number, payload: unknown) => payload)
  checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
})

describe('EditAccountModal virtual pool binding', () => {
  it('echoes the stored binding and preserves it on save', async () => {
    const account = buildAccount({ extra: { virtual_pool_id: 'pool-a', anthropic_passthrough: true } })
    const wrapper = mountModal(account)
    await flushPromises()
    expect((wrapper.get('[data-testid="virtual-pool-select"]').element as HTMLSelectElement).value).toBe('pool-a')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    const payload = updateAccountMock.mock.calls.at(-1)?.[1]
    expect(payload.extra.virtual_pool_id).toBe('pool-a')
    expect(payload.extra.anthropic_passthrough).toBe(true)
  })

  it('removes the binding key when unbound is selected', async () => {
    const account = buildAccount({ extra: { virtual_pool_id: 'pool-a' } })
    const wrapper = mountModal(account)
    await flushPromises()
    await wrapper.get('[data-testid="virtual-pool-select"]').setValue('')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    const payload = updateAccountMock.mock.calls.at(-1)?.[1]
    expect(payload.extra).toBeDefined()
    expect('virtual_pool_id' in payload.extra).toBe(false)
  })

  it('switches the binding to another pool', async () => {
    const account = buildAccount({ extra: { virtual_pool_id: 'pool-a' } })
    const wrapper = mountModal(account)
    await flushPromises()
    await wrapper.get('[data-testid="virtual-pool-select"]').setValue('pool-b')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(updateAccountMock.mock.calls.at(-1)?.[1].extra.virtual_pool_id).toBe('pool-b')
  })

  it('does not render the binding for non-Anthropic platforms', async () => {
    const wrapper = mountModal(buildAccount({ platform: 'openai', type: 'apikey', credentials: { api_key: 'k' } }))
    await flushPromises()
    expect(wrapper.find('[data-testid="virtual-pool-select"]').exists()).toBe(false)
  })
})