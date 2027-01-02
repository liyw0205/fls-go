<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onMounted, ref, useId, watch } from 'vue'
import { Activity, ChevronLeft, ChevronRight, Search, X } from '@lucide/vue'
import PickerDialog from './PickerDialog.vue'
import { cachedProxyBindings, cachedProxyId, cachedProxyItemsRef, ensureProxyCache, saveCachedBinding } from '../service-proxy-cache'
import { proxyLatencyState, testProxyLatency } from '../proxy-latency'
import { testUpdateSource } from '../panel-update'
import { useSessionStore } from '../session'
import type { ProxyConfig } from '../proxies'

export interface BuiltinAccel { id: string; name: string; base: string }

const builtinSources = computed<BuiltinAccel[]>(() => [
  { id: 'builtin:gh-proxy', name: msg('{host} 加速', { host: 'gh-proxy.com' }), base: 'https://gh-proxy.com/' },
  { id: 'builtin:ghfast', name: msg('{host} 加速', { host: 'ghfast.top' }), base: 'https://ghfast.top/' },
  { id: 'builtin:ghproxy-net', name: msg('{host} 加速', { host: 'ghproxy.net' }), base: 'https://ghproxy.net/' },
  { id: 'builtin:ghproxy-icu', name: msg('{host} 加速', { host: 'ghproxy.icu' }), base: 'https://ghproxy.icu/' },
])

const props = defineProps<{ scope: 'panel_update' | 'online_scripts' | string; label?: string; hint?: string; modal?: boolean; modelValue?: string }>()
const emit = defineEmits<{ 'update:modelValue': [value: string]; saved: [value: string] }>()
const session = useSessionStore()
const controlled = computed(() => props.modelValue !== undefined)
const uid = useId()
const dialog = ref<InstanceType<typeof PickerDialog> | null>(null)
const loaded = ref(false)
const selected = ref(props.modelValue ?? cachedProxyId(props.scope))
const q = ref('')
const page = ref(1)
const pageSize = 10
const loading = ref(false)
const saving = ref(false)
const status = ref('')
const error = ref('')
const testingId = ref('')
const builtinLatency = ref<Record<string, { text: string; ok: boolean }>>({})

const proxies = computed(() => cachedProxyItemsRef.value.filter(x => x.type !== 'github'))
const keyword = computed(() => q.value.trim().toLowerCase())
const matchedBuiltins = computed(() => builtinSources.value.filter(b => !keyword.value || b.name.toLowerCase().includes(keyword.value) || b.base.toLowerCase().includes(keyword.value)))
const matchedProxies = computed(() => proxies.value.filter(p => !keyword.value || p.name.toLowerCase().includes(keyword.value) || p.type.toLowerCase().includes(keyword.value)))
const pages = computed(() => Math.max(1, Math.ceil(matchedProxies.value.length / pageSize)))
const visibleProxies = computed(() => matchedProxies.value.slice((page.value - 1) * pageSize, page.value * pageSize))
const selectedBuiltin = computed(() => builtinSources.value.find(b => b.id === selected.value) || null)
const selectedProxy = computed(() => proxies.value.find(p => p.id === selected.value) || null)
const selectedLabel = computed(() => selectedBuiltin.value?.name || selectedProxy.value?.name || (selected.value ? msg('已选加速源') : msg('直连（默认）')))
const summary = computed(() => saving.value ? msg('保存中…') : selectedLabel.value)

watch(() => props.modelValue, value => { if (value !== undefined) selected.value = value })
watch(() => cachedProxyBindings.value[props.scope], value => {
  if (!controlled.value && !saving.value) selected.value = value || ''
})
onMounted(() => { if (!controlled.value) void refreshData() })

async function refreshData() {
  loading.value = true
  error.value = ''
  try {
    await ensureProxyCache()
    if (!controlled.value) selected.value = cachedProxyId(props.scope)
    loaded.value = true
  } catch (err) {
    error.value = err instanceof Error ? err.message : '加载代理失败'
  } finally {
    loading.value = false
  }
}
function onOpen() { void refreshData() }

async function choose(id: string) {
  const scope = props.scope
  const previous = selected.value
  selected.value = id
  dialog.value?.close()
  if (document.activeElement instanceof HTMLElement) document.activeElement.blur()
  if (controlled.value) {
    error.value = ''
    emit('update:modelValue', id)
    return
  }
  saving.value = true
  error.value = ''
  status.value = ''
  try {
    await saveCachedBinding(scope, id)
    status.value = id ? '已保存并立即生效' : '已切换为直连'
    emit('saved', id)
  } catch (err) {
    selected.value = previous
    error.value = err instanceof Error ? err.message : '保存失败'
  } finally {
    saving.value = false
  }
}

async function measureBuiltin(b: BuiltinAccel, event?: Event) {
  event?.preventDefault()
  event?.stopPropagation()
  if (testingId.value) return
  testingId.value = b.id
  try {
    const result = await testUpdateSource(b.id.slice('builtin:'.length))
    builtinLatency.value = { ...builtinLatency.value, [b.id]: result.ok ? { text: `${result.latency_ms} ms`, ok: true } : { text: '超时/失败', ok: false } }
  } catch {
    builtinLatency.value = { ...builtinLatency.value, [b.id]: { text: '测速失败', ok: false } }
  } finally {
    testingId.value = ''
  }
}
function measureProxy(proxy: ProxyConfig, event: Event) {
  event.preventDefault()
  event.stopPropagation()
  void testProxyLatency(proxy, session)
}
</script>

<template>
  <div class="proxy-scope-wrap accel-select-wrap">
    <PickerDialog ref="dialog" :label="label || msg('下载源/代理')" :summary="summary" :title="msg('选择加速源或代理')" wide @open="onOpen">
      <fieldset class="accel-content" :disabled="saving">
              <div class="field">
                <label :for="`${uid}-search`">{{ msg('搜索加速源或代理') }}</label>
                <div class="picker-row">
                  <input :id="`${uid}-search`" v-model="q" type="search" :placeholder="msg('名称、加速地址或类型')" @input="page = 1" @keydown.enter.prevent />
                  <button type="button" class="icon-button" :title="msg('清空搜索')" :aria-label="msg('清空搜索')" @click="q = ''; page = 1"><Search aria-hidden="true" :size="16" /></button>
                </div>
              </div>
              <p v-if="loading" class="body-6" role="status">{{ msg('正在加载代理列表…') }}</p>
              <label class="direct-option body-6"><input type="radio" :name="uid" :checked="selected === ''" @change="choose('')" /><span>{{ msg('直连（不使用代理或加速源）') }}</span></label>

              <h3 v-if="matchedBuiltins.length" class="accel-group-title">{{ msg('内置 GitHub 加速源') }}</h3>
              <ul class="picker-list accel-list">
                <li v-for="b in matchedBuiltins" :key="b.id" class="proxy-option-row">
                  <label class="body-6 proxy-option-label">
                    <input type="radio" :name="uid" :checked="selected === b.id" @change="choose(b.id)" />
                    <span class="p-name">{{ b.name }}<small class="p-sub mono">{{ b.base }}</small></span>
                    <span class="p-latency" :class="{ ok: builtinLatency[b.id]?.ok === true, bad: builtinLatency[b.id]?.ok === false }">{{ msg(builtinLatency[b.id]?.text || '') }}</span>
                  </label>
                  <button type="button" class="icon-button proxy-latency-btn" :title="msg('测速 {name}', { name: b.name })" :aria-label="msg('测速 {name}', { name: b.name })" :disabled="Boolean(testingId)" @click="measureBuiltin(b, $event)">
                    <Activity :size="16" :class="{ spin: testingId === b.id }" aria-hidden="true" />
                  </button>
                </li>
              </ul>

              <h3 v-if="matchedProxies.length || !keyword" class="accel-group-title">{{ msg('网络代理（代理列表）') }}</h3>
              <ul class="picker-list accel-list">
                <li v-for="proxy in visibleProxies" :key="proxy.id" class="proxy-option-row">
                  <label class="body-6 proxy-option-label">
                    <input type="radio" :name="uid" :checked="selected === proxy.id" :disabled="!proxy.enabled" @change="choose(proxy.id)" />
                    <span class="p-name">{{ proxy.name }}<small class="p-sub mono">{{ proxy.type.toUpperCase() }} · {{ proxy.host }}:{{ proxy.port }}</small></span>
                    <span class="p-latency" :class="{ ok: proxyLatencyState(proxy.id).ok === true, bad: proxyLatencyState(proxy.id).ok === false }">{{ proxyLatencyState(proxy.id).text || '' }}</span>
                  </label>
                  <button type="button" class="icon-button proxy-latency-btn" :title="msg('测试 {name} 连接延迟', { name: proxy.name })" :aria-label="msg('测试 {name} 连接延迟', { name: proxy.name })" :disabled="!proxy.enabled || proxyLatencyState(proxy.id).status === 'running'" @click="measureProxy(proxy, $event)">
                    <Activity :size="16" :class="{ spin: proxyLatencyState(proxy.id).status === 'running' }" aria-hidden="true" />
                  </button>
                </li>
              </ul>
              <p v-if="!matchedBuiltins.length && !matchedProxies.length" class="body-6">{{ msg('没有符合条件的加速源或代理') }}</p>
              <div v-if="matchedProxies.length" class="picker-row body-6 pager-row">
                <span>{{ msg('代理共 {total} 项，第 {page} / {pages} 页', { total: matchedProxies.length, page, pages }) }}</span>
                <button type="button" class="icon-button" :aria-label="msg('上一页代理')" :disabled="page <= 1" @click="page--"><ChevronLeft :size="18" /></button>
                <button type="button" class="icon-button" :aria-label="msg('下一页代理')" :disabled="page >= pages" @click="page++"><ChevronRight :size="18" /></button>
              </div>
        <button v-if="selected" type="button" class="button-sm clear-btn" @click="choose('')"><X :size="15" aria-hidden="true" />{{ msg('清除选择（直连）') }}</button>
      </fieldset>
    </PickerDialog>
    <p v-if="hint" class="caption-2 accel-hint">{{ hint }}</p>
    <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
    <p v-else-if="status" class="success body-6" role="status">{{ msg(status) }}</p>
  </div>
</template>

<style scoped>
.proxy-scope-wrap { min-width: 0; margin: 8px 0; max-width: 560px; }
.accel-content { min-width: 0; overflow-wrap: anywhere; }
.accel-hint { margin: 4px 0 0; color: #6b7280; }
.accel-content { min-width: 0; border: 0; padding: 0; margin: 0; }
.accel-group-title { margin: 14px 0 6px; font-size: 13px; font-weight: 600; color: var(--ink-soft); }
.picker-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.picker-row input { flex: 1; min-width: 0; }
.direct-option { display: flex; align-items: center; gap: 8px; min-height: 38px; margin-top: 4px; cursor: pointer; font-weight: 600; }
.picker-list { list-style: none; padding: 0; margin: 0; }
.accel-list { border: 1px solid var(--line); border-radius: 10px; overflow: hidden; }
.proxy-option-row { display: flex; align-items: center; gap: 4px; padding: 0 8px; border-bottom: 1px solid #f1f3f6; }
.proxy-option-row:last-child { border-bottom: 0; }
.proxy-option-label { flex: 1; min-width: 0; display: flex; align-items: center; gap: 8px; min-height: 44px; cursor: pointer; padding: 4px 0; }
.p-name { flex: 1; min-width: 0; display: grid; gap: 2px; overflow-wrap: anywhere; }
.p-sub { font-size: 11px; color: var(--muted); font-weight: 400; }
.p-latency { min-width: 52px; text-align: right; font-size: 12px; color: var(--muted); }
.p-latency.ok { color: #047857; font-weight: 600; }
.p-latency.bad { color: #b91c1c; }
.proxy-latency-btn { width: 34px; min-width: 34px; height: 34px; padding: 4px; flex-shrink: 0; }
.pager-row { margin-top: 10px; font-size: 12px; color: var(--muted); }
.clear-btn { margin-top: 12px; }
.spin { animation: accel-spin 1s linear infinite; }
@keyframes accel-spin { to { transform: rotate(360deg); } }
</style>

<style>
.accel-overlay { z-index: 200 !important; }
.accel-dialog { max-height: min(86dvh, 760px); }
</style>
