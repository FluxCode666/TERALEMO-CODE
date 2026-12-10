<template>
  <div class="space-y-2">
    <label :for="id" class="input-label">{{ t('videoAccounts.seedanceUpstreamApi') }}</label>
    <select :id="id" class="input" :value="modelValue" @change="changeApi">
      <option value="ark">{{ t('videoAccounts.seedanceUpstreamApiArk') }}</option>
      <option value="openai_videos">{{ t('videoAccounts.seedanceUpstreamApiOpenAIVideos') }}</option>
    </select>
    <p class="input-hint">{{ t(modelValue === 'openai_videos' ? 'videoAccounts.seedanceUpstreamApiOpenAIVideosHint' : 'videoAccounts.seedanceUpstreamApiArkHint') }}</p>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
const { t } = useI18n()
defineProps<{ modelValue: string; id: string }>()
const emit = defineEmits<{ 'update:modelValue': [value: string] }>()
function changeApi(event: Event) {
  emit('update:modelValue', (event.target as HTMLSelectElement).value)
}
</script>
