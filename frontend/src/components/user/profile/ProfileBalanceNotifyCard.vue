<template>
  <div class="card">
    <div class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <h2 class="text-lg font-medium text-gray-900 dark:text-white">
        {{ t('profile.balanceNotify.title') }}
      </h2>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        {{ t('profile.balanceNotify.description') }}
      </p>
    </div>
    <div class="px-6 py-6 space-y-6">
      <!-- Enable toggle -->
      <div class="flex items-center justify-between">
        <label class="input-label mb-0">{{ t('profile.balanceNotify.enabled') }}</label>
        <label class="relative inline-flex items-center cursor-pointer">
          <input type="checkbox" v-model="notifyEnabled" @change="handleToggle" class="sr-only peer" />
          <div class="w-11 h-6 bg-gray-200 peer-focus:outline-none peer-focus:ring-4 peer-focus:ring-primary-300 dark:peer-focus:ring-primary-800 rounded-full peer dark:bg-gray-700 peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-gray-300 after:border after:rounded-full after:h-5 after:w-5 after:transition-all dark:after:border-gray-600 peer-checked:bg-primary-600"></div>
        </label>
      </div>

      <template v-if="notifyEnabled">
        <!-- Custom threshold with save button -->
        <div>
          <label class="input-label">
            {{ t('profile.balanceNotify.threshold') }}
            <span class="text-xs text-gray-400 ml-2">{{ t('profile.balanceNotify.thresholdHint') }}</span>
          </label>
          <div class="flex items-center gap-2">
            <span class="text-gray-500">$</span>
            <input
              v-model.number="customThreshold"
              type="number"
              min="0"
              step="0.01"
              class="input flex-1"
              :placeholder="systemDefaultThreshold > 0 ? `${t('profile.balanceNotify.systemDefault')} $${systemDefaultThreshold}` : t('profile.balanceNotify.thresholdPlaceholder')"
            />
            <button
              @click="handleThresholdUpdate"
              :disabled="savingThreshold"
              class="btn btn-primary btn-sm whitespace-nowrap"
            >
              {{ savingThreshold ? t('common.saving') : t('common.save') }}
            </button>
          </div>
        </div>

        <!-- Webhook notification (Feishu / WeCom) -->
        <div>
          <label class="input-label">{{ t('profile.balanceNotify.webhook') }}</label>
          <p class="mb-2 text-xs text-gray-500 dark:text-gray-400">{{ t('profile.balanceNotify.webhookHint') }}</p>
          <div class="flex flex-col sm:flex-row gap-2">
            <select v-model="webhookType" class="input sm:w-40">
              <option value="feishu">{{ t('profile.balanceNotify.webhookFeishu') }}</option>
              <option value="wecom">{{ t('profile.balanceNotify.webhookWecom') }}</option>
            </select>
            <input
              v-model="webhookUrl"
              type="url"
              class="input flex-1"
              :placeholder="t('profile.balanceNotify.webhookPlaceholder')"
            />
            <button
              @click="handleWebhookUpdate"
              :disabled="savingWebhook"
              class="btn btn-primary btn-sm whitespace-nowrap"
            >
              {{ savingWebhook ? t('common.saving') : t('common.save') }}
            </button>
          </div>
        </div>

        <!-- Recipients: own email is always included by default -->
        <div>
          <label class="input-label">{{ t('profile.balanceNotify.extraEmails') }}</label>
          <p class="mb-2 text-xs text-gray-500 dark:text-gray-400">{{ t('profile.balanceNotify.extraEmailsHint') }}</p>

          <!-- Default recipient: current user's email -->
          <div v-if="userEmail" class="flex items-center justify-between px-3 py-2 mb-2 bg-gray-50 dark:bg-dark-700 rounded-lg">
            <div class="flex items-center gap-2 min-w-0 flex-1">
              <span class="text-sm text-gray-700 dark:text-gray-300 truncate">{{ userEmail }}</span>
              <span class="text-xs text-primary-600 dark:text-primary-400">{{ t('profile.balanceNotify.primaryEmail') }}</span>
            </div>
          </div>

          <!-- Extra email entries -->
          <div v-if="emailEntries.length > 0" class="space-y-2 mb-3">
            <div v-for="(entry, idx) in emailEntries" :key="idx"
              class="flex items-center justify-between px-3 py-2 bg-gray-50 dark:bg-dark-700 rounded-lg">
              <div class="flex items-center gap-2 min-w-0 flex-1">
                <label class="relative inline-flex items-center cursor-pointer shrink-0">
                  <input type="checkbox" :checked="!entry.disabled" @change="handleEmailToggle(entry)" class="sr-only peer" />
                  <div class="w-9 h-5 bg-gray-200 peer-focus:outline-none rounded-full peer dark:bg-gray-600 peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-gray-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all dark:after:border-gray-500 peer-checked:bg-primary-600"></div>
                </label>
                <span class="text-sm text-gray-700 dark:text-gray-300 truncate">{{ entry.email }}</span>
              </div>
              <button @click="handleRemoveEmail(entry.email)" class="text-red-500 hover:text-red-700 text-xs shrink-0">
                {{ t('profile.balanceNotify.removeEmail') }}
              </button>
            </div>
          </div>

          <!-- Add new email input (hidden when at limit) -->
          <div v-if="canAddMore" class="flex gap-2">
            <input
              v-model="newEmail"
              type="email"
              class="input flex-1"
              :placeholder="t('profile.balanceNotify.emailPlaceholder')"
              @keyup.enter="handleAddEmail"
            />
            <button
              @click="handleAddEmail"
              :disabled="!newEmail || addingEmail"
              class="btn btn-secondary whitespace-nowrap"
            >
              {{ t('common.add') }}
            </button>
          </div>
          <p v-else class="text-xs text-gray-400">
            {{ t('profile.balanceNotify.maxEmailsReached') }}
          </p>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import { useAppStore } from '@/stores/app'
import { userAPI } from '@/api'
import { extractApiErrorMessage } from '@/utils/apiError'
import type { NotifyEmailEntry } from '@/types'

const maxTotalEmails = 3

const props = defineProps<{
  enabled: boolean
  threshold: number | null
  extraEmails: NotifyEmailEntry[]
  systemDefaultThreshold: number
  userEmail: string
  webhookType: string
  webhookUrl: string
}>()

const { t } = useI18n()
const authStore = useAuthStore()
const appStore = useAppStore()

const notifyEnabled = ref(props.enabled)
const customThreshold = ref<number | null>(props.threshold)
const emailEntries = ref<NotifyEmailEntry[]>([...props.extraEmails])
const newEmail = ref('')
const savingThreshold = ref(false)
const addingEmail = ref(false)
const webhookType = ref(props.webhookType || 'feishu')
const webhookUrl = ref(props.webhookUrl || '')
const savingWebhook = ref(false)

const canAddMore = computed(() => {
  return emailEntries.value.length < maxTotalEmails
})

watch(() => props.enabled, (val) => { notifyEnabled.value = val })
watch(() => props.threshold, (val) => { customThreshold.value = val })
watch(() => props.extraEmails, (val) => { emailEntries.value = [...val] })
watch(() => props.webhookType, (val) => { webhookType.value = val || 'feishu' })
watch(() => props.webhookUrl, (val) => { webhookUrl.value = val || '' })

const handleToggle = async () => {
  try {
    const updated = await userAPI.updateProfile({ balance_notify_enabled: notifyEnabled.value })
    authStore.user = updated
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
    notifyEnabled.value = !notifyEnabled.value
  }
}

const handleThresholdUpdate = async () => {
  savingThreshold.value = true
  try {
    const threshold = customThreshold.value && customThreshold.value > 0 ? customThreshold.value : 0
    const updated = await userAPI.updateProfile({ balance_notify_threshold: threshold })
    authStore.user = updated
    appStore.showSuccess(t('common.saved'))
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  } finally {
    savingThreshold.value = false
  }
}

async function handleEmailToggle(entry: NotifyEmailEntry) {
  const newDisabled = !entry.disabled
  try {
    const updated = await userAPI.toggleNotifyEmail(entry.email, newDisabled)
    authStore.user = updated
    emailEntries.value = [...updated.balance_notify_extra_emails]
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  }
}

async function handleAddEmail() {
  const email = newEmail.value.trim()
  if (!email) return
  const allEmails = [...emailEntries.value.map(e => e.email), props.userEmail].filter(Boolean)
  if (allEmails.some(e => e.toLowerCase() === email.toLowerCase())) {
    appStore.showError(t('profile.balanceNotify.emailDuplicate'))
    return
  }
  addingEmail.value = true
  try {
    const updated = await userAPI.addNotifyEmail(email)
    authStore.user = updated
    emailEntries.value = [...updated.balance_notify_extra_emails]
    newEmail.value = ''
    appStore.showSuccess(t('profile.balanceNotify.verifySuccess'))
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  } finally {
    addingEmail.value = false
  }
}

const handleWebhookUpdate = async () => {
  savingWebhook.value = true
  try {
    const updated = await userAPI.updateProfile({
      balance_notify_webhook_type: webhookType.value,
      balance_notify_webhook_url: webhookUrl.value.trim()
    })
    authStore.user = updated
    appStore.showSuccess(t('common.saved'))
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  } finally {
    savingWebhook.value = false
  }
}

const handleRemoveEmail = async (email: string) => {
  try {
    await userAPI.removeNotifyEmail(email)
    appStore.showSuccess(t('profile.balanceNotify.removeSuccess'))
    const updated = await userAPI.getProfile()
    authStore.user = updated
    emailEntries.value = [...updated.balance_notify_extra_emails]
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  }
}
</script>
