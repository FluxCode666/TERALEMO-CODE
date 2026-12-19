import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ProfileBalanceNotifyCard from '../ProfileBalanceNotifyCard.vue'

const { addNotifyEmail, removeNotifyEmail, toggleNotifyEmail, updateProfile, getProfile } = vi.hoisted(() => ({
  addNotifyEmail: vi.fn(),
  removeNotifyEmail: vi.fn(),
  toggleNotifyEmail: vi.fn(),
  updateProfile: vi.fn(),
  getProfile: vi.fn()
}))

vi.mock('@/api', () => ({
  userAPI: { addNotifyEmail, removeNotifyEmail, toggleNotifyEmail, updateProfile, getProfile }
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: null }) }))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() })
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

enableAutoUnmount(afterEach)

const button = (wrapper: VueWrapper, text: string) =>
  wrapper.findAll('button').find(item => item.text() === text)!

describe('ProfileBalanceNotifyCard', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    addNotifyEmail.mockResolvedValue({ balance_notify_extra_emails: [] })
    getProfile.mockResolvedValue({ balance_notify_extra_emails: [] })
  })

  it('shows the current user email as the default recipient', () => {
    const wrapper = mount(ProfileBalanceNotifyCard, {
      props: { enabled: true, threshold: null, extraEmails: [], systemDefaultThreshold: 5, webhookType: '', webhookUrl: '', userEmail: 'owner@example.com' }
    })
    expect(wrapper.text()).toContain('owner@example.com')
    expect(wrapper.text()).toContain('profile.balanceNotify.primaryEmail')
  })

  it('adds an extra email directly without sending a verification code', async () => {
    addNotifyEmail.mockResolvedValueOnce({
      balance_notify_extra_emails: [{ email: 'new@example.com', disabled: false, verified: false }]
    })
    const wrapper = mount(ProfileBalanceNotifyCard, {
      props: { enabled: true, threshold: null, extraEmails: [], systemDefaultThreshold: 5, webhookType: '', webhookUrl: '', userEmail: 'owner@example.com' }
    })
    await wrapper.get('input[type="email"]').setValue('new@example.com')
    await button(wrapper, 'common.add').trigger('click')
    await flushPromises()

    expect(addNotifyEmail).toHaveBeenCalledWith('new@example.com')
    expect(wrapper.text()).toContain('new@example.com')
    expect(wrapper.text()).not.toContain('profile.balanceNotify.verify')
  })

  it('rejects adding the current user email as a duplicate', async () => {
    const wrapper = mount(ProfileBalanceNotifyCard, {
      props: { enabled: true, threshold: null, extraEmails: [], systemDefaultThreshold: 5, webhookType: '', webhookUrl: '', userEmail: 'owner@example.com' }
    })
    await wrapper.get('input[type="email"]').setValue('OWNER@example.com')
    await button(wrapper, 'common.add').trigger('click')
    await flushPromises()

    expect(addNotifyEmail).not.toHaveBeenCalled()
  })

  it('saves feishu/wecom webhook config through updateProfile', async () => {
    updateProfile.mockResolvedValueOnce({ balance_notify_webhook_type: 'wecom', balance_notify_webhook_url: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=k' })
    const wrapper = mount(ProfileBalanceNotifyCard, {
      props: { enabled: true, threshold: null, extraEmails: [], systemDefaultThreshold: 5, webhookType: 'feishu', webhookUrl: '', userEmail: 'owner@example.com' }
    })
    await wrapper.get('select').setValue('wecom')
    await wrapper.get('input[type="url"]').setValue(' https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=k ')
    const saveButtons = wrapper.findAll('button').filter(item => item.text() === 'common.save')
    await saveButtons[saveButtons.length - 1]!.trigger('click')
    await flushPromises()

    expect(updateProfile).toHaveBeenCalledWith({
      balance_notify_webhook_type: 'wecom',
      balance_notify_webhook_url: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=k'
    })
  })

  it('shows unverified extra emails without verification controls', () => {
    const wrapper = mount(ProfileBalanceNotifyCard, {
      props: {
        enabled: true, threshold: null, systemDefaultThreshold: 5, webhookType: '', webhookUrl: '', userEmail: 'owner@example.com',
        extraEmails: [{ email: 'saved@example.com', disabled: false, verified: false }]
      }
    })
    expect(wrapper.text()).toContain('saved@example.com')
    expect(wrapper.text()).not.toContain('profile.balanceNotify.unverified')
    expect(wrapper.text()).not.toContain('profile.balanceNotify.sendCode')
  })
})
