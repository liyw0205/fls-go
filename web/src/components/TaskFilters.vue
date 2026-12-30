<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { FolderKanban, RotateCcw, Search, X } from '@lucide/vue'
import type { TaskQuery } from '../models'
import CollectionPicker from './CollectionPicker.vue'
import { msg } from '../i18n'

const props = defineProps<{ modelValue: TaskQuery }>()
const emit = defineEmits<{ 'update:modelValue': [value: TaskQuery] }>()
const q = ref(props.modelValue.q)
const enabled = ref(props.modelValue.enabled)
const error = ref('')
const filterOpen = ref(false)
const encoder = new TextEncoder()
watch(() => props.modelValue, value => { q.value = value.q; enabled.value = value.enabled })

function submit() {
  const query = q.value.trim()
  if (encoder.encode(query).byteLength > 200) { error.value = msg('搜索词不能超过 200 字节。'); return }
  if (query.includes('\u0000')) { error.value = msg('搜索词包含无效字符。'); return }
  error.value = ''
  emit('update:modelValue', { ...props.modelValue, q: query, enabled: enabled.value, page: 1 })
}
function reset() {
  q.value = ''
  enabled.value = ''
  error.value = ''
  emit('update:modelValue', { ...props.modelValue, q: '', enabled: '', collectionId: '', page: 1 })
}
const filtered = computed(() => Boolean(props.modelValue.q) || Boolean(props.modelValue.enabled) || Boolean(props.modelValue.collectionId))
</script>

<template>
  <form class="task-filters-bar" role="search" @submit.prevent="submit">
    <div class="tf-search">
      <label class="sr-only" for="task-search">{{ msg('搜索任务') }}</label>
      <input id="task-search" v-model="q" type="search" maxlength="200" autocomplete="off" spellcheck="false" :placeholder="msg('搜索任务名称、备注…')" :aria-invalid="Boolean(error)" :aria-describedby="error ? 'task-search-error' : undefined" />
    </div>
    <label class="sr-only" for="task-enabled">{{ msg('启用状态') }}</label>
    <select id="task-enabled" v-model="enabled" :aria-label="msg('启用状态')" @change="submit"><option value="">{{ msg('全部状态') }}</option><option value="true">{{ msg('已启用') }}</option><option value="false">{{ msg('已停用') }}</option></select>
    <button type="button" class="icon-button filter-icon" :class="{ 'has-filter': Boolean(modelValue.collectionId) }" :title="msg('按合集筛选')" :aria-label="msg('打开合集筛选')" aria-haspopup="dialog" :aria-expanded="filterOpen" @click="filterOpen = true"><FolderKanban :size="18" aria-hidden="true" /></button>
    <button type="submit" class="icon-button" :title="msg('搜索')"><Search :size="18" aria-hidden="true" /><span class="sr-only">{{ msg('搜索') }}</span></button>
    <button v-if="filtered" type="button" class="icon-button" :title="msg('清除筛选')" :aria-label="msg('清除筛选')" @click="reset"><RotateCcw :size="17" aria-hidden="true" /><span class="sr-only">{{ msg('清除筛选') }}</span></button>
    <p v-if="error" id="task-search-error" class="filter-error" role="alert">{{ error }}</p>
  </form>

  <Teleport to="body">
    <div v-if="filterOpen" class="tf-overlay" style="z-index: 200" @click.self="filterOpen = false" @keydown.esc.prevent.stop="filterOpen = false">
      <section class="dialog-card tf-card" role="dialog" aria-modal="true" :aria-label="msg('筛选合集')">
        <header class="dialog-heading">
          <div><p class="dialog-kicker">{{ msg('任务筛选') }}</p><h2 class="title-2">{{ msg('按合集筛选') }}</h2></div>
          <button type="button" class="icon-button" :aria-label="msg('关闭合集筛选')" :title="msg('关闭')" @click="filterOpen = false"><X :size="18" aria-hidden="true" /></button>
        </header>
        <div class="dialog-body">
          <CollectionPicker :model-value="modelValue.collectionId ?? ''" :label="msg('筛选合集')" @update:model-value="emit('update:modelValue', { ...modelValue, collectionId: $event, page: 1 })" />
        </div>
        <div class="dialog-actions">
          <button v-if="modelValue.collectionId" type="button" class="button-sm" @click="emit('update:modelValue', { ...modelValue, collectionId: '', page: 1 })">{{ msg('清除合集筛选') }}</button>
          <button type="button" class="button-sm primary-button" @click="filterOpen = false">{{ msg('完成') }}</button>
        </div>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.task-filters-bar { display: flex; align-items: center; gap: 6px; margin-bottom: 14px; min-width: 0; }
.tf-search { flex: 1; min-width: 0; }
.tf-search input { width: 100%; min-height: 40px; height: 40px; padding: 6px 12px; border: 1px solid var(--line-strong); border-radius: 10px; background: var(--surface); font-size: 13px; }
.task-filters-bar select { flex: 0 0 auto; width: auto; min-height: 40px; height: 40px; font-size: 13px; }
.task-filters-bar .icon-button { width: 40px; min-width: 40px; height: 40px; border-color: var(--line); background: var(--surface); }
.task-filters-bar .icon-button.has-filter { background: var(--primary-wash); border-color: #c5cafa; }
.filter-error { flex-basis: 100%; margin: 0; font-size: 12px; color: var(--danger); }
@media (max-width: 480px) { .task-filters-bar select { max-width: 108px; } }
</style>
