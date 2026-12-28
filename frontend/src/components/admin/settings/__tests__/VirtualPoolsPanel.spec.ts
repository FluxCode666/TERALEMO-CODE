import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import VirtualPoolsPanel from '../VirtualPoolsPanel.vue'

const api = vi.hoisted(() => ({ getVirtualPools: vi.fn(), saveVirtualPools: vi.fn() }))
vi.mock('@/api/admin/virtualPools', () => api)
vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, values?: Record<string, unknown>) => (values ? `${key}:${JSON.stringify(values)}` : key),
  }),
}))

const poolA = { id: 'pool-a', name: 'Pool A', enabled: true, base_url: 'http://127.0.0.1:8788' }
const poolB = { id: 'pool-b', name: 'Pool B', enabled: false }

beforeEach(() => {
  vi.clearAllMocks()
  api.getVirtualPools.mockResolvedValue([poolA, poolB])
  api.saveVirtualPools.mockImplementation(async (pools: unknown) => pools)
})

function mountPanel() {
  return mount(VirtualPoolsPanel, { global: { stubs: { ConfirmDialog: true } } })
}

describe('VirtualPoolsPanel', () => {
  it('lists registrations and shows the unconfigured empty state', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    expect(wrapper.text()).toContain('pool-a')
    expect(wrapper.text()).toContain('pool-b')
    wrapper.unmount()

    api.getVirtualPools.mockResolvedValue([])
    const empty = mountPanel()
    await flushPromises()
    expect(empty.text()).toContain('admin.settings.virtualPools.empty')
  })

  it('creates a registration through a whole-list PUT', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-testid="virtual-pool-add"]').trigger('click')
    await wrapper.get('#vp-id').setValue('pool-c')
    await wrapper.get('#vp-name').setValue('Pool C')
    await wrapper.get('#vp-base-url').setValue('http://127.0.0.1:9000')
    await wrapper.get('[data-testid="virtual-pool-form"]').trigger('submit.prevent')
    await flushPromises()
    expect(api.saveVirtualPools).toHaveBeenCalledWith([
      poolA,
      poolB,
      { id: 'pool-c', name: 'Pool C', enabled: true, base_url: 'http://127.0.0.1:9000' },
    ])
  })

  it('rejects duplicate ids and invalid base urls before calling the API', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-testid="virtual-pool-add"]').trigger('click')
    await wrapper.get('#vp-id').setValue('pool-a')
    await wrapper.get('#vp-name').setValue('Duplicate')
    await wrapper.get('[data-testid="virtual-pool-form"]').trigger('submit.prevent')
    await flushPromises()
    expect(api.saveVirtualPools).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('admin.settings.virtualPools.duplicateId')

    await wrapper.get('#vp-id').setValue('pool-c')
    await wrapper.get('#vp-base-url').setValue('not-a-url')
    await wrapper.get('[data-testid="virtual-pool-form"]').trigger('submit.prevent')
    await flushPromises()
    expect(api.saveVirtualPools).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('admin.settings.virtualPools.invalidBaseUrl')
  })

  it('toggles enabled through a whole-list PUT', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-testid="virtual-pool-toggle-pool-a"]').trigger('click')
    await flushPromises()
    expect(api.saveVirtualPools).toHaveBeenCalledWith([{ ...poolA, enabled: false }, poolB])
  })

  it('deletes only after explicit confirmation', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-testid="virtual-pool-delete-pool-a"]').trigger('click')
    const dialog = wrapper.getComponent({ name: 'ConfirmDialog' })
    expect(dialog.props('show')).toBe(true)
    expect(api.saveVirtualPools).not.toHaveBeenCalled()
    dialog.vm.$emit('confirm')
    await flushPromises()
    expect(api.saveVirtualPools).toHaveBeenCalledWith([poolB])
  })

  it('surfaces server rejection (e.g. delete protection) and keeps the list intact', async () => {
    api.saveVirtualPools.mockRejectedValue(new Error('virtual pool in use by accounts'))
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-testid="virtual-pool-toggle-pool-a"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('virtual pool in use by accounts')
    expect(wrapper.text()).toContain('pool-a')
    expect(wrapper.text()).toContain('pool-b')
  })
})