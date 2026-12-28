<template>
  <div>
    <label class="input-label" :for="selectId">{{ t('admin.accounts.virtualPool.label') }}</label>
    <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.virtualPool.desc') }}</p>
    <select
      :id="selectId"
      data-testid="virtual-pool-select"
      class="input mt-2 w-full text-sm"
      :value="modelValue"
      :disabled="loading"
      @change="onChange"
    >
      <option value="">{{ t('admin.accounts.virtualPool.unbound') }}</option>
      <option v-for="pool in enabledPools" :key="pool.id" :value="pool.id">{{ pool.name }} ({{ pool.id }})</option>
      <option v-if="legacyId" :value="legacyId">{{ t('admin.accounts.virtualPool.legacy', { id: legacyId }) }}</option>
    </select>
    <p v-if="loadError" role="alert" class="mt-1 text-xs text-red-600 dark:text-red-400">{{ t('admin.accounts.virtualPool.loadError') }}</p>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import { getVirtualPools, type VirtualPoolRegistration } from '@/api/admin/virtualPools'

const props = defineProps<{ modelValue: string }>()
const emit = defineEmits<{ (e: 'update:modelValue', value: string): void }>()
const { t } = useI18n()
const selectId = useId()
const pools = ref<VirtualPoolRegistration[]>([])
const loading = ref(true)
const loadError = ref(false)

const enabledPools = computed(() => pools.value.filter((pool) => pool.enabled))
// A binding pointing at a disabled/deleted pool stays visible so admins can
// see and clear it; it is never silently dropped from the form.
const legacyId = computed(() =>
  !loading.value && props.modelValue && !enabledPools.value.some((pool) => pool.id === props.modelValue)
    ? props.modelValue
    : '',
)

function onChange(event: Event) {
  emit('update:modelValue', (event.target as HTMLSelectElement).value)
}

onMounted(async () => {
  try {
    pools.value = await getVirtualPools()
  } catch {
    loadError.value = true
  } finally {
    loading.value = false
  }
})
</script>