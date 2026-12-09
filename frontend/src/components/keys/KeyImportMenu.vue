<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'

export type KeyImportTarget = 'ccs' | 'magpie'

const props = defineProps<{
  showCcs: boolean
  showMagpie: boolean
}>()

const emit = defineEmits<{
  (e: 'select', target: KeyImportTarget): void
}>()

const { t } = useI18n()

const open = ref(false)
const triggerRef = ref<HTMLElement | null>(null)
const menuRef = ref<HTMLElement | null>(null)
const menuStyle = ref<Record<string, string>>({ top: '0px', left: '0px' })

const options = computed(() => {
  const items: Array<{ target: KeyImportTarget; label: string; desc: string }> = []
  if (props.showCcs) {
    items.push({ target: 'ccs', label: t('keys.importMenu.ccs'), desc: t('keys.importMenu.ccsDesc') })
  }
  if (props.showMagpie) {
    items.push({ target: 'magpie', label: t('keys.importMenu.magpie'), desc: t('keys.importMenu.magpieDesc') })
  }
  return items
})

// 菜单与按钮之间留一点空隙；离开按钮后稍等再关，让指针能移进菜单。
const MENU_GAP = 4
const VIEWPORT_PADDING = 8
const CLOSE_DELAY_MS = 120
let closeTimer: number | undefined

function clearCloseTimer() {
  if (closeTimer !== undefined) {
    window.clearTimeout(closeTimer)
    closeTimer = undefined
  }
}

function updatePosition() {
  const trigger = triggerRef.value
  if (!trigger) return
  const rect = trigger.getBoundingClientRect()
  const menu = menuRef.value
  const menuWidth = menu?.offsetWidth ?? 0
  const menuHeight = menu?.offsetHeight ?? 0

  let left = rect.left + rect.width / 2 - menuWidth / 2
  left = Math.max(VIEWPORT_PADDING, Math.min(left, window.innerWidth - menuWidth - VIEWPORT_PADDING))

  // 下方放不下时翻到按钮上方（表格最后几行）。
  let top = rect.bottom + MENU_GAP
  if (top + menuHeight > window.innerHeight - VIEWPORT_PADDING && rect.top - MENU_GAP - menuHeight >= VIEWPORT_PADDING) {
    top = rect.top - MENU_GAP - menuHeight
  }
  menuStyle.value = { top: `${top}px`, left: `${left}px` }
}

// 触屏没有悬浮：点按钮也能打开，点菜单外关闭。点击只打开不切换，因为触屏点按会先
// 触发模拟的 mouseenter，切换会把刚打开的菜单立刻关掉。
function onDocumentPointerDown(event: PointerEvent) {
  const target = event.target
  if (!(target instanceof Node)) return
  if (triggerRef.value?.contains(target) || menuRef.value?.contains(target)) return
  hide()
}

function show() {
  clearCloseTimer()
  if (open.value) return
  open.value = true
  window.addEventListener('scroll', hide, true)
  window.addEventListener('resize', hide)
  document.addEventListener('pointerdown', onDocumentPointerDown, true)
  nextTick(updatePosition)
}

function hide() {
  clearCloseTimer()
  open.value = false
  window.removeEventListener('scroll', hide, true)
  window.removeEventListener('resize', hide)
  document.removeEventListener('pointerdown', onDocumentPointerDown, true)
}

function scheduleHide() {
  clearCloseTimer()
  closeTimer = window.setTimeout(hide, CLOSE_DELAY_MS)
}

function select(target: KeyImportTarget) {
  hide()
  emit('select', target)
}

onBeforeUnmount(hide)
</script>

<template>
  <div
    v-if="options.length > 0"
    ref="triggerRef"
    class="relative"
    @mouseenter="show"
    @mouseleave="scheduleHide"
    @keydown.escape="hide"
  >
    <button
      type="button"
      data-test="key-import-trigger"
      aria-haspopup="menu"
      :aria-expanded="open"
      :class="[
        'flex flex-col items-center gap-0.5 rounded-lg p-1.5 transition-colors hover:bg-blue-50 hover:text-blue-600 dark:hover:bg-blue-900/20 dark:hover:text-blue-400',
        open ? 'bg-blue-50 text-blue-600 dark:bg-blue-900/20 dark:text-blue-400' : 'text-gray-500'
      ]"
      @click="show"
    >
      <Icon name="upload" size="sm" />
      <span class="flex items-center text-xs">
        {{ t('keys.importMenu.trigger') }}
        <Icon name="chevronDown" size="xs" class="ml-0.5" />
      </span>
    </button>

    <Teleport to="body">
      <div
        v-if="open"
        ref="menuRef"
        role="menu"
        data-test="key-import-menu"
        class="fixed z-[9999] w-56 rounded-xl bg-white py-1 shadow-lg ring-1 ring-black/5 dark:bg-dark-800 dark:ring-white/10"
        :style="menuStyle"
        @mouseenter="clearCloseTimer"
        @mouseleave="scheduleHide"
      >
        <button
          v-for="option in options"
          :key="option.target"
          type="button"
          role="menuitem"
          :data-test="`key-import-${option.target}`"
          class="flex w-full flex-col items-start px-3 py-2 text-left hover:bg-gray-100 dark:hover:bg-dark-700"
          @click="select(option.target)"
        >
          <span class="text-sm font-medium text-gray-800 dark:text-gray-100">{{ option.label }}</span>
          <span class="text-xs text-gray-500 dark:text-dark-400">{{ option.desc }}</span>
        </button>
      </div>
    </Teleport>
  </div>
</template>
