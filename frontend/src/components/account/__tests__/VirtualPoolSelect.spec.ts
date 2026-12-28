import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import VirtualPoolSelect from '../VirtualPoolSelect.vue'

const api = vi.hoisted(() => ({ getVirtualPools: vi.fn() }))
vi.mock('@/api/admin/virtualPools', () => api)
vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, values?: Record<string, unknown>) => (values ? `${key}:${JSON.stringify(values)}` : key),
  }),
}))

beforeEach(() => {
  vi.clearAllMocks()
  api.getVirtualPools.mockResolvedValue([
    { id: 'pool-a', name: 'Pool A', enabled: true },
    { id: 'pool-b', name: 'Pool B', enabled: false },
  ])
})

describe('VirtualPoolSelect', () => {
  it('offers only enabled pools plus the unbound option', async () => {
    const wrapper = mount(VirtualPoolSelect, { props: { modelValue: '' } })
    await flushPromises()
    const values = wrapper.findAll('option').map((option) => option.attributes('value'))
    expect(values).toEqual(['', 'pool-a'])
  })

  it('keeps a binding to a disabled/deleted pool visible as a legacy option', async () => {
    const wrapper = mount(VirtualPoolSelect, { props: { modelValue: 'pool-b' } })
    await flushPromises()
    const values = wrapper.findAll('option').map((option) => option.attributes('value'))
    expect(values).toEqual(['', 'pool-a', 'pool-b'])
    expect(wrapper.text()).toContain('admin.accounts.virtualPool.legacy')
  })

  it('emits the selected pool id', async () => {
    const wrapper = mount(VirtualPoolSelect, { props: { modelValue: '' } })
    await flushPromises()
    await wrapper.get('select').setValue('pool-a')
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual(['pool-a'])
  })

  it('shows a load error and still allows leaving the account unbound', async () => {
    api.getVirtualPools.mockRejectedValue(new Error('network'))
    const wrapper = mount(VirtualPoolSelect, { props: { modelValue: '' } })
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('admin.accounts.virtualPool.loadError')
    expect(wrapper.findAll('option').map((option) => option.attributes('value'))).toEqual([''])
  })
})