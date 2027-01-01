import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UserErrorRequestsTable from '../UserErrorRequestsTable.vue'
import type { UserErrorRequest } from '@/types'

const { copyToClipboard } = vi.hoisted(() => ({ copyToClipboard: vi.fn() }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard }) }))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key }),
}))

const row = (overrides: Partial<UserErrorRequest> = {}): UserErrorRequest => ({
  id: 7,
  created_at: '2027-01-01T00:00:00Z',
  model: 'gpt-5.4',
  inbound_endpoint: '/v1/responses',
  status_code: 502,
  category: 'upstream',
  platform: 'openai',
  message: 'upstream error',
  key_name: 'demo-key',
  key_deleted: false,
  ...overrides,
})

const DataTableStub = {
  props: ['columns', 'data'],
  emits: ['rowClick'],
  template: `<div>
    <span v-for="column in columns" :key="column.key" class="head">{{ column.key }}</span>
    <div v-for="item in data" :key="item.id" class="row" @click="$emit('rowClick', item)">
      <slot name="cell-request_id" :row="item" />
    </div>
  </div>`,
}

function mountTable(rows: UserErrorRequest[]) {
  return mount(UserErrorRequestsTable, {
    props: { rows, total: rows.length, loading: false, page: 1, pageSize: 20 },
    global: {
      stubs: {
        DataTable: DataTableStub,
        Pagination: true,
        IpGeoBatchToolbar: true,
        IpGeoCell: true,
        EmptyState: true,
        Icon: true,
        UserErrorDetailModal: { props: ['show', 'errorId'], template: '<div class="detail">{{ show }}</div>' },
      },
    },
  })
}

describe('UserErrorRequestsTable request ID', () => {
  beforeEach(() => copyToClipboard.mockReset())

  it('copies the request ID without opening the row detail', async () => {
    const requestId = '3f039b2b-1836-4cc3-b2b6-3989bbc37a28'
    const wrapper = mountTable([row({ request_id: requestId })])

    expect(wrapper.findAll('.head').map((head) => head.text())).toContain('request_id')
    expect(wrapper.find('.row').text()).toContain(requestId)
    await wrapper.find('[data-testid="copy-error-request-id"]').trigger('click')
    expect(copyToClipboard).toHaveBeenCalledWith(requestId, 'admin.usage.requestIdCopied')
    expect(wrapper.find('.detail').text()).toBe('false')
  })

  it('falls back to a dash for records without a request ID', () => {
    const wrapper = mountTable([row()])
    expect(wrapper.find('.row').text()).toBe('-')
    expect(wrapper.find('[data-testid="copy-error-request-id"]').exists()).toBe(false)
  })
})
