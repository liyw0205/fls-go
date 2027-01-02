<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue'
import { Activity, ChevronLeft, ChevronRight, Search, X } from '@lucide/vue'
import PickerDialog from './PickerDialog.vue'
import { getProxy, listProxies, type ProxyPage } from '../proxies'
import { useSessionStore } from '../session'
import { proxyLatencyState, testProxyLatency } from '../proxy-latency'

const props = withDefaults(defineProps<{ modelValue: string; disabled?: boolean; label?: string }>(), { label: '任务使用的代理' })
const emit = defineEmits<{ 'update:modelValue': [id: string] }>()
const session = useSessionStore()
const id = useId()
const dialog = ref<InstanceType<typeof PickerDialog> | null>(null)
const q = ref('')
const page = ref(1)
const result = ref<ProxyPage | null>(null)
const selectedName = ref('')
const loading = ref(false)
const error = ref('')
let controller: AbortController | null = null
let nameController: AbortController | null = null
let generation = 0
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
const summary = computed(() => props.modelValue ? selectedName.value || props.modelValue : msg('未设置（直连）'))
function stop() { generation++; controller?.abort(); loading.value = false }
async function load(next = 1) {
  if (props.disabled || !session.authenticated) return
  stop()
  const epoch = generation
  controller = new AbortController()
  const signal = controller.signal
  page.value = next
  loading.value = true
  result.value = null
  error.value = ''
  try {
    const value = await listProxies(next, q.value, signal)
    if (epoch !== generation || signal.aborted) return
    const last = Math.max(1, Math.ceil(value.total / 20))
    if (next > last) { await load(last); return }
    result.value = value
  } catch (cause) { if (epoch === generation && !signal.aborted) error.value = cause instanceof Error ? cause.message : '无法加载代理。' }
  finally { if (epoch === generation) loading.value = false }
}
function loadName() {
  nameController?.abort()
  selectedName.value = ''
  if (!props.modelValue || !session.authenticated) return
  const request = new AbortController()
  nameController = request
  getProxy(props.modelValue, request.signal).then(proxy => {
    if (!request.signal.aborted && props.modelValue === proxy.id) selectedName.value = proxy.name
  }).catch(() => { /* 名称只影响摘要显示，读不到时退回展示编号。 */ })
}
function select(value: string) { dialog.value?.close(); emit('update:modelValue', value) }
function onOpen() { void loadName(); void load() }
function onClose() { stop(); q.value = ''; error.value = '' }
watch(() => [session.instanceId, session.session], () => { stop(); nameController?.abort(); selectedName.value = ''; result.value = null; q.value = ''; error.value = '' })
watch(() => props.modelValue, loadName, { immediate: true })
watch(() => props.disabled, value => { if (value) stop() })
onBeforeUnmount(() => { stop(); nameController?.abort() })
</script>

<template>
  <div class="proxy-picker">
    <PickerDialog ref="dialog" :label="msg(label)" :summary="summary" :title="msg('选择代理')" :disabled="disabled" @open="onOpen" @close="onClose">
      <fieldset class="picker-content" :disabled="disabled">
        <div class="field"><label :for="`${id}-search`">{{ msg('搜索代理') }}</label><div class="picker-row"><input :id="`${id}-search`" v-model="q" type="search" @keydown.enter.prevent="load()" /><button type="button" class="icon-button" :title="msg('搜索代理')" :aria-label="msg('搜索代理')" :disabled="loading" @click="load()"><Search aria-hidden="true" /></button></div></div>
        <p v-if="loading" class="body-6" role="status">{{ msg('正在加载代理') }}</p>
        <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
        <button v-if="error" type="button" class="button-sm" @click="load(page)">{{ msg('重试') }}</button>
        <ul v-if="result" class="picker-list">
          <li v-for="proxy in result.items" :key="proxy.id" class="proxy-option-row">
            <label class="body-6 proxy-option-label"><input type="radio" :name="id" :checked="modelValue === proxy.id" :disabled="!proxy.enabled" @change="select(proxy.id)" /><span class="p-name">{{ proxy.name }}</span><span class="p-type">{{ proxy.type.toUpperCase() }}<template v-if="!proxy.enabled"> · {{ msg('已停用') }}</template></span></label>
            <span class="p-latency" :class="{ ok: proxyLatencyState(proxy.id).ok === true, bad: proxyLatencyState(proxy.id).ok === false }">{{ proxyLatencyState(proxy.id).text || '' }}</span>
            <button type="button" class="icon-button proxy-latency-btn" :title="msg('测试 {name} 连接延迟', { name: proxy.name })" :aria-label="msg('测试 {name} 连接延迟', { name: proxy.name })" :disabled="!proxy.enabled || proxyLatencyState(proxy.id).status === 'running'" @click.prevent.stop="testProxyLatency(proxy, session)"><Activity :size="16" aria-hidden="true" /></button>
          </li>
        </ul>
        <p v-if="result && !result.total" class="body-6">{{ msg('没有符合条件的代理') }}</p>
        <div v-if="result" class="picker-row body-6"><span>{{ msg('共 {count} 项，第 {page} / {pages} 页', { count: result.total, page, pages }) }}</span><button type="button" class="icon-button" :title="msg('上一页代理')" :aria-label="msg('上一页代理')" :disabled="loading || page <= 1" @click="load(page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" :title="msg('下一页代理')" :aria-label="msg('下一页代理')" :disabled="loading || page >= pages" @click="load(page + 1)"><ChevronRight aria-hidden="true" /></button></div>
        <button v-if="modelValue" type="button" class="button-sm" @click="select('')"><X aria-hidden="true" />{{ msg('清除代理') }}</button>
      </fieldset>
    </PickerDialog>
  </div>
</template>

<style scoped>
.proxy-picker { min-width: 0; max-width: 100%; overflow-wrap: anywhere; }
.picker-content { min-width: 0; padding: 0; margin: 0; border: 0; }
.picker-row, .picker-list label { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.picker-row > input { flex: 1; min-width: 0; }
.picker-row > span { flex: 1; min-width: 0; }
.picker-list { list-style: none; padding: 0; margin: 0 0 12px; }
.picker-list label { min-height: 44px; }
.picker-list label span { min-width: 0; overflow-wrap: anywhere; }
.picker-list label span:first-of-type { flex: 1; }
.proxy-option-row { display: flex; align-items: center; gap: 4px; border-bottom: 1px solid #f1f3f6; }
.proxy-option-label { flex: 1; min-width: 0; display: flex; align-items: center; gap: 8px; }
.p-latency { min-width: 44px; text-align: right; font-size: 12px; color: var(--muted); }
.p-latency.ok { color: #047857; font-weight: 600; }
.p-latency.bad { color: #b91c1c; }
.proxy-latency-btn { width: 32px; min-width: 32px; height: 32px; padding: 4px; }
</style>
