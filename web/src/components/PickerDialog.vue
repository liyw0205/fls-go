<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { X } from '@lucide/vue'
import { useDialogLayer } from './dialog-focus'

// 选择类控件统一使用的浮窗：卡片里只留一行触发按钮，搜索/分页/选择
// 放进叠加层，避免在表单中间撑出一大段内容把后续字段挤走。
const props = withDefaults(defineProps<{
  label: string
  summary: string
  title: string
  selected?: boolean
  disabled?: boolean
  wide?: boolean
}>(), { disabled: false, wide: false, selected: false })
const emit = defineEmits<{ open: []; close: [] }>()

const opened = ref(false)
const trigger = ref<HTMLButtonElement | null>(null)
const closeLabel = () => `关闭${props.title}`
const dialogLayer = useDialogLayer(() => close())

function listener(event: KeyboardEvent) {
  if (event.key === 'Escape') close()
}

function open(): void {
  if (props.disabled) return
  opened.value = true
  window.addEventListener('keydown', listener)
  emit('open')
}

function close(): void {
  if (!opened.value) return
  opened.value = false
  window.removeEventListener('keydown', listener)
  trigger.value?.focus()
  emit('close')
}

onBeforeUnmount(() => window.removeEventListener('keydown', listener))
defineExpose({ close, opened })
</script>

<template>
  <div class="picker-dialog">
    <button ref="trigger" type="button" class="picker-trigger body-6" :class="{ 'has-value': Boolean(selected) }" aria-haspopup="dialog" :aria-expanded="opened" :aria-label="`${label}：${summary}`" :disabled="disabled" @click="open">
      <span class="picker-trigger-label">{{ label }}</span>
      <span class="picker-trigger-value">{{ summary }}</span>
      <span class="picker-trigger-caret" aria-hidden="true">›</span>
    </button>
    <Teleport to="body">
      <div v-if="opened" class="dialog-overlay" style="z-index: 200" @click.self="close">
        <section :ref="dialogLayer.dialog" class="dialog-card" :class="{ wide }" role="dialog" aria-modal="true" :aria-label="title" @keydown="dialogLayer.keydown">
          <header class="dialog-heading">
            <div><p v-if="label !== title" class="dialog-kicker">{{ label }}</p><h2 class="title-2">{{ title }}</h2></div>
            <button type="button" class="icon-button" :aria-label="closeLabel()" :title="closeLabel()" @click="close"><X :size="18" aria-hidden="true" /></button>
          </header>
          <div class="dialog-body"><slot /></div>
          <div class="dialog-actions"><button type="button" class="button-sm" @click="close">关闭</button></div>
        </section>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.picker-dialog { min-width: 0; max-width: 100%; }
.picker-trigger { display: flex; align-items: center; justify-content: space-between; gap: 10px; width: 100%; min-height: 44px; padding: 10px 12px; text-align: left; cursor: pointer; border: 1px solid var(--line-strong); border-radius: 10px; background: var(--surface); color: var(--ink); overflow-wrap: anywhere; box-shadow: none; }
.picker-trigger:hover:not(:disabled) { border-color: #aeb9d4; background: #fafbff; }
.picker-trigger:disabled { opacity: .6; cursor: default; }
.picker-trigger-label { flex: 0 0 auto; font-weight: 600; }
.picker-trigger-value { flex: 1 1 auto; min-width: 0; text-align: right; color: var(--muted); overflow-wrap: anywhere; }
.picker-trigger-caret { flex: 0 0 auto; color: var(--muted); font-size: 18px; line-height: 1; }
@media (max-width: 480px) {
  .picker-trigger { align-items: flex-start; flex-direction: column; gap: 4px; }
  .picker-trigger-value { text-align: left; }
  .picker-trigger-caret { position: absolute; transform: translateY(2px); }
}
</style>
