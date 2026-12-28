import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import VirtualPoolsPanel from '../VirtualPoolsPanel.vue'

const api = vi.hoisted(() => ({ getVirtualPools: vi.fn(), saveVirtualPools: vi.fn(), testVirtualPool: vi.fn() }))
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

  it('sends a write token only when one is entered and never prefills it', async () => {
    api.getVirtualPools.mockResolvedValue([{ ...poolA, token_source: 'pool' }])
    const wrapper = mountPanel()
    await flushPromises()
    const openEdit = () => wrapper.findAll('button').find((b) => b.text() === 'admin.settings.virtualPools.edit')!.trigger('click')
    await openEdit()
    const input = wrapper.get<HTMLInputElement>('#vp-write-token')
    expect(input.element.value).toBe('')
    expect(input.attributes('type')).toBe('password')
    expect(input.attributes('placeholder')).toBe('admin.settings.virtualPools.writeTokenKeep')
    await wrapper.get('[data-testid="virtual-pool-form"]').trigger('submit.prevent')
    await flushPromises()
    expect(api.saveVirtualPools.mock.calls[0][0][0].write_token).toBeUndefined()

    await openEdit()
    await wrapper.get('#vp-write-token').setValue(' synthetic-writer ')
    await wrapper.get('[data-testid="virtual-pool-form"]').trigger('submit.prevent')
    await flushPromises()
    expect(api.saveVirtualPools.mock.calls[1][0][0].write_token).toBe('synthetic-writer')
  })

  it('shows the connection test outcome with actionable details', async () => {
    api.testVirtualPool.mockResolvedValueOnce({
      ok: false, code: 'pool_mismatch', status_code: 404, latency_ms: 3, expected_pool_id: 'pool-x', bound_accounts: 0, available_accounts: 0, events_total: 0,
    })
    const wrapper = mountPanel()
    await flushPromises()
    const run = async () => {
      await wrapper.get('[data-testid="virtual-pool-test-pool-a"]').trigger('click')
      await flushPromises()
      return wrapper.get('[data-testid="virtual-pool-test-result-pool-a"]').text()
    }
    const mismatch = await run()
    expect(api.testVirtualPool).toHaveBeenCalledWith('pool-a')
    expect(mismatch).toContain('testResult.pool_mismatch')
    expect(mismatch).toContain('pool-x')
    expect(mismatch).toContain('testResult.noBoundAccounts')

    api.testVirtualPool.mockResolvedValueOnce({ ok: true, code: 'ok', latency_ms: 3, bound_accounts: 2, available_accounts: 1, events_total: 0 })
    const ok = await run()
    expect(ok).toContain('testResult.ok')
    expect(ok).toContain('testResult.noEvents')

    api.testVirtualPool.mockRejectedValueOnce(new Error('network down'))
    expect(await run()).toContain('network down')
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