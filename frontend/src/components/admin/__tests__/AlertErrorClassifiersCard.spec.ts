import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import type { AlertErrorClassifier, AlertErrorClassifierInput } from '@/api/admin/alertErrorClassifiers'
import zhSettings from '@/i18n/locales/zh/admin/settings'
import zhCommon from '@/i18n/locales/zh/common'
import AlertErrorClassifiersCard from '../AlertErrorClassifiersCard.vue'

const { api, showError, showSuccess } = vi.hoisted(() => ({
  api: {
    listClassifiers: vi.fn(),
    createClassifier: vi.fn(),
    updateClassifier: vi.fn(),
    deleteClassifier: vi.fn(),
    reorderClassifiers: vi.fn(),
    testClassifier: vi.fn()
  },
  showError: vi.fn(),
  showSuccess: vi.fn()
}))

vi.mock('@/api/admin/alertErrorClassifiers', () => ({ alertErrorClassifiersAPI: api }))
vi.mock('@/stores', () => ({ useAppStore: () => ({ showError, showSuccess }) }))

const balanceInput: AlertErrorClassifierInput = {
  name: '余额不足',
  description: '请检查企业余额',
  severity: 'P0',
  enabled: true,
  is_intercept: true,
  match_message_pattern: 'insufficient|余额不足',
  match_err_types: ['ENTERPRISE_BALANCE_INSUFFICIENT'],
  match_status_codes: [403, 429],
  match_phases: ['upstream']
}

const balance: AlertErrorClassifier = {
  ...balanceInput,
  id: 37,
  priority: 1,
  created_at: '2026-12-01T00:00:00Z',
  updated_at: '2026-12-02T00:00:00Z'
}
const timeout: AlertErrorClassifier = {
  ...balance,
  id: 12,
  priority: 2,
  name: '超时',
  severity: 'P1',
  enabled: false,
  is_intercept: false,
  match_message_pattern: '',
  match_status_codes: [504],
  match_err_types: [],
  match_phases: []
}
const unavailable: AlertErrorClassifier = {
  ...timeout, id: 51, priority: 3, name: '服务不可用', severity: 'P2', enabled: true, match_status_codes: [503]
}

const selector = (id: string) => `[data-test="${id}"]`

async function mountCard() {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh',
    messages: { zh: { ...zhCommon, admin: zhSettings } },
    messageCompiler: message => context => String(message).replace(/\{(\w+)\}/g, (_, key) => String(context.named(key)))
  })
  const wrapper = mount(AlertErrorClassifiersCard, {
    global: {
      plugins: [i18n],
      stubs: {
        BaseDialog: {
          props: ['show', 'title'],
          template: '<div v-if="show"><slot /><slot name="footer" /></div>'
        }
      }
    }
  })
  await flushPromises()
  return {
    wrapper,
    get: (id: string) => wrapper.get(selector(id)),
    rows: () => wrapper.get(selector('classifier-list')).findAll(selector('classifier-row')),
    click: async (id: string) => {
      await wrapper.get(selector(id)).trigger('click')
      await flushPromises()
    }
  }
}

beforeEach(() => {
  vi.resetAllMocks()
  api.listClassifiers.mockResolvedValue({ classifiers: [balance, timeout, unavailable] })
  api.createClassifier.mockImplementation(async input => ({ classifier: { ...balance, ...input, id: 99 } }))
  api.updateClassifier.mockImplementation(async (id, input) => ({ classifier: { ...balance, ...input, id } }))
  api.deleteClassifier.mockResolvedValue({ success: true })
})

describe('AlertErrorClassifiersCard', () => {
  it('renders the server order, severity, only non-empty conditions and move boundaries', async () => {
    const { rows } = await mountCard()
    expect(api.listClassifiers).toHaveBeenCalledOnce()
    const items = rows()
    expect(items).toHaveLength(3)
    expect(items[0].text()).toContain('余额不足')
    expect(items[0].text()).toContain('P0')
    expect(items[0].text()).toContain('insufficient|余额不足')
    expect(items[0].text()).toContain('403、429')
    expect(items[0].text()).toContain('ENTERPRISE_BALANCE_INSUFFICIENT')
    expect(items[0].text()).toContain('upstream')
    expect(items[1].text()).toContain('超时')
    expect(items[1].text()).not.toContain('正则')
    expect(items[1].get(selector('toggle-classifier-enabled')).attributes('aria-checked')).toBe('false')
    expect(items[2].text()).toContain('服务不可用')
    expect(items[0].get(selector('btn-move-up')).attributes('disabled')).toBeDefined()
    expect(items[2].get(selector('btn-move-down')).attributes('disabled')).toBeDefined()
  })

  it('creates a rule from comma, Enter, pasted newline and uncommitted tag values', async () => {
    const { get, click, rows } = await mountCard()
    await click('btn-add-classifier')
    await get('input-classifier-name').setValue('  限流  ')
    await get('input-classifier-description').setValue('请稍后重试')
    await get('select-classifier-severity').setValue('P2')
    await click('toggle-classifier-intercept')
    await get('input-match-message').setValue('too many requests')
    await get('input-match-err-types').setValue('LIMIT, RATE_LIMIT')
    await get('input-match-err-types').trigger('keydown', { key: 'Enter' })
    await get('input-match-err-types').setValue('QUOTA')
    await get('input-match-status-codes').setValue('403, 429')
    await get('input-match-phases').setValue('gateway\nupstream')
    await click('btn-save-classifier')
    expect(api.createClassifier).toHaveBeenCalledWith({
      name: '限流', description: '请稍后重试', severity: 'P2', is_intercept: true, enabled: true,
      match_message_pattern: 'too many requests', match_err_types: ['LIMIT', 'RATE_LIMIT', 'QUOTA'],
      match_status_codes: [403, 429], match_phases: ['gateway', 'upstream']
    })
    expect(rows()[3].text()).toContain('限流')
  })

  it('prefills the editor and updates the rule in place without server-managed fields', async () => {
    const { get, click, rows } = await mountCard()
    await click('btn-edit-classifier')
    expect((get('input-classifier-name').element as HTMLInputElement).value).toBe(balance.name)
    expect((get('input-classifier-description').element as HTMLTextAreaElement).value).toBe(balance.description)
    expect((get('select-classifier-severity').element as HTMLSelectElement).value).toBe('P0')
    expect(get('toggle-classifier-intercept').attributes('aria-checked')).toBe('true')
    expect((get('input-match-message').element as HTMLTextAreaElement).value).toBe(balance.match_message_pattern)
    expect(get('classifier-editor').text()).toContain('upstream')
    await get('input-classifier-name').setValue('余额告警')
    await click('toggle-editor-enabled')
    await click('btn-save-classifier')
    expect(api.updateClassifier).toHaveBeenCalledWith(37, { ...balanceInput, name: '余额告警', enabled: false })
    expect(rows()[0].text()).toContain('余额告警')
  })

  it('discards tag changes on cancel and resets the next editor', async () => {
    const { get, click, rows } = await mountCard()
    await click('btn-edit-classifier')
    await get('classifier-editor').get(selector('btn-remove-tag')).trigger('click')
    await get('input-match-phases').setValue('other')
    await click('btn-cancel-classifier')
    expect(rows()[0].text()).toContain('ENTERPRISE_BALANCE_INSUFFICIENT')
    await click('btn-add-classifier')
    expect((get('input-match-phases').element as HTMLTextAreaElement).value).toBe('')
    expect(api.updateClassifier).not.toHaveBeenCalled()
  })

  it('requires confirmation before deleting a rule', async () => {
    const { wrapper, click, rows } = await mountCard()
    await click('btn-delete-classifier')
    expect(api.deleteClassifier).not.toHaveBeenCalled()
    const confirm = wrapper.getComponent({ name: 'ConfirmDialog' })
    expect(confirm.props('show')).toBe(true)
    expect(confirm.props('message')).toContain(balance.name)
    confirm.vm.$emit('confirm')
    await flushPromises()
    expect(api.deleteClassifier).toHaveBeenCalledWith(37)
    expect(rows()).toHaveLength(2)
    expect(rows()[0].text()).toContain(timeout.name)
  })

  it('sends all IDs for moves in both directions and displays the response', async () => {
    const { rows } = await mountCard()
    api.reorderClassifiers.mockResolvedValueOnce({ classifiers: [timeout, { ...balance, name: '更新后的名称' }, unavailable] })
    await rows()[1].get(selector('btn-move-up')).trigger('click')
    await flushPromises()
    expect(api.reorderClassifiers).toHaveBeenCalledWith([12, 37, 51])
    expect(rows()[1].text()).toContain('更新后的名称')
    api.reorderClassifiers.mockResolvedValueOnce({ classifiers: [timeout, unavailable, balance] })
    await rows()[1].get(selector('btn-move-down')).trigger('click')
    await flushPromises()
    expect(api.reorderClassifiers).toHaveBeenLastCalledWith([12, 51, 37])
    expect(rows()[2].text()).toContain(balance.name)
  })

  it('toggles a saved rule with a complete PUT payload and preserves state on failure', async () => {
    const { click, get } = await mountCard()
    api.updateClassifier.mockRejectedValueOnce({ status: 400, message: '无法停用' })
    await click('toggle-classifier-enabled')
    expect(showError).toHaveBeenCalledWith('无法停用')
    expect(get('toggle-classifier-enabled').attributes('aria-checked')).toBe('true')
    await click('toggle-classifier-enabled')
    expect(api.updateClassifier).toHaveBeenCalledWith(37, { ...balanceInput, enabled: false })
    expect(get('toggle-classifier-enabled').attributes('aria-checked')).toBe('false')
  })

  it('tests a sample against saved rules and renders both match and no-match results', async () => {
    const { click, get } = await mountCard()
    api.testClassifier.mockResolvedValueOnce({ matched: true, classifier: balance, checked: 1 })
    await get('input-test-err-type').setValue('BALANCE')
    await get('input-test-message').setValue('insufficient balance')
    await get('input-test-status-code').setValue('403')
    await get('input-test-phase').setValue('upstream')
    await click('btn-test-classifier')
    expect(api.testClassifier).toHaveBeenCalledWith({
      err_type: 'BALANCE', message: 'insufficient balance', status_code: 403, phase: 'upstream'
    })
    expect(get('test-result').text()).toContain(balance.name)
    expect(get('test-result').text()).toContain('P0')
    expect(get('test-result').text()).toContain(balance.description)
    expect(get('test-result').text()).toContain('共检查 1 条规则')
    api.testClassifier.mockResolvedValueOnce({ matched: false, classifier: null, checked: 2 })
    await get('input-test-status-code').setValue('502')
    await click('btn-test-classifier')
    expect(get('test-result').text()).toBe('未命中任何规则（共检查 2 条规则）')
  })

  it('keeps the test panel available with no rules and accepts a partial sample', async () => {
    api.listClassifiers.mockResolvedValueOnce({ classifiers: [] })
    api.testClassifier.mockResolvedValueOnce({ matched: false, classifier: null, checked: 0 })
    const { get, click } = await mountCard()
    await get('input-test-message').setValue('hello')
    await click('btn-test-classifier')
    expect(api.testClassifier).toHaveBeenCalledWith({ err_type: '', message: 'hello', status_code: 0, phase: '' })
    expect(get('test-result').text()).toContain('共检查 0 条规则')
  })

  it('handles Enter in the test panel locally and rejects invalid sample codes', async () => {
    const { get, wrapper } = await mountCard()
    const status = get('input-test-status-code')
    await status.setValue('600')
    const enter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
    status.element.dispatchEvent(enter)
    await flushPromises()
    expect(enter.defaultPrevented).toBe(true)
    expect(api.testClassifier).not.toHaveBeenCalled()
    expect(wrapper.get('[role="alert"]').text()).toContain('100–599')
    api.testClassifier.mockResolvedValueOnce({ matched: false, classifier: null, checked: 2 })
    await status.setValue('599')
    await status.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(api.testClassifier).toHaveBeenCalledWith({ err_type: '', message: '', status_code: 599, phase: '' })
    await status.setValue('100')
    expect(wrapper.find(selector('test-result')).exists()).toBe(false)
  })

  it.each([
    ['  ', '403'], ['有效名称', '  ,  '], ['有效名称', '99'], ['有效名称', '600'],
    ['有效名称', '403,429.5'], ['有效名称', '1e2'], ['有效名称', 'invalid']
  ])('rejects invalid name or conditions: %j / %j', async (name, codes) => {
    const { click, get } = await mountCard()
    await click('btn-add-classifier')
    await get('input-classifier-name').setValue(name)
    await get('input-match-status-codes').setValue(codes)
    await click('btn-save-classifier')
    expect(get('form-error').text()).not.toBe('')
    expect(api.createClassifier).not.toHaveBeenCalled()
    expect(api.updateClassifier).not.toHaveBeenCalled()
  })

  it('keeps the form open and shows the server validation message for a bad RE2 pattern', async () => {
    api.createClassifier.mockRejectedValueOnce({ status: 400, message: 'invalid RE2 pattern' })
    const { click, get } = await mountCard()
    await click('btn-add-classifier')
    await get('input-classifier-name').setValue('测试')
    await get('input-match-message').setValue('(?=balance)')
    await click('btn-save-classifier')
    expect(api.createClassifier).toHaveBeenCalledOnce()
    expect(get('form-error').text()).toBe('invalid RE2 pattern')
    expect((get('input-match-message').element as HTMLTextAreaElement).value).toBe('(?=balance)')
  })
})
