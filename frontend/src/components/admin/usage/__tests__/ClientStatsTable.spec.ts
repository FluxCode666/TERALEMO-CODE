import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import ClientStatsTable from '../ClientStatsTable.vue'

const getClientStats = vi.fn()

vi.mock('@/api/admin/usage', () => ({
  adminUsageAPI: {
    getClientStats: (...args: any[]) => getClientStats(...args),
  },
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

const SelectStub = {
  props: ['modelValue', 'options'],
  emits: ['update:modelValue', 'change'],
  template: '<div data-test="select" :data-value="modelValue"></div>',
}

const baseItem = {
  user_agent: 'claude-cli/2.1.7',
  fingerprint: { sdk_lang: 'js', x_app: 'cli', device_id: 'dev-1234567890' },
  device_id: '',
  requests: 10,
  users: 2,
  api_keys: 3,
  input_tokens: 100,
  output_tokens: 50,
  cache_tokens: 25,
  total_tokens: 175,
  cost: 1,
  actual_cost: 0.5,
  account_cost: 0.4,
  last_seen: '2026-12-01T10:00:00Z',
}

const mountTable = (props: Record<string, unknown> = {}) => mount(ClientStatsTable, {
  props: {
    startDate: '2026-12-01',
    endDate: '2026-12-02',
    filters: { user_id: 7, platform: 'anthropic' },
    ...props,
  },
  global: { stubs: { Select: SelectStub, LoadingSpinner: true } },
})

describe('ClientStatsTable', () => {
  beforeEach(() => {
    getClientStats.mockReset().mockResolvedValue({ items: [baseItem], group_by: 'ua' })
  })

  it('requests UA grouping by default with shared filters and date range', async () => {
    const wrapper = mountTable()
    await flushPromises()

    expect(getClientStats).toHaveBeenCalledWith(expect.objectContaining({
      start_date: '2026-12-01',
      end_date: '2026-12-02',
      user_id: 7,
      platform: 'anthropic',
      group_by: 'ua',
      sort_by: 'requests',
      limit: 50,
    }))
    expect(wrapper.text()).toContain('claude-cli/2.1.7')
    expect(wrapper.text()).toContain('$0.5000')
  })

  it('switches grouping to fingerprint and shows the fingerprint summary', async () => {
    const wrapper = mountTable()
    await flushPromises()

    const selects = wrapper.findAllComponents(SelectStub)
    // 第一个下拉是分组维度
    selects[0].vm.$emit('update:modelValue', 'fingerprint')
    selects[0].vm.$emit('change')
    await flushPromises()

    expect(getClientStats).toHaveBeenLastCalledWith(expect.objectContaining({ group_by: 'fingerprint' }))
    expect(wrapper.text()).toContain('cli')
  })

  it('has a header for every body column', async () => {
    const wrapper = mountTable()
    await flushPromises()
    expect(wrapper.findAll('thead th')).toHaveLength(wrapper.findAll('tbody tr')[0].findAll('td').length)
  })
})
