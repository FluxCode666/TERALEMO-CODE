<template>
  <div class="card">
    <div class="flex flex-wrap items-center justify-between gap-4 border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <div class="min-w-0 flex-1 basis-64">
        <h3 class="text-base font-medium text-gray-900 dark:text-white">
          {{ t('admin.settings.alertErrorClassifiers.title') }}
        </h3>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
          {{ t('admin.settings.alertErrorClassifiers.description') }}
        </p>
      </div>
      <button
        type="button"
        class="btn btn-primary btn-sm shrink-0"
        data-test="btn-add-classifier"
        :disabled="busy || !!loadError"
        @click="openEditor()"
      >
        + {{ t('admin.settings.alertErrorClassifiers.add') }}
      </button>
    </div>

    <div class="p-6" data-test="classifier-list" :aria-busy="loading">
      <div v-if="loading" class="flex justify-center py-8" role="status">
        <span class="h-6 w-6 animate-spin rounded-full border-2 border-primary-500 border-t-transparent" />
        <span class="sr-only">{{ t('common.loading') }}</span>
      </div>
      <div v-else-if="loadError" class="flex flex-wrap items-center justify-between gap-3" role="alert">
        <span class="text-sm text-red-600 dark:text-red-400">{{ loadError }}</span>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="busy" @click="load">
          {{ t('common.tryAgain') }}
        </button>
      </div>
      <EmptyState
        v-else-if="!classifiers.length"
        :title="t('admin.settings.alertErrorClassifiers.emptyTitle')"
        :description="t('admin.settings.alertErrorClassifiers.emptyDescription')"
      />
      <ol v-else class="space-y-3">
        <li
          v-for="(rule, index) in classifiers"
          :key="rule.id"
          class="grid grid-cols-[auto_minmax(0,1fr)_auto_auto] items-center gap-3 rounded-lg border border-gray-200 px-4 py-3 dark:border-dark-700 lg:grid-cols-[2rem_minmax(7rem,1fr)_auto_auto_minmax(10rem,2fr)_auto]"
          data-test="classifier-row"
        >
          <span class="text-sm tabular-nums text-gray-500 dark:text-gray-400">{{ index + 1 }}</span>
          <span class="break-words text-sm font-medium text-gray-900 dark:text-white">{{ rule.name }}</span>
          <span class="badge" :class="severityClasses[rule.severity]">{{ rule.severity }}</span>
          <Toggle
            :model-value="rule.enabled"
            :aria-label="t('admin.settings.alertErrorClassifiers.toggleRule', { name: rule.name })"
            :disabled="busy"
            data-test="toggle-classifier-enabled"
            @update:model-value="toggleRule(rule, $event)"
          />
          <p class="col-span-full whitespace-pre-wrap break-words text-xs leading-5 text-gray-600 dark:text-gray-400 lg:col-span-1">
            {{ matchSummary(rule) }}
          </p>
          <div class="col-span-full flex flex-wrap items-center gap-2 lg:col-span-1">
            <button
              type="button"
              class="btn btn-secondary btn-sm px-2"
              data-test="btn-move-up"
              :title="t('admin.settings.alertErrorClassifiers.moveUp')"
              :aria-label="t('admin.settings.alertErrorClassifiers.moveUp')"
              :disabled="busy || index === 0"
              @click="moveRule(index, -1)"
            >
              <Icon name="arrowUp" size="sm" />
            </button>
            <button
              type="button"
              class="btn btn-secondary btn-sm px-2"
              data-test="btn-move-down"
              :title="t('admin.settings.alertErrorClassifiers.moveDown')"
              :aria-label="t('admin.settings.alertErrorClassifiers.moveDown')"
              :disabled="busy || index === classifiers.length - 1"
              @click="moveRule(index, 1)"
            >
              <Icon name="arrowDown" size="sm" />
            </button>
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              data-test="btn-edit-classifier"
              :disabled="busy"
              @click="openEditor(rule)"
            >
              {{ t('common.edit') }}
            </button>
            <button
              type="button"
              class="btn btn-secondary btn-sm text-red-600 hover:text-red-700 dark:text-red-400 dark:hover:text-red-300"
              data-test="btn-delete-classifier"
              :disabled="busy"
              @click="deleteTarget = rule"
            >
              {{ t('common.delete') }}
            </button>
          </div>
        </li>
      </ol>
    </div>

    <section class="space-y-4 border-t border-gray-100 px-6 py-5 dark:border-dark-700">
      <div>
        <h4 id="classifier-test-title" class="text-sm font-medium text-gray-900 dark:text-white">
          {{ t('admin.settings.alertErrorClassifiers.test.title') }}
        </h4>
        <p class="input-hint">{{ t('admin.settings.alertErrorClassifiers.test.hint') }}</p>
      </div>
      <fieldset
        class="grid min-w-0 gap-4 sm:grid-cols-2 lg:grid-cols-4"
        aria-labelledby="classifier-test-title"
        :disabled="testing"
        @keydown.enter="testOnEnter"
      >
        <div>
          <label class="input-label" for="classifier-test-type">{{ t('admin.settings.alertErrorClassifiers.errType') }}</label>
          <input
            id="classifier-test-type"
            v-model="sample.err_type"
            class="input"
            data-test="input-test-err-type"
          />
        </div>
        <div>
          <label class="input-label" for="classifier-test-message">{{ t('admin.settings.alertErrorClassifiers.test.message') }}</label>
          <input
            id="classifier-test-message"
            v-model="sample.message"
            class="input"
            data-test="input-test-message"
          />
        </div>
        <div>
          <label class="input-label" for="classifier-test-status">{{ t('admin.settings.alertErrorClassifiers.statusCode') }}</label>
          <input
            id="classifier-test-status"
            v-model="sample.status_code"
            class="input"
            inputmode="numeric"
            data-test="input-test-status-code"
          />
        </div>
        <div>
          <label class="input-label" for="classifier-test-phase">{{ t('admin.settings.alertErrorClassifiers.phase') }}</label>
          <input
            id="classifier-test-phase"
            v-model="sample.phase"
            class="input"
            data-test="input-test-phase"
          />
        </div>
      </fieldset>
      <button type="button" class="btn btn-secondary btn-sm" data-test="btn-test-classifier" :disabled="busy" @click="runTest">
        <span v-if="testing" class="h-3 w-3 animate-spin rounded-full border-2 border-current border-t-transparent" />
        {{ t('admin.settings.alertErrorClassifiers.test.run') }}
      </button>
      <p v-if="testError" class="text-sm text-red-600 dark:text-red-400" role="alert">{{ testError }}</p>
      <div
        v-if="testResult"
        class="space-y-1 break-words rounded-lg bg-gray-50 px-4 py-3 text-sm text-gray-700 dark:bg-dark-800 dark:text-gray-300"
        data-test="test-result"
        role="status"
      >
        <template v-if="testResult.matched && testResult.classifier">
          <div class="flex flex-wrap items-center gap-2 font-medium text-gray-900 dark:text-white">
            <span>{{ t('admin.settings.alertErrorClassifiers.test.matched', { name: testResult.classifier.name }) }}</span>
            <span class="badge" :class="severityClasses[testResult.classifier.severity]">{{ testResult.classifier.severity }}</span>
          </div>
          <p v-if="testResult.classifier.description" class="whitespace-pre-wrap">{{ testResult.classifier.description }}</p>
          <p class="input-hint">{{ t('admin.settings.alertErrorClassifiers.test.checked', { count: testResult.checked }) }}</p>
        </template>
        <template v-else>{{ t('admin.settings.alertErrorClassifiers.test.unmatched', { count: testResult.checked }) }}</template>
      </div>
    </section>

    <BaseDialog
      :show="editorVisible"
      :title="editingId === null ? t('admin.settings.alertErrorClassifiers.add') : t('admin.settings.alertErrorClassifiers.edit')"
      width="wide"
      :close-on-escape="!saving"
      :show-close-button="!saving"
      @close="editorVisible = false"
    >
      <fieldset class="min-w-0 space-y-4" data-test="classifier-editor" :disabled="saving">
        <div class="grid gap-4 sm:grid-cols-[minmax(0,1fr)_10rem]">
          <div>
            <label class="input-label" for="classifier-name">{{ t('common.name') }} *</label>
            <input
              id="classifier-name"
              v-model="form.name"
              class="input"
              data-test="input-classifier-name"
              required
              maxlength="100"
            />
          </div>
          <div>
            <label class="input-label" for="classifier-severity">{{ t('admin.settings.alertErrorClassifiers.severity') }}</label>
            <select id="classifier-severity" v-model="form.severity" class="input" data-test="select-classifier-severity">
              <option v-for="(_, severity) in severityClasses" :key="severity" :value="severity">{{ severity }}</option>
            </select>
          </div>
        </div>
        <div>
          <label class="input-label" for="classifier-description">{{ t('admin.settings.alertErrorClassifiers.descriptionLabel') }}</label>
          <textarea
            id="classifier-description"
            v-model="form.description"
            class="input"
            data-test="input-classifier-description"
            rows="2"
            maxlength="500"
          />
        </div>
        <div class="flex items-center justify-between gap-4">
          <div>
            <label class="input-label mb-0" for="classifier-intercept">{{ t('admin.settings.alertErrorClassifiers.intercept') }}</label>
            <p id="classifier-intercept-hint" class="input-hint">{{ t('admin.settings.alertErrorClassifiers.interceptHint') }}</p>
          </div>
          <Toggle
            id="classifier-intercept"
            v-model="form.is_intercept"
            aria-describedby="classifier-intercept-hint"
            data-test="toggle-classifier-intercept"
          />
        </div>
        <div class="flex items-center justify-between gap-4">
          <label class="input-label mb-0" for="classifier-enabled">{{ t('common.active') }}</label>
          <Toggle id="classifier-enabled" v-model="form.enabled" data-test="toggle-editor-enabled" />
        </div>
        <div class="border-t border-gray-100 pt-4 dark:border-dark-700">
          <h4 class="text-sm font-medium text-gray-900 dark:text-white">{{ t('admin.settings.alertErrorClassifiers.conditions') }}</h4>
          <p class="input-hint">{{ t('admin.settings.alertErrorClassifiers.conditionsHint') }}</p>
        </div>
        <div>
          <label class="input-label" for="classifier-pattern">{{ t('admin.settings.alertErrorClassifiers.pattern') }}</label>
          <textarea
            id="classifier-pattern"
            v-model="form.match_message_pattern"
            class="input font-mono"
            data-test="input-match-message"
            aria-describedby="classifier-pattern-hint"
            rows="2"
            spellcheck="false"
          />
          <p id="classifier-pattern-hint" class="input-hint">{{ t('admin.settings.alertErrorClassifiers.patternHint') }}</p>
        </div>
        <p id="classifier-tag-hint" class="input-hint">{{ t('admin.settings.alertErrorClassifiers.tagHint') }}</p>
        <div v-for="field in tagFields" :key="field.key">
          <label class="input-label" :for="field.id">{{ field.label }}</label>
          <div class="input flex flex-wrap items-center gap-1.5 p-2 focus-within:border-primary-500 focus-within:ring-2 focus-within:ring-primary-500/30">
            <span
              v-for="(tag, index) in form[field.key]"
              :key="tag"
              class="inline-flex max-w-full items-center gap-1 rounded-md bg-gray-100 px-2 py-1 text-xs dark:bg-dark-700"
            >
              <span class="min-w-0 break-words">{{ tag }}</span>
              <button
                type="button"
                class="shrink-0 rounded p-0.5 hover:bg-gray-200 dark:hover:bg-dark-600"
                :aria-label="`${t('common.remove')} ${tag}`"
                data-test="btn-remove-tag"
                @click="form[field.key].splice(index, 1)"
              >
                <Icon name="x" size="xs" />
              </button>
            </span>
            <textarea
              :id="field.id"
              v-model="drafts[field.key]"
              :data-test="field.id"
              class="min-w-24 flex-1 resize-none bg-transparent px-2 py-0.5 outline-none"
              rows="1"
              :inputmode="field.key === 'match_status_codes' ? 'numeric' : 'text'"
              aria-describedby="classifier-tag-hint"
              spellcheck="false"
              @keydown.enter="addOnEnter(field.key, $event)"
              @blur="commitTags(field.key)"
            />
          </div>
        </div>
      </fieldset>
      <template #footer>
        <div class="w-full min-w-0 space-y-3">
          <div
            v-if="formError"
            class="max-h-24 overflow-y-auto break-words rounded-md bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-900/30 dark:text-red-300"
            role="alert"
            data-test="form-error"
          >
            {{ formError }}
          </div>
          <div class="flex justify-end gap-3">
            <button type="button" class="btn btn-secondary" data-test="btn-cancel-classifier" :disabled="saving" @click="editorVisible = false">
              {{ t('common.cancel') }}
            </button>
            <button type="button" class="btn btn-primary" data-test="btn-save-classifier" :disabled="saving" @click="saveRule">
              {{ saving ? t('common.saving') : t('common.save') }}
            </button>
          </div>
        </div>
      </template>
    </BaseDialog>

    <ConfirmDialog
      :show="deleteTarget !== null"
      :title="t('admin.settings.alertErrorClassifiers.deleteTitle')"
      :message="t('admin.settings.alertErrorClassifiers.deleteConfirm', { name: deleteTarget?.name ?? '' })"
      :confirm-text="t('common.delete')"
      danger
      @confirm="confirmDelete"
      @cancel="deleteTarget = null"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  alertErrorClassifiersAPI as api,
  type AlertErrorClassifier,
  type AlertErrorClassifierInput,
  type AlertErrorClassifierTestResult
} from '@/api/admin/alertErrorClassifiers'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Toggle from '@/components/common/Toggle.vue'
import Icon from '@/components/icons/Icon.vue'
import { useAppStore } from '@/stores'
import { extractApiErrorMessage } from '@/utils/apiError'

const { t } = useI18n()
const appStore = useAppStore()
const classifiers = ref<AlertErrorClassifier[]>([])
const deleteTarget = ref<AlertErrorClassifier | null>(null)
const loadError = ref('')
const loading = ref(false)
const saving = ref(false)
const testing = ref(false)
const busy = computed(() => loading.value || saving.value || testing.value)
const severityClasses = {
  P0: 'badge-danger',
  P1: 'bg-orange-100 text-orange-700 dark:bg-orange-900/30 dark:text-orange-300',
  P2: 'bg-blue-100 text-blue-700 dark:bg-blue-900/30 dark:text-blue-300'
}
const statusCodePattern = /^[1-5]\d{2}$/
const sample = reactive({ err_type: '', message: '', status_code: '', phase: '' })
const testResult = ref<AlertErrorClassifierTestResult | null>(null)
const testError = ref('')
const editorVisible = ref(false)
const editingId = ref<number | null>(null)
const formError = ref('')
const form = ref(editorForm())
const drafts = reactive({ match_err_types: '', match_status_codes: '', match_phases: '' })
type TagField = keyof typeof drafts
const tagFields = computed(() => [
  { key: 'match_err_types', id: 'input-match-err-types', label: t('admin.settings.alertErrorClassifiers.errType') },
  { key: 'match_status_codes', id: 'input-match-status-codes', label: t('admin.settings.alertErrorClassifiers.statusCode') },
  { key: 'match_phases', id: 'input-match-phases', label: t('admin.settings.alertErrorClassifiers.phase') }
] as const)

function matchSummary(rule: AlertErrorClassifier) {
  const separator = t('admin.settings.alertErrorClassifiers.summary.valueSeparator')
  return [
    rule.match_message_pattern && t('admin.settings.alertErrorClassifiers.summary.pattern', { value: rule.match_message_pattern }),
    rule.match_status_codes.length && t('admin.settings.alertErrorClassifiers.summary.statusCodes', { value: rule.match_status_codes.join(separator) }),
    rule.match_err_types.length && t('admin.settings.alertErrorClassifiers.summary.errTypes', { value: rule.match_err_types.join(separator) }),
    rule.match_phases.length && t('admin.settings.alertErrorClassifiers.summary.phases', { value: rule.match_phases.join(separator) })
  ].filter(Boolean).join(t('admin.settings.alertErrorClassifiers.summary.conditionSeparator'))
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    classifiers.value = (await api.listClassifiers()).classifiers
  } catch (error) {
    loadError.value = extractApiErrorMessage(error, t('admin.settings.alertErrorClassifiers.loadFailed'))
  } finally {
    loading.value = false
  }
}

function ruleInput(rule?: AlertErrorClassifier): AlertErrorClassifierInput {
  return {
    name: rule?.name ?? '',
    description: rule?.description ?? '',
    severity: rule?.severity ?? 'P1',
    enabled: rule?.enabled ?? true,
    is_intercept: rule?.is_intercept ?? false,
    match_message_pattern: rule?.match_message_pattern ?? '',
    match_err_types: [...(rule?.match_err_types ?? [])],
    match_status_codes: [...(rule?.match_status_codes ?? [])],
    match_phases: [...(rule?.match_phases ?? [])]
  }
}

async function mutate(operation: () => Promise<void>, fallback: string) {
  if (busy.value) return
  saving.value = true
  try {
    await operation()
    testResult.value = null
  } catch (error) {
    const message = extractApiErrorMessage(error, fallback)
    if (editorVisible.value) formError.value = message
    else appStore.showError(message)
  } finally {
    saving.value = false
  }
}

async function updateRule(id: number, input: AlertErrorClassifierInput) {
  const { classifier } = await api.updateClassifier(id, input)
  classifiers.value = classifiers.value.map(rule => rule.id === id ? classifier : rule)
}

function editorForm(rule?: AlertErrorClassifier) {
  const input = ruleInput(rule)
  return { ...input, match_status_codes: input.match_status_codes.map(String) }
}

function openEditor(rule?: AlertErrorClassifier) {
  editingId.value = rule?.id ?? null
  form.value = editorForm(rule)
  for (const field of tagFields.value) drafts[field.key] = ''
  formError.value = ''
  editorVisible.value = true
}

const tagSeparator = /[,\uFF0C\r\n]/

function commitTags(field: TagField) {
  const tags = drafts[field].split(tagSeparator).map(tag => tag.trim()).filter(Boolean)
  if (tags.length) form.value[field] = [...new Set([...form.value[field], ...tags])]
  drafts[field] = ''
}

watch(drafts, () => {
  for (const { key } of tagFields.value) {
    if (tagSeparator.test(drafts[key])) commitTags(key)
  }
})

function addOnEnter(field: TagField, event: KeyboardEvent) {
  if (event.isComposing) return
  event.preventDefault()
  commitTags(field)
}

function validateForm() {
  const { name, description, match_status_codes, match_err_types, match_phases, match_message_pattern } = form.value
  if (!name.trim() || name.trim().length > 100) return t('admin.settings.alertErrorClassifiers.validation.name')
  if (description.length > 500) return t('admin.settings.alertErrorClassifiers.validation.description')
  if (match_status_codes.some(code => !statusCodePattern.test(code))) {
    return t('admin.settings.alertErrorClassifiers.validation.statusCode')
  }
  if (!match_message_pattern.trim() && !match_status_codes.length && !match_err_types.length && !match_phases.length) {
    return t('admin.settings.alertErrorClassifiers.validation.conditions')
  }
  return ''
}

function saveRule() {
  for (const { key } of tagFields.value) commitTags(key)
  formError.value = validateForm()
  if (formError.value) return
  const input: AlertErrorClassifierInput = {
    ...form.value,
    name: form.value.name.trim(),
    match_message_pattern: form.value.match_message_pattern.trim() ? form.value.match_message_pattern : '',
    match_status_codes: form.value.match_status_codes.map(Number)
  }
  return mutate(async () => {
    if (editingId.value !== null) {
      await updateRule(editingId.value, input)
    } else {
      const { classifier } = await api.createClassifier(input)
      classifiers.value.push(classifier)
    }
    editorVisible.value = false
    appStore.showSuccess(t('common.saved'))
  }, t('admin.settings.alertErrorClassifiers.saveFailed'))
}

function toggleRule(rule: AlertErrorClassifier, enabled: boolean) {
  return mutate(async () => {
    await updateRule(rule.id, { ...ruleInput(rule), enabled })
    appStore.showSuccess(t('common.saved'))
  }, t('admin.settings.alertErrorClassifiers.saveFailed'))
}

function moveRule(index: number, direction: -1 | 1) {
  const ids = classifiers.value.map(rule => rule.id)
  const target = index + direction
  if (target < 0 || target >= ids.length) return
  ids.splice(target, 0, ...ids.splice(index, 1))
  return mutate(async () => {
    classifiers.value = (await api.reorderClassifiers(ids)).classifiers
  }, t('admin.settings.alertErrorClassifiers.reorderFailed'))
}

function confirmDelete() {
  const target = deleteTarget.value
  deleteTarget.value = null
  if (!target) return
  return mutate(async () => {
    await api.deleteClassifier(target.id)
    classifiers.value = classifiers.value.filter(rule => rule.id !== target.id)
    appStore.showSuccess(t('common.deleted'))
  }, t('admin.settings.alertErrorClassifiers.deleteFailed'))
}

watch(sample, () => {
  testError.value = ''
  testResult.value = null
})

function testOnEnter(event: KeyboardEvent) {
  if (event.isComposing) return
  event.preventDefault()
  runTest()
}

async function runTest() {
  if (busy.value) return
  testResult.value = null
  testError.value = ''
  const code = sample.status_code.trim()
  if (code && !statusCodePattern.test(code)) {
    testError.value = t('admin.settings.alertErrorClassifiers.validation.statusCode')
    return
  }
  testing.value = true
  try {
    testResult.value = await api.testClassifier({
      err_type: sample.err_type.trim(),
      message: sample.message,
      status_code: Number(code),
      phase: sample.phase.trim()
    })
  } catch (error) {
    testError.value = extractApiErrorMessage(error, t('admin.settings.alertErrorClassifiers.testFailed'))
  } finally {
    testing.value = false
  }
}

onMounted(load)
</script>
