<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Search } from '@lucide/vue'
import type { TaskQuery } from '../models'
import CollectionPicker from './CollectionPicker.vue'

const props = defineProps<{ modelValue: TaskQuery }>()
const emit = defineEmits<{ 'update:modelValue': [value: TaskQuery] }>()
const q = ref(props.modelValue.q)
const enabled = ref(props.modelValue.enabled)
const error = ref('')
const encoder = new TextEncoder()
watch(() => props.modelValue, value => { q.value = value.q; enabled.value = value.enabled })

function submit() {
  const query = q.value.trim()
  if (encoder.encode(query).byteLength > 200) { error.value = '搜索词不能超过 200 字节。'; return }
  if (query.includes('\u0000')) { error.value = '搜索词包含无效字符。'; return }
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
  <form class="task-filters" role="search" @submit.prevent="submit">
    <div class="field task-search"><label for="task-search">搜索任务</label><input id="task-search" v-model="q" type="search" maxlength="200" autocomplete="off" spellcheck="false" :aria-invalid="Boolean(error)" :aria-describedby="error ? 'task-search-error' : undefined" /></div>
    <div class="field task-enabled"><label for="task-enabled">启用状态</label><select id="task-enabled" v-model="enabled" @change="submit"><option value="">全部</option><option value="true">已启用</option><option value="false">已停用</option></select></div>
    <CollectionPicker :model-value="modelValue.collectionId ?? ''" label="筛选合集" @update:model-value="emit('update:modelValue', { ...modelValue, collectionId: $event, page: 1 })" />
    <button type="submit" class="button-sm"><Search :size="18" aria-hidden="true" />搜索</button>
    <button v-if="filtered" type="button" class="button-sm reset-filters" @click="reset">清除筛选</button>
    <p v-if="error" id="task-search-error" class="filter-error" role="alert">{{ error }}</p>
  </form>
</template>

<style scoped>
.task-filters { display: flex; flex-wrap: wrap; align-items: flex-end; gap: 12px; margin-bottom: 20px; padding: 16px 18px; border: 1px solid var(--line); border-radius: 14px; background: var(--surface); box-shadow: 0 1px 2px rgba(24, 32, 45, .04); }
.field { margin: 0; }
.task-search { flex: 1 1 240px; }
.task-enabled { flex: 0 1 160px; }
.task-filters > button { flex-shrink: 0; }
.task-filters > .reset-filters { margin-left: auto; }
.filter-error { flex-basis: 100%; margin: 0; color: #a0263b; font-size: 14px; line-height: 20px; }
@media (max-width: 480px) {
  .task-filters { display: flex; }
  .task-search, .task-enabled { flex-basis: 100%; }
  .task-filters > .reset-filters { margin-left: auto; }
}
</style>
