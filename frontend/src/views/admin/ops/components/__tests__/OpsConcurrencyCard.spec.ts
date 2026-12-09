import { describe, it, expect, beforeEach, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OpsConcurrencyCard from '../OpsConcurrencyCard.vue'

const mockGetConcurrencyStats = vi.fn()
const mockGetAccountAvailabilityStats = vi.fn()
const mockGetUserConcurrencyStats = vi.fn()

vi.mock('@/api/admin/ops', () => ({
  opsAPI: {
    getConcurrencyStats: (...args: any[]) => mockGetConcurrencyStats(...args),
    getAccountAvailabilityStats: (...args: any[]) => mockGetAccountAvailabilityStats(...args),
    getUserConcurrencyStats: (...args: any[]) => mockGetUserConcurrencyStats(...args),
  },
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

const concurrencyResponse = {
  enabled: true,
  platform: {
    openai: { platform: 'openai', current_in_use: 3, max_capacity: 10, load_percentage: 30, waiting_in_queue: 0 },
    anthropic: { platform: 'anthropic', current_in_use: 0, max_capacity: 4, load_percentage: 0, waiting_in_queue: 0 },
  },
  group: {
    '1': { group_id: 1, group_name: 'GPT 主力', platform: 'openai', current_in_use: 3, max_capacity: 10, load_percentage: 30, waiting_in_queue: 2 },
    '2': { group_id: 2, group_name: 'Claude 备用', platform: 'anthropic', current_in_use: 0, max_capacity: 4, load_percentage: 0, waiting_in_queue: 0 },
  },
  account: {},
}

const availabilityResponse = {
  enabled: true,
  platform: {
    openai: { platform: 'openai', total_accounts: 5, available_count: 4, rate_limit_count: 1, error_count: 0 },
    anthropic: { platform: 'anthropic', total_accounts: 2, available_count: 0, rate_limit_count: 0, error_count: 2 },
  },
  group: {
    '1': { group_id: 1, group_name: 'GPT 主力', platform: 'openai', total_accounts: 5, available_count: 4, rate_limit_count: 1, error_count: 0 },
    '2': { group_id: 2, group_name: 'Claude 备用', platform: 'anthropic', total_accounts: 2, available_count: 0, rate_limit_count: 0, error_count: 2 },
  },
  account: {},
}

function rowNames(wrapper: ReturnType<typeof mount>) {
  return wrapper.findAll('.font-bold.truncate, .truncate.font-bold').map((el) => el.text())
}

describe('OpsConcurrencyCard', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockGetConcurrencyStats.mockResolvedValue(concurrencyResponse)
    mockGetAccountAvailabilityStats.mockResolvedValue(availabilityResponse)
    mockGetUserConcurrencyStats.mockResolvedValue({ enabled: true, user: {} })
  })

  it('未选平台时默认按平台展示，切换分组视图后展示全部分组的在线情况', async () => {
    const wrapper = mount(OpsConcurrencyCard, { props: { refreshToken: 0 } })
    await flushPromises()

    expect(wrapper.text()).toContain('admin.ops.concurrency.byPlatform')
    expect(rowNames(wrapper)).toEqual(expect.arrayContaining(['OPENAI', 'ANTHROPIC']))

    await wrapper.get('[data-testid="ops-concurrency-group-toggle"]').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('admin.ops.concurrency.byGroup')
    // 无在线账号的分组排在最前
    expect(rowNames(wrapper)).toEqual(['Claude 备用', 'GPT 主力'])
    expect(wrapper.text()).toContain('admin.ops.concurrency.online')
    expect(wrapper.text()).toContain('0/2')
    expect(wrapper.text()).toContain('4/5')
    // 分组视图复用已加载的数据，不额外请求
    expect(mockGetConcurrencyStats).toHaveBeenCalledTimes(1)

    // 再次点击回到平台视图
    await wrapper.get('[data-testid="ops-concurrency-group-toggle"]').trigger('click')
    expect(wrapper.text()).toContain('admin.ops.concurrency.byPlatform')
  })

  it('分组视图下选定分组时只展示该分组', async () => {
    const wrapper = mount(OpsConcurrencyCard, { props: { refreshToken: 0, groupIdFilter: 1 } })
    await flushPromises()
    expect(wrapper.text()).toContain('admin.ops.concurrency.byAccount')

    await wrapper.get('[data-testid="ops-concurrency-group-toggle"]').trigger('click')
    expect(rowNames(wrapper)).toEqual(['GPT 主力'])
  })

  it('用户视图与分组视图互斥，从用户视图切到分组视图会重新加载并发数据', async () => {
    const wrapper = mount(OpsConcurrencyCard, { props: { refreshToken: 0 } })
    await flushPromises()

    await wrapper.get('[data-testid="ops-concurrency-user-toggle"]').trigger('click')
    await flushPromises()
    expect(mockGetUserConcurrencyStats).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('admin.ops.concurrency.byUser')

    await wrapper.get('[data-testid="ops-concurrency-group-toggle"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('admin.ops.concurrency.byGroup')
    expect(mockGetConcurrencyStats).toHaveBeenCalledTimes(2)
  })
})
