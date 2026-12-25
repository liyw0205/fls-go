<script setup lang="ts">
import { X } from '@lucide/vue'

const props = withDefaults(defineProps<{
  title: string
  kicker?: string
  label?: string
  wide?: boolean
  closeLabel?: string
  closeDisabled?: boolean
  zIndex?: number
}>(), { closeLabel: '关闭', zIndex: 160 })
const emit = defineEmits<{ close: [] }>()

function onKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape' || props.closeDisabled) return
  event.preventDefault()
  event.stopPropagation()
  emit('close')
}
</script>

<template>
  <Teleport to="body">
    <div class="dialog-overlay" :style="{ zIndex: String(zIndex) }" @click.self="!closeDisabled && emit('close')" @keydown="onKeydown">
      <section class="dialog-card" :class="{ wide }" role="dialog" aria-modal="true" :aria-label="label || title">
        <header class="dialog-heading">
          <div><p v-if="kicker" class="dialog-kicker">{{ kicker }}</p><h2 class="title-2">{{ title }}</h2></div>
          <button type="button" class="icon-button" :aria-label="closeLabel || `关闭${label || title}`" :title="closeLabel || `关闭${label || title}`" :disabled="closeDisabled" @click="emit('close')"><X :size="18" aria-hidden="true" /></button>
        </header>
        <div class="dialog-body modal-card-body">
          <slot />
        </div>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.modal-card-body { display: block; padding-bottom: 4px; }
.modal-card-body > :deep(:first-child) { margin-top: 0; border-top: 0; padding-top: 0; }
</style>
