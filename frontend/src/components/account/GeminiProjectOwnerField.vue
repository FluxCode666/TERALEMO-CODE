<script setup lang="ts">
import { useI18n } from 'vue-i18n'

const ownerID = defineModel<string>({ required: true })
const { t } = useI18n()
</script>

<template>
  <div class="border-t border-gray-200 pt-4 dark:border-dark-600">
    <label class="input-label">
      {{ t('admin.accounts.geminiProjectOwner') }}
      <input
        v-model.trim="ownerID"
        type="text"
        class="input mt-1"
        inputmode="numeric"
        pattern="[1-9][0-9]{0,18}"
        autocomplete="off"
        data-testid="gemini-project-owner"
        :placeholder="t('admin.accounts.geminiProjectShared')"
        :title="t('admin.accounts.geminiProjectOwnerInvalid')"
      />
    </label>
    <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
      {{ t('admin.accounts.geminiProjectOwnerHint') }}
    </p>
  </div>
</template>
