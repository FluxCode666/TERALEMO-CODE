import { flushPromises, mount } from '@vue/test-utils'
import type { VueWrapper } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type * as VueI18n from 'vue-i18n'

const { createAccountMock } = vi.hoisted(() => ({ createAccountMock: vi.fn() }))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showWarning: vi.fn() }),
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: createAccountMock,
      probeUpstreamBilling: vi.fn(),
      syncUpstreamModels: vi.fn(),
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
      importCodexSession: vi.fn(),
      createOpenAICodexPAT: vi.fn(),
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({}),
    },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) },
  },
}))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn().mockResolvedValue([]) }))
vi.mock('@/api/admin/virtualPools', () => ({ getVirtualPools: vi.fn().mockResolvedValue([]) }))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof VueI18n>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key }),
}))

import CreateAccountModal from '../CreateAccountModal.vue'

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
    </select>
  `,
})

function mountModal() {
  return mount(CreateAccountModal, {
    props: { show: true, proxies: [], groups: [] },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        OAuthAuthorizationFlow: true,
        ConfirmDialog: true,
        Select: true,
        Icon: true,
        PlatformIcon: true,
        ProxySelector: true,
        ProxyAdBanner: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        QuotaLimitCard: true,
        VirtualPoolSelect: VirtualPoolSelectStub,
      },
    },
  })
}

async function clickButtonByText(wrapper: VueWrapper, text: string) {
  const button = wrapper.findAll('button').find((candidate) => candidate.text().includes(text))
  expect(button).toBeDefined()
  await button?.trigger('click')
}

async function submitAnthropicApiKey(wrapper: VueWrapper) {
  await wrapper.get('form#create-account-form input[type="text"]').setValue('claude bound')
  await wrapper.get('form#create-account-form input[type="password"]').setValue('test-api-key')
  await wrapper.get('form#create-account-form').trigger('submit.prevent')
  await flushPromises()
}

beforeEach(() => {
  createAccountMock.mockReset().mockResolvedValue({ id: 1, platform: 'anthropic', type: 'apikey' })
})

describe('CreateAccountModal virtual pool binding', () => {
  it('writes the selected pool into extra on create', async () => {
    const wrapper = mountModal()
    await flushPromises()
    await clickButtonByText(wrapper, 'admin.accounts.claudeConsole')
    await clickButtonByText(wrapper, 'apiKey')
    await wrapper.get('[data-testid="virtual-pool-select"]').setValue('pool-a')
    await submitAnthropicApiKey(wrapper)
    const payload = createAccountMock.mock.calls.at(-1)?.[0]
    expect(payload.platform).toBe('anthropic')
    expect(payload.extra.virtual_pool_id).toBe('pool-a')
  })

  it('leaves extra without the binding key when unbound', async () => {
    const wrapper = mountModal()
    await flushPromises()
    await clickButtonByText(wrapper, 'admin.accounts.claudeConsole')
    await clickButtonByText(wrapper, 'apiKey')
    await submitAnthropicApiKey(wrapper)
    const payload = createAccountMock.mock.calls.at(-1)?.[0]
    expect(payload.extra?.virtual_pool_id).toBeUndefined()
  })

  it('does not render the binding for non-Anthropic platforms', async () => {
    const wrapper = mountModal()
    await flushPromises()
    expect(wrapper.find('[data-testid="virtual-pool-select"]').exists()).toBe(true)
    await clickButtonByText(wrapper, 'OpenAI')
    expect(wrapper.find('[data-testid="virtual-pool-select"]').exists()).toBe(false)
  })
})