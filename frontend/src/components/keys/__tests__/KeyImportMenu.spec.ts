import { afterEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import KeyImportMenu from '../KeyImportMenu.vue'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

const mountMenu = (props: { showCcs: boolean; showMagpie: boolean }) =>
  mount(KeyImportMenu, {
    props,
    attachTo: document.body,
    global: { stubs: { Icon: true } }
  })

const menu = () => document.body.querySelector('[data-test="key-import-menu"]')

describe('KeyImportMenu', () => {
  afterEach(() => {
    vi.useRealTimers()
    document.body.innerHTML = ''
  })

  it('opens on hover and lists both import targets', async () => {
    const wrapper = mountMenu({ showCcs: true, showMagpie: true })
    expect(wrapper.text()).toContain('keys.importMenu.trigger')
    expect(menu()).toBeNull()

    await wrapper.trigger('mouseenter')
    await nextTick()

    expect(menu()).not.toBeNull()
    expect(document.body.querySelector('[data-test="key-import-ccs"]')).not.toBeNull()
    expect(document.body.querySelector('[data-test="key-import-magpie"]')).not.toBeNull()
    wrapper.unmount()
  })

  it('emits the selected target and closes', async () => {
    const wrapper = mountMenu({ showCcs: true, showMagpie: true })
    await wrapper.trigger('mouseenter')
    await nextTick()

    ;(document.body.querySelector('[data-test="key-import-magpie"]') as HTMLButtonElement).click()
    await nextTick()

    expect(wrapper.emitted('select')).toEqual([['magpie']])
    expect(menu()).toBeNull()
    wrapper.unmount()
  })

  it('stays open while the pointer moves from the button into the menu', async () => {
    vi.useFakeTimers()
    const wrapper = mountMenu({ showCcs: true, showMagpie: true })
    await wrapper.trigger('mouseenter')
    await nextTick()

    await wrapper.trigger('mouseleave')
    menu()!.dispatchEvent(new MouseEvent('mouseenter'))
    vi.advanceTimersByTime(500)
    await nextTick()
    expect(menu()).not.toBeNull()

    menu()!.dispatchEvent(new MouseEvent('mouseleave'))
    vi.advanceTimersByTime(500)
    await nextTick()
    expect(menu()).toBeNull()
    wrapper.unmount()
  })

  it('opens on click for touch screens', async () => {
    const wrapper = mountMenu({ showCcs: true, showMagpie: true })
    await wrapper.get('[data-test="key-import-trigger"]').trigger('click')
    await nextTick()
    expect(menu()).not.toBeNull()
    wrapper.unmount()
  })

  it('hides the CCS option when CCS import is disabled', async () => {
    const wrapper = mountMenu({ showCcs: false, showMagpie: true })
    await wrapper.trigger('mouseenter')
    await nextTick()
    expect(document.body.querySelector('[data-test="key-import-ccs"]')).toBeNull()
    expect(document.body.querySelector('[data-test="key-import-magpie"]')).not.toBeNull()
    wrapper.unmount()
  })

  it('renders nothing without options', () => {
    const wrapper = mountMenu({ showCcs: false, showMagpie: false })
    expect(wrapper.find('[data-test="key-import-trigger"]').exists()).toBe(false)
    wrapper.unmount()
  })
})
