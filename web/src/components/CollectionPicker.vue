<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue'
import { ChevronLeft, ChevronRight, Search, X } from '@lucide/vue'
import PickerDialog from './PickerDialog.vue'
import { ApiError } from '../api'
import { getCollection, listCollections, type CollectionPage } from '../collections'
import { useSessionStore } from '../session'

const props = withDefaults(defineProps<{ modelValue: string; label?: string; disabled?: boolean }>(), { disabled: false })
const pickerLabel = computed(() => props.label ?? msg('选择合集'))
const emit = defineEmits<{ 'update:modelValue': [id: string] }>()
const session = useSessionStore()
const id = useId()
const dialog = ref<InstanceType<typeof PickerDialog> | null>(null)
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
    if (epoch === generation && !request.signal.aborted) error.value = cause instanceof ApiError ? cause.message : '无法加载合集。'
  } finally { if (epoch === generation) loading.value = false }
}
function select(value: string, name = '') {
  selectedName.value = name
  dialog.value?.close()
  emit('update:modelValue', value)
}
function onOpen() { void load() }
function onClose() { controller?.abort(); generation++; loading.value = false; q.value = '' }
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
watch(() => props.disabled, value => { if (value) stop() })
onBeforeUnmount(stop)
</script>

<template>
  <div class="collection-picker">
    <PickerDialog ref="dialog" :label="pickerLabel" :summary="selectedName || modelValue || msg('未选择')" :title="pickerLabel" :selected="Boolean(modelValue)" :disabled="disabled" @open="onOpen" @close="onClose">
      <fieldset :disabled="disabled" class="picker-content">
        <div class="picker-search field"><label :for="`${id}-search`">{{ msg('搜索合集') }}</label><div><input :id="`${id}-search`" v-model="q" type="search" autocomplete="off" @keydown.enter.prevent="load()" /><button type="button" class="icon-button" :title="msg('搜索合集')" :aria-label="msg('搜索合集')" :disabled="loading" @click="load()"><Search aria-hidden="true" /></button></div></div>
        <p v-if="loading" class="body-6" role="status">{{ msg('正在加载合集') }}</p>
        <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
        <button v-if="error" type="button" class="button-sm" @click="load(page)">{{ msg('重试') }}</button>
        <ul v-if="result" class="picker-list" :aria-label="pickerLabel">
          <li v-for="collection in result.items" :key="collection.id"><label class="body-6"><input type="radio" :name="id" :checked="modelValue === collection.id" @change="select(collection.id, collection.name)" /><span>{{ collection.name }}</span><span>{{ msg('{count} 项', { count: collection.task_count }) }}</span></label></li>
        </ul>
        <p v-if="result && !result.total" class="body-6">{{ msg('没有符合条件的合集') }}</p>
        <div v-if="result" class="picker-pagination body-6"><span>{{ msg('共 {total} 项，第 {page} / {pages} 页', { total: result.total, page, pages }) }}</span><button type="button" class="icon-button" :title="msg('上一页合集')" :aria-label="msg('上一页合集')" :disabled="loading || page <= 1" @click="load(page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" :title="msg('下一页合集')" :aria-label="msg('下一页合集')" :disabled="loading || page >= pages" @click="load(page + 1)"><ChevronRight aria-hidden="true" /></button></div>
        <button v-if="modelValue" type="button" class="button-sm" @click="select('')"><X aria-hidden="true" />{{ msg('清除合集') }}</button>
      </fieldset>
    </PickerDialog>
  </div>
</template>

<style scoped>
.collection-picker { min-width: 0; flex: 1 1 240px; max-width: 100%; }
.picker-content { min-width: 0; margin: 0; padding: 0; border: 0; overflow-wrap: anywhere; }
.picker-search { margin-bottom: 12px; }
.picker-search > div, .picker-pagination { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.picker-search input { flex: 1; min-width: 0; }
.picker-pagination > span { min-width: 0; flex: 1; }
.picker-list { list-style: none; margin: 0; padding: 0; }
.picker-list label { display: flex; align-items: center; gap: 12px; min-height: 44px; cursor: pointer; }
.picker-list label span:first-of-type { min-width: 0; flex: 1; overflow-wrap: anywhere; }
.picker-list label span:last-child { flex-shrink: 0; color: #60646c; }
.picker-pagination { flex-wrap: wrap; margin: 12px 0; }
input[type="radio"] { accent-color: #057a65; }
</style>
