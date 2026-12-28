<template>
  <section class="card space-y-4 p-5">
    <div class="flex items-start justify-between gap-4">
      <div>
        <h3 class="font-semibold">{{ t('admin.settings.virtualPools.title') }}</h3>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.settings.virtualPools.description') }}</p>
      </div>
      <button type="button" class="btn btn-primary" :disabled="busy || loading" data-testid="virtual-pool-add" @click="openCreate">
        {{ t('admin.settings.virtualPools.add') }}
      </button>
    </div>
    <p v-if="loadError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t('admin.settings.virtualPools.loadError') }}</p>
    <p v-if="saveError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ saveError }}</p>

    <form v-if="formOpen" class="space-y-3 rounded-lg border border-gray-200 p-4 dark:border-dark-600" data-testid="virtual-pool-form" @submit.prevent="save">
      <div class="grid gap-3 sm:grid-cols-2">
        <div>
          <label class="input-label" for="vp-id">{{ t('admin.settings.virtualPools.id') }}</label>
          <input id="vp-id" v-model="form.id" class="input mt-1" :readonly="editingId !== null" maxlength="128" required />
        </div>
        <div>
          <label class="input-label" for="vp-name">{{ t('admin.settings.virtualPools.name') }}</label>
          <input id="vp-name" v-model="form.name" class="input mt-1" maxlength="256" required />
        </div>
        <div class="sm:col-span-2">
          <label class="input-label" for="vp-base-url">{{ t('admin.settings.virtualPools.baseUrl') }}</label>
          <input id="vp-base-url" v-model="form.base_url" class="input mt-1" placeholder="http://127.0.0.1:8788" />
          <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.settings.virtualPools.baseUrlHint') }}</p>
        </div>
        <div class="sm:col-span-2">
          <label class="input-label" for="vp-write-token">{{ t('admin.settings.virtualPools.writeToken') }}</label>
          <input id="vp-write-token" v-model="form.write_token" type="password" class="input mt-1" maxlength="512" autocomplete="new-password" spellcheck="false" :placeholder="tokenPlaceholder" />
          <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.settings.virtualPools.writeTokenHint') }}</p>
        </div>
      </div>
      <label class="flex items-center gap-2 text-sm">
        <input v-model="form.enabled" type="checkbox" class="h-4 w-4" />
        {{ t('admin.settings.virtualPools.enabled') }}
      </label>
      <p v-if="formError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ formError }}</p>
      <div class="flex justify-end gap-2">
        <button type="button" class="btn" :disabled="busy" @click="formOpen = false">{{ t('admin.settings.virtualPools.cancel') }}</button>
        <button type="submit" class="btn btn-primary" :disabled="busy">{{ t('admin.settings.virtualPools.save') }}</button>
      </div>
    </form>

    <div v-if="!loading && pools.length === 0" class="rounded-lg border border-dashed border-gray-300 p-6 text-center text-sm text-gray-500 dark:border-dark-600 dark:text-gray-400">
      {{ t('admin.settings.virtualPools.empty') }}
    </div>
    <table v-else class="w-full text-sm">
      <thead>
        <tr class="border-b border-gray-200 text-left dark:border-dark-600">
          <th class="py-2 pr-4">{{ t('admin.settings.virtualPools.id') }}</th>
          <th class="py-2 pr-4">{{ t('admin.settings.virtualPools.name') }}</th>
          <th class="py-2 pr-4">{{ t('admin.settings.virtualPools.baseUrl') }}</th>
          <th class="py-2 pr-4">{{ t('admin.settings.virtualPools.writeToken') }}</th>
          <th class="py-2 pr-4">{{ t('admin.settings.virtualPools.status') }}</th>
          <th class="py-2">{{ t('admin.settings.virtualPools.actions') }}</th>
        </tr>
      </thead>
      <tbody>
        <template v-for="pool in pools" :key="pool.id">
        <tr class="border-b border-gray-100 dark:border-dark-700">
          <td class="py-2 pr-4 font-mono text-xs">{{ pool.id }}</td>
          <td class="py-2 pr-4">{{ pool.name }}</td>
          <td class="py-2 pr-4 font-mono text-xs">{{ pool.base_url || '—' }}</td>
          <td class="py-2 pr-4" :class="hasToken(pool) ? '' : 'text-red-600 dark:text-red-400'">
            {{ t(`admin.settings.virtualPools.tokenSource.${pool.token_source || 'none'}`) }}
          </td>
          <td class="py-2 pr-4">
            <span :class="pool.enabled ? 'text-green-600 dark:text-green-400' : 'text-gray-500 dark:text-gray-400'">
              {{ pool.enabled ? t('admin.settings.virtualPools.enabled') : t('admin.settings.virtualPools.disabled') }}
            </span>
          </td>
          <td class="py-2">
            <div class="flex gap-2">
              <button type="button" class="btn" :disabled="busy || testingId !== null" :data-testid="`virtual-pool-test-${pool.id}`" @click="test(pool)">
                {{ testingId === pool.id ? t('admin.settings.virtualPools.testing') : t('admin.settings.virtualPools.test') }}
              </button>
              <button type="button" class="btn" :disabled="busy" @click="openEdit(pool)">{{ t('admin.settings.virtualPools.edit') }}</button>
              <button type="button" class="btn" :disabled="busy" :data-testid="`virtual-pool-toggle-${pool.id}`" @click="toggle(pool)">
                {{ pool.enabled ? t('admin.settings.virtualPools.disable') : t('admin.settings.virtualPools.enable') }}
              </button>
              <button type="button" class="btn text-red-600 dark:text-red-400" :disabled="busy" :data-testid="`virtual-pool-delete-${pool.id}`" @click="deleteTarget = pool">
                {{ t('admin.settings.virtualPools.delete') }}
              </button>
            </div>
          </td>
        </tr>
        <tr v-if="testResults[pool.id]" :data-testid="`virtual-pool-test-result-${pool.id}`">
          <td colspan="6" class="pb-3">
            <p role="status" class="text-sm" :class="testResults[pool.id].ok ? 'text-green-600 dark:text-green-400' : 'text-red-600 dark:text-red-400'">
              {{ testResults[pool.id].message }}
            </p>
            <p v-for="note in testResults[pool.id].notes" :key="note" class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ note }}</p>
          </td>
        </tr>
        </template>
      </tbody>
    </table>
    <ConfirmDialog
      :show="deleteTarget !== null"
      :title="t('admin.settings.virtualPools.delete')"
      :message="t('admin.settings.virtualPools.deleteConfirm', { id: deleteTarget?.id ?? '' })"
      danger
      @confirm="remove"
      @cancel="deleteTarget = null"
    />
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import { getVirtualPools, saveVirtualPools, testVirtualPool, type VirtualPoolCheckResult, type VirtualPoolRegistration } from '@/api/admin/virtualPools'

const { t } = useI18n()
const pools = ref<VirtualPoolRegistration[]>([])
const loading = ref(true)
const loadError = ref(false)
const busy = ref(false)
const saveError = ref('')
const formOpen = ref(false)
const editingId = ref<string | null>(null)
const formError = ref('')
const deleteTarget = ref<VirtualPoolRegistration | null>(null)
const form = reactive({ id: '', name: '', base_url: '', write_token: '', enabled: true })
const testingId = ref<string | null>(null)
const testResults = ref<Record<string, { ok: boolean; message: string; notes: string[] }>>({})

const hasToken = (pool?: VirtualPoolRegistration) => pool?.token_source === 'pool' || pool?.token_source === 'deployment'
const tokenPlaceholder = computed(() =>
  hasToken(pools.value.find((pool) => pool.id === editingId.value)) ? t('admin.settings.virtualPools.writeTokenKeep') : '')

const ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/

async function load() {
  loading.value = true
  loadError.value = false
  try {
    pools.value = await getVirtualPools()
  } catch {
    loadError.value = true
  } finally {
    loading.value = false
  }
}

function openCreate() {
  editingId.value = null
  Object.assign(form, { id: '', name: '', base_url: '', write_token: '', enabled: true })
  formError.value = ''
  formOpen.value = true
}

function openEdit(pool: VirtualPoolRegistration) {
  editingId.value = pool.id
  Object.assign(form, { id: pool.id, name: pool.name, base_url: pool.base_url ?? '', write_token: '', enabled: pool.enabled })
  formError.value = ''
  formOpen.value = true
}

function validate(): string {
  const id = form.id.trim()
  const name = form.name.trim()
  const baseUrl = form.base_url.trim()
  if (!ID_PATTERN.test(id)) return t('admin.settings.virtualPools.invalidId')
  if (!name) return t('admin.settings.virtualPools.invalidName')
  if (baseUrl && !/^https?:\/\/\S+$/i.test(baseUrl)) return t('admin.settings.virtualPools.invalidBaseUrl')
  if (pools.value.some((pool) => pool.id === id && pool.id !== editingId.value)) return t('admin.settings.virtualPools.duplicateId')
  return ''
}

async function persist(next: VirtualPoolRegistration[]) {
  busy.value = true
  saveError.value = ''
  try {
    pools.value = await saveVirtualPools(next)
    formOpen.value = false
    form.write_token = ''
    deleteTarget.value = null
    testResults.value = {}
  } catch (caught) {
    saveError.value = (caught as { message?: string }).message || t('admin.settings.virtualPools.saveError')
  } finally {
    busy.value = false
  }
}

async function save() {
  const error = validate()
  if (error) {
    formError.value = error
    return
  }
  formError.value = ''
  const entry: VirtualPoolRegistration = {
    id: form.id.trim(),
    name: form.name.trim(),
    enabled: form.enabled,
    base_url: form.base_url.trim() || undefined,
    write_token: form.write_token.trim() || undefined,
  }
  const next = editingId.value === null
    ? [...pools.value, entry]
    : pools.value.map((pool) => (pool.id === editingId.value ? entry : pool))
  await persist(next)
}

function describeCheck(pool: VirtualPoolRegistration, result: VirtualPoolCheckResult) {
  const key = 'admin.settings.virtualPools.testResult'
  const notes: string[] = []
  if (result.ok) {
    notes.push(result.last_event_at
      ? t(`${key}.lastEvent`, { total: result.events_total, time: new Date(result.last_event_at).toLocaleString() })
      : t(`${key}.noEvents`))
    if (result.available_accounts === 0) notes.push(t(`${key}.noAvailableAccounts`))
  }
  if (result.bound_accounts === 0) notes.push(t(`${key}.noBoundAccounts`))
  return {
    ok: result.ok,
    message: t(`${key}.${result.code}`, {
      id: pool.id,
      expected: result.expected_pool_id ?? '',
      status: result.status_code ?? 0,
      latency: result.latency_ms,
      bound: result.bound_accounts,
    }),
    notes,
  }
}

async function test(pool: VirtualPoolRegistration) {
  testingId.value = pool.id
  delete testResults.value[pool.id]
  try {
    testResults.value[pool.id] = describeCheck(pool, await testVirtualPool(pool.id))
  } catch (caught) {
    testResults.value[pool.id] = {
      ok: false,
      message: (caught as { message?: string }).message || t('admin.settings.virtualPools.testError'),
      notes: [],
    }
  } finally {
    testingId.value = null
  }
}

async function toggle(pool: VirtualPoolRegistration) {
  await persist(pools.value.map((item) => (item.id === pool.id ? { ...item, enabled: !item.enabled } : item)))
}

async function remove() {
  const target = deleteTarget.value
  if (!target) return
  await persist(pools.value.filter((pool) => pool.id !== target.id))
}

onMounted(load)
</script>