<script setup lang="ts">
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue'
import { ChevronLeft, ChevronRight, Search, X } from '@lucide/vue'
import { ApiError } from '../api'
import { getCollection, listCollections, type CollectionPage } from '../collections'
import { useSessionStore } from '../session'

const props = withDefaults(defineProps<{ modelValue: string; label?: string; disabled?: boolean }>(), { label: '选择合集', disabled: false })
const emit = defineEmits<{ 'update:modelValue': [id: string] }>()
const session = useSessionStore()
const id = useId()
const opened = ref(false)
const q = ref('')
const page = ref(1)
const result = ref<CollectionPage | null>(null)
const selectedName = ref('')
const loading = ref(false)
const error = ref('')
let controller: AbortController | null = null
let nameController: AbortController | null = null
let generation = 0
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
function stop() { generation++; controller?.abort(); nameController?.abort(); loading.value = false }
async function load(next = 1) {
  if (props.disabled || !session.authenticated) return
  controller?.abort()
  const epoch = ++generation
  const request = new AbortController()
  controller = request
  loading.value = true
  result.value = null
  error.value = ''
  page.value = next
  try {
    const value = await listCollections({ q: q.value, page: next, pageSize: 20 }, request.signal)
    if (epoch !== generation || request.signal.aborted) return
    const last = Math.max(1, Math.ceil(value.total / 20))
    if (next > last) { await load(last); return }
    if (value.total > 0 && value.items.length === 0) throw new ApiError('read_error')
    result.value = value
  } catch (cause) {
    if (epoch === generation && !request.signal.aborted) error.value = cause instanceof ApiError ? cause.message : '无法读取合集。'
  } finally { if (epoch === generation) loading.value = false }
}
function select(value: string, name = '') {
  selectedName.value = name
  opened.value = false
  emit('update:modelValue', value)
}
function toggle(event: Event) {
  opened.value = (event.target as HTMLDetailsElement).open
  if (opened.value) void load()
  else { controller?.abort(); generation++; loading.value = false }
}
watch([() => props.modelValue, () => session.instanceId, () => session.session], async () => {
  stop()
  selectedName.value = ''
  result.value = null
  error.value = ''
  const value = props.modelValue
  if (!value || !session.authenticated) return
  const request = new AbortController()
  nameController = request
  try {
    const collection = await getCollection(value, request.signal)
    if (!request.signal.aborted && props.modelValue === value) selectedName.value = collection.name
  } catch { /* Keep the selected ID visible even when its collection was deleted. */ }
}, { immediate: true, flush: 'sync' })
watch(() => props.disabled, value => { if (value) { stop(); opened.value = false } })
onBeforeUnmount(stop)
</script>

<template>
  <details class="collection-picker" :open="opened" @toggle="toggle">
    <summary class="body-6" :aria-disabled="disabled" @click="disabled && $event.preventDefault()">{{ label }}：{{ selectedName || modelValue || '未选择' }}</summary>
    <fieldset :disabled="disabled" class="picker-content">
      <div class="picker-search field"><label :for="`${id}-search`">搜索合集</label><div><input :id="`${id}-search`" v-model="q" type="search" autocomplete="off" @keydown.enter.prevent="load()" /><button type="button" class="icon-button" title="搜索合集" aria-label="搜索合集" :disabled="loading" @click="load()"><Search aria-hidden="true" /></button></div></div>
      <p v-if="loading" class="body-6" role="status">正在读取合集</p>
      <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
      <button v-if="error" type="button" class="button-sm" @click="load(page)">重试</button>
      <ul v-if="result" class="picker-list" :aria-label="label">
        <li v-for="collection in result.items" :key="collection.id"><label class="body-6"><input type="radio" :name="id" :checked="modelValue === collection.id" @change="select(collection.id, collection.name)" /><span>{{ collection.name }}</span><span>{{ collection.task_count }} 项</span></label></li>
      </ul>
      <p v-if="result && !result.total" class="body-6">没有符合条件的合集</p>
      <div v-if="result" class="picker-pagination body-6"><span>共 {{ result.total }} 项，第 {{ page }} / {{ pages }} 页</span><button type="button" class="icon-button" title="上一页合集" aria-label="上一页合集" :disabled="loading || page <= 1" @click="load(page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" title="下一页合集" aria-label="下一页合集" :disabled="loading || page >= pages" @click="load(page + 1)"><ChevronRight aria-hidden="true" /></button></div>
      <button v-if="modelValue" type="button" class="button-sm" @click="select('')"><X aria-hidden="true" />清除合集</button>
    </fieldset>
  </details>
</template>

<style scoped>
.collection-picker { min-width: 0; flex: 1 1 240px; max-width: 100%; }
summary { min-height: 44px; padding: 12px; cursor: pointer; border: 1px solid #cfd2d8; border-radius: 4px; background: #fff; overflow-wrap: anywhere; }
summary[aria-disabled="true"] { opacity: .6; cursor: default; }
.picker-content { min-width: 0; margin: 8px 0 0; padding: 12px; border: 1px solid #dfe2e7; border-radius: 4px; }
.picker-search { margin-bottom: 12px; }
.picker-search > div, .picker-pagination { display: flex; align-items: center; gap: 8px; }
.picker-search input { flex: 1; width: 0; }
.picker-list { list-style: none; margin: 0; padding: 0; }
.picker-list label { display: flex; align-items: center; gap: 12px; min-height: 44px; cursor: pointer; }
.picker-list label span:first-of-type { min-width: 0; flex: 1; overflow-wrap: anywhere; }
.picker-list label span:last-child { flex-shrink: 0; color: #60646c; }
.picker-pagination { flex-wrap: wrap; margin: 12px 0; }
.picker-pagination > span { min-width: 0; flex: 1; }
input[type="radio"] { accent-color: #057a65; }
</style>
