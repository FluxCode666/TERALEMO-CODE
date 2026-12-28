<template>
  <!-- 用量页"客户端统计"tab：按 UA / 完整指纹 / 设备聚合，筛选与时间范围复用页面级筛选栏 -->
  <div>
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-100 px-4 py-3 dark:border-dark-700/50 sm:px-6">
      <p class="text-xs text-gray-400 dark:text-gray-500">{{ t('usage.clientStats.subtitle') }}</p>
      <div class="flex flex-wrap items-center gap-3">
        <span v-if="!loading && items.length > 0" class="text-xs text-gray-400 dark:text-gray-500">
          {{ t('usage.clientStats.groupCount', { count: items.length }) }}
        </span>
        <div class="w-36">
          <Select v-model="groupBy" :options="groupByOptions" @change="load" />
        </div>
        <div class="w-28">
          <Select v-model="limit" :options="limitOptions" @change="load" />
        </div>
      </div>
    </div>

    <div class="overflow-x-auto">
      <table class="w-full min-w-max divide-y divide-gray-200 dark:divide-dark-700">
        <thead class="bg-gray-50 dark:bg-dark-800">
          <tr>
            <th class="w-16 px-4 py-3 text-left text-xs font-medium uppercase tracking-wider text-gray-500 dark:text-dark-400 sm:px-6">#</th>
            <th class="px-4 py-3 text-left text-xs font-medium uppercase tracking-wider text-gray-500 dark:text-dark-400">
              {{ primaryColumnLabel }}
            </th>
            <th
              v-for="col in sortableColumns"
              :key="col.key"
              class="cursor-pointer select-none whitespace-nowrap px-4 py-3 text-right text-xs font-medium uppercase tracking-wider transition-colors hover:bg-gray-100 dark:hover:bg-dark-700"
              :class="sortBy === col.key ? 'text-primary-600 dark:text-primary-400' : 'text-gray-500 dark:text-dark-400'"
              @click="setSort(col.key)"
            >
              {{ t(col.label) }}
              <span v-if="sortBy === col.key" aria-hidden="true">↓</span>
            </th>
            <th class="whitespace-nowrap px-4 py-3 text-right text-xs font-medium uppercase tracking-wider text-gray-500 dark:text-dark-400">
              {{ t('usage.clientStats.columns.lastSeen') }}
            </th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-200 bg-white dark:divide-dark-700 dark:bg-dark-900">
          <tr v-if="loading">
            <td :colspan="sortableColumns.length + 3" class="py-12 text-center">
              <LoadingSpinner />
            </td>
          </tr>
          <tr v-else-if="items.length === 0">
            <td :colspan="sortableColumns.length + 3" class="py-12 text-center text-sm text-gray-400">
              {{ t('admin.dashboard.noDataAvailable') }}
            </td>
          </tr>
          <tr
            v-for="(item, index) in items"
            v-else
            :key="index"
            class="transition-colors hover:bg-gray-50 dark:hover:bg-dark-700/40"
          >
            <td class="px-4 py-3 sm:px-6">
              <span
                v-if="index < 3"
                class="inline-flex h-6 w-6 items-center justify-center rounded-full text-xs font-semibold"
                :class="RANK_BADGE_CLASSES[index]"
              >{{ index + 1 }}</span>
              <span v-else class="inline-block w-6 text-center text-sm tabular-nums text-gray-400">{{ index + 1 }}</span>
            </td>
            <td class="max-w-[420px] px-4 py-3 text-sm text-gray-700 dark:text-gray-200">
              <template v-if="groupBy === 'ua'">
                <span class="block truncate font-mono text-xs" :title="item.user_agent">{{ item.user_agent || t('usage.clientStats.unknownUA') }}</span>
              </template>
              <template v-else-if="groupBy === 'fingerprint'">
                <div class="space-y-0.5">
                  <span class="block truncate font-mono text-xs" :title="item.user_agent">{{ item.user_agent || t('usage.clientStats.unknownUA') }}</span>
                  <span
                    v-if="hasClientFingerprint(item.fingerprint)"
                    class="block truncate font-mono text-[11px] text-gray-500 dark:text-gray-400"
                    :title="formatClientFingerprintDetail(item.fingerprint)"
                  >{{ formatClientFingerprintSummary(item.fingerprint) }}</span>
                  <span v-else class="block text-[11px] text-gray-400">{{ t('usage.clientStats.noFingerprint') }}</span>
                </div>
              </template>
              <template v-else>
                <span class="block truncate font-mono text-xs" :title="item.device_id">{{ item.device_id || t('usage.clientStats.unknownDevice') }}</span>
              </template>
            </td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-sm tabular-nums text-gray-500 dark:text-gray-400">{{ item.requests.toLocaleString() }}</td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-sm tabular-nums text-gray-500 dark:text-gray-400">{{ item.users.toLocaleString() }}</td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-sm tabular-nums text-gray-500 dark:text-gray-400">{{ item.api_keys.toLocaleString() }}</td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-sm tabular-nums text-gray-500 dark:text-gray-400">{{ fmtTokens(item.input_tokens) }}</td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-sm tabular-nums text-gray-500 dark:text-gray-400">{{ fmtTokens(item.output_tokens) }}</td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-sm tabular-nums text-gray-500 dark:text-gray-400">{{ fmtTokens(item.cache_tokens) }}</td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-sm font-medium tabular-nums text-gray-900 dark:text-gray-100">{{ fmtTokens(item.total_tokens) }}</td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-sm font-medium tabular-nums text-green-600 dark:text-green-400">${{ fmtCost(item.actual_cost) }}</td>
            <td class="whitespace-nowrap px-4 py-3 text-right text-xs tabular-nums text-gray-400 dark:text-gray-500">{{ fmtTime(item.last_seen) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminUsageAPI, type ClientStatsParams, type ClientStatsGroupBy } from '@/api/admin/usage'
import { formatCompactNumber, formatCostFixed } from '@/utils/format'
import { formatClientFingerprintDetail, formatClientFingerprintSummary, hasClientFingerprint } from '@/utils/clientFingerprint'
import type { ClientStatsItem } from '@/types'
import Select from '@/components/common/Select.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'

const props = defineProps<{
  startDate: string
  endDate: string
  filters: Record<string, unknown>
  model?: string
}>()

const { t } = useI18n()

type SortKey = NonNullable<ClientStatsParams['sort_by']>
const sortableColumns: { key: string; label: string }[] = [
  { key: 'requests', label: 'usage.clientStats.columns.requests' },
  { key: 'users', label: 'usage.clientStats.columns.users' },
  { key: 'api_keys', label: 'usage.clientStats.columns.apiKeys' },
  { key: 'input_tokens', label: 'admin.usage.tokenRanking.columns.inputTokens' },
  { key: 'output_tokens', label: 'admin.usage.tokenRanking.columns.outputTokens' },
  { key: 'cache_tokens', label: 'admin.usage.tokenRanking.columns.cacheTokens' },
  { key: 'total_tokens', label: 'admin.usage.tokenRanking.columns.totalTokens' },
  { key: 'actual_cost', label: 'admin.usage.tokenRanking.columns.cost' },
]

const limitOptions = [
  { value: 20, label: 'Top 20' },
  { value: 50, label: 'Top 50' },
  { value: 100, label: 'Top 100' },
  { value: 200, label: 'Top 200' },
]

const RANK_BADGE_CLASSES = [
  'bg-amber-100 text-amber-700 dark:bg-amber-500/20 dark:text-amber-400',
  'bg-gray-200 text-gray-600 dark:bg-gray-500/20 dark:text-gray-300',
  'bg-orange-100 text-orange-700 dark:bg-orange-500/20 dark:text-orange-400',
]

const items = ref<ClientStatsItem[]>([])
const loading = ref(false)
const sortBy = ref<SortKey>('requests')
const groupBy = ref<ClientStatsGroupBy>('ua')
const limit = ref(50)
let reqSeq = 0

const groupByOptions = computed(() => [
  { value: 'ua' as const, label: t('usage.clientStats.groupBy.ua') },
  { value: 'fingerprint' as const, label: t('usage.clientStats.groupBy.fingerprint') },
  { value: 'device' as const, label: t('usage.clientStats.groupBy.device') },
])

const primaryColumnLabel = computed(() => {
  if (groupBy.value === 'fingerprint') return t('usage.clientStats.columns.fingerprint')
  if (groupBy.value === 'device') return t('usage.clientStats.columns.device')
  return t('usage.clientStats.columns.userAgent')
})

const fmtTokens = (v: number) => formatCompactNumber(v)
const fmtCost = (v: number) => formatCostFixed(v, 4)
const fmtTime = (v: string) => {
  if (!v) return '-'
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return v
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

const setSort = (key: string) => {
  if (sortBy.value === key) return
  sortBy.value = key as SortKey
  load()
}

const load = async () => {
  const seq = ++reqSeq
  loading.value = true
  try {
    const params: ClientStatsParams = {
      ...(props.filters as ClientStatsParams),
      start_date: props.startDate,
      end_date: props.endDate,
      group_by: groupBy.value,
      sort_by: sortBy.value,
      limit: limit.value,
      page: undefined,
      page_size: undefined,
    }
    if (props.model) params.model = props.model
    const res = await adminUsageAPI.getClientStats(params)
    if (seq !== reqSeq) return
    items.value = res.items || []
  } catch {
    if (seq !== reqSeq) return
    items.value = []
  } finally {
    if (seq === reqSeq) loading.value = false
  }
}

watch(
  () => [props.startDate, props.endDate, props.model, JSON.stringify(props.filters)],
  () => load(),
  { immediate: true }
)

defineExpose({ reload: load })
</script>
