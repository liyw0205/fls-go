<script setup lang="ts">
import { computed, onMounted, ref, useId, watch } from 'vue'
import { Activity, ChevronLeft, ChevronRight, Search, X } from '@lucide/vue'
import { cachedProxyBindings, cachedProxyId, cachedProxyItemsRef, ensureProxyCache, saveCachedBinding } from '../service-proxy-cache'
import { proxyLatencyState, testProxyLatency } from '../proxy-latency'
import { useSessionStore } from '../session'

const session = useSessionStore()
function runLatency(proxy: Parameters<typeof testProxyLatency>[0], event: Event) {
  event.preventDefault(); event.stopPropagation()
  void testProxyLatency(proxy, session)
}

const props = defineProps<{ scope: string; label?: string; hint?: string; modal?: boolean; modelValue?: string }>()
const emit = defineEmits<{ 'update:modelValue': [value: string]; saved: [value: string] }>()
const controlled = computed(() => props.modelValue !== undefined)
const uid = useId()
const opened = ref(false)
const loaded = ref(false)
const selected = ref(props.modelValue ?? cachedProxyId(props.scope))
const q = ref('')
const page = ref(1)
const pageSize = 20
const loading = ref(false)
const saving = ref(false)
const status = ref('')
const error = ref('')

const allItems = computed(() => cachedProxyItemsRef.value.filter(x => x.type !== 'github'))
const filtered = computed(() => {
  const kw = q.value.trim().toLowerCase()
  return kw ? allItems.value.filter(p => p.name.toLowerCase().includes(kw) || p.type.toLowerCase().includes(kw)) : allItems.value
})
const pages = computed(() => Math.max(1, Math.ceil(filtered.value.length / pageSize)))
const visibleItems = computed(() => filtered.value.slice((page.value - 1) * pageSize, page.value * pageSize))
const selectedProxy = computed(() => allItems.value.find(p => p.id === selected.value) || null)
const summary = computed(() => saving.value ? '保存中…' : selectedProxy.value ? selectedProxy.value.name : selected.value ? '已选代理' : '未设置（直连）')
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

async function toggleOpen(e: Event) {
  const el = e.target as HTMLDetailsElement
  opened.value = el.open
  if (opened.value) {
    loading.value = true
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
}

async function openModal() {
  opened.value = true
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
function closeModal() { opened.value = false }

async function choose(id: string) {
  const scope = props.scope
  const previous = selected.value
  selected.value = id
  opened.value = false
  if (document.activeElement instanceof HTMLElement) document.activeElement.blur()
  if (controlled.value) {
    error.value = ''
    status.value = '已选择，保存渠道后生效'
    emit('update:modelValue', id)
    return
  }
  saving.value = true
  error.value = ''
  status.value = ''
  try {
    await saveCachedBinding(scope, id)
    status.value = id ? '已绑定代理，立即生效' : '已切换为直连'
    emit('saved', id)
  } catch (err) {
    selected.value = previous
    error.value = err instanceof Error ? err.message : '保存失败'
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div class="proxy-scope-wrap">
    <template v-if="modal">
      <button type="button" class="proxy-modal-trigger body-6" aria-haspopup="dialog" :aria-label="`${label || '使用代理'}：${summary}`" @click="openModal">{{ label || '使用代理' }}：{{ summary }}</button>
      <Teleport to="body">
        <div v-if="opened" class="dialog-overlay" style="z-index: 200" @click.self="closeModal">
          <section class="dialog-card" role="dialog" aria-modal="true" aria-labelledby="proxy-dialog-title">
            <header class="dialog-heading">
              <div><p class="dialog-kicker">{{ label || '使用代理' }}</p><h2 id="proxy-dialog-title" class="title-2">选择代理</h2></div>
              <button class="icon-button" type="button" aria-label="关闭代理选择" title="关闭代理选择" @click="closeModal"><X :size="18" aria-hidden="true" /></button>
            </header>
            <div class="dialog-body">
              <fieldset class="picker-content modal-content" :disabled="saving">
                <div class="field">
                  <label :for="`${uid}-search`">搜索代理</label>
                  <div class="picker-row">
                    <input :id="`${uid}-search`" v-model="q" type="search" placeholder="名称或类型" @input="page = 1" @keydown.enter.prevent />
                    <button type="button" class="icon-button" title="清空搜索" aria-label="清空搜索" @click="q = ''; page = 1"><Search aria-hidden="true" :size="16" /></button>
                  </div>
                </div>
                <p v-if="loading || !loaded" class="body-6" role="status">正在加载代理列表…</p>
                <template v-if="loaded">
                  <label class="direct-option body-6"><input type="radio" :name="uid" :checked="selected === ''" @change="choose('')" /><span>直连（不使用代理）</span></label>
                  <ul class="picker-list">
                    <li v-for="proxy in visibleItems" :key="proxy.id" class="proxy-option-row">
                      <label class="body-6 proxy-option-label">
                        <input type="radio" :name="uid" :checked="selected === proxy.id" :disabled="!proxy.enabled" @change="choose(proxy.id)" />
                        <span class="p-name">{{ proxy.name }}</span>
                        <span class="p-type">{{ proxy.type.toUpperCase() }}{{ proxy.enabled ? '' : ' · 已停用' }}</span>
                      </label>
                      <span class="p-latency" :class="{ ok: proxyLatencyState(proxy.id).ok === true, bad: proxyLatencyState(proxy.id).ok === false }">{{ proxyLatencyState(proxy.id).text || '' }}</span>
                      <button type="button" class="icon-button proxy-latency-btn" :title="`测试 ${proxy.name} 连接延迟`" :aria-label="`测试 ${proxy.name} 连接延迟`" :disabled="!proxy.enabled || proxyLatencyState(proxy.id).status === 'running'" @click="runLatency(proxy, $event)">
                        <Activity :size="16" :class="{ spin: proxyLatencyState(proxy.id).status === 'running' }" aria-hidden="true" />
                      </button>
                    </li>
                  </ul>
                  <p v-if="!filtered.length" class="body-6">没有符合条件的代理</p>
                  <div class="picker-row body-6"><span>共 {{ filtered.length }} 项，第 {{ page }} / {{ pages }} 页</span>
                    <button type="button" class="icon-button" aria-label="上一页代理" :disabled="page <= 1" @click="page--"><ChevronLeft :size="18" /></button>
                    <button type="button" class="icon-button" aria-label="下一页代理" :disabled="page >= pages" @click="page++"><ChevronRight :size="18" /></button>
                  </div>
                  <button v-if="selected" type="button" class="button-sm" @click="choose('')"><X :size="15" aria-hidden="true" />清除代理</button>
                </template>
              </fieldset>
            </div>
            <div class="dialog-actions"><button class="button-sm" type="button" @click="closeModal">关闭</button></div>
          </section>
        </div>
      </Teleport>
    </template>
    <details v-else class="proxy-picker" :open="opened" @toggle="toggleOpen">
      <summary class="body-6">{{ label || '使用代理' }}：{{ summary }}</summary>
      <fieldset class="picker-content" :disabled="saving">
        <div class="field">
          <label :for="`${uid}-search`">搜索代理</label>
          <div class="picker-row">
            <input :id="`${uid}-search`" v-model="q" type="search" placeholder="名称或类型" @input="page = 1" @keydown.enter.prevent />
            <button type="button" class="icon-button" title="清空搜索" aria-label="清空搜索" @click="q = ''; page = 1"><Search aria-hidden="true" :size="16" /></button>
          </div>
        </div>
        <p v-if="loading || !loaded" class="body-6" role="status">正在加载代理列表…</p>
        <template v-if="loaded">
          <label class="direct-option body-6"><input type="radio" :name="uid" :checked="selected === ''" @change="choose('')" /><span>直连（不使用代理）</span></label>
          <ul class="picker-list">
            <li v-for="proxy in visibleItems" :key="proxy.id" class="proxy-option-row">
              <label class="body-6 proxy-option-label">
                <input type="radio" :name="uid" :checked="selected === proxy.id" :disabled="!proxy.enabled" @change="choose(proxy.id)" />
                <span class="p-name">{{ proxy.name }}</span>
                <span class="p-type">{{ proxy.type.toUpperCase() }}{{ proxy.enabled ? '' : ' · 已停用' }}</span>
              </label>
              <span class="p-latency" :class="{ ok: proxyLatencyState(proxy.id).ok === true, bad: proxyLatencyState(proxy.id).ok === false }">{{ proxyLatencyState(proxy.id).text || '' }}</span>
              <button type="button" class="icon-button proxy-latency-btn" :title="`测试 ${proxy.name} 连接延迟`" :aria-label="`测试 ${proxy.name} 连接延迟`" :disabled="!proxy.enabled || proxyLatencyState(proxy.id).status === 'running'" @click="runLatency(proxy, $event)">
                <Activity :size="16" :class="{ spin: proxyLatencyState(proxy.id).status === 'running' }" aria-hidden="true" />
              </button>
            </li>
          </ul>
          <p v-if="!filtered.length" class="body-6">没有符合条件的代理</p>
          <div class="picker-row body-6"><span>共 {{ filtered.length }} 项，第 {{ page }} / {{ pages }} 页</span>
            <button type="button" class="icon-button" aria-label="上一页代理" :disabled="page <= 1" @click="page--"><ChevronLeft :size="18" /></button>
            <button type="button" class="icon-button" aria-label="下一页代理" :disabled="page >= pages" @click="page++"><ChevronRight :size="18" /></button>
          </div>
          <button v-if="selected" type="button" class="button-sm" @click="choose('')"><X :size="15" aria-hidden="true" />清除代理</button>
        </template>
      </fieldset>
    </details>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <p v-else-if="status" class="success body-6" role="status">{{ status }}</p>
    <p v-if="hint" class="caption-2 proxy-scope-hint">{{ hint }}</p>
  </div>
</template>

<style scoped>
.proxy-scope-wrap { min-width: 0; margin: 8px 0; max-width: 560px; }
.proxy-modal-trigger { display: flex; align-items: center; justify-content: space-between; width: 100%; min-height: 42px; padding: 9px 12px; text-align: left; cursor: pointer; border: 1px solid var(--line-strong); border-radius: 9px; background: #fff; color: var(--ink); font-weight: 500; overflow-wrap: anywhere; box-shadow: none; }
.proxy-modal-trigger:hover:not(:disabled) { border-color: #aeb9d4; background: #fafbff; }
.proxy-modal-trigger::after { content: '›'; color: var(--muted); font-size: 18px; line-height: 1; margin-left: 8px; }
.modal-content { margin: 0; border: 0; padding: 0; }
.proxy-picker summary { min-height: 40px; padding: 9px 12px; cursor: pointer; border: 1px solid #cfd2d8; border-radius: 6px; background: #fff; overflow-wrap: anywhere; }
.picker-content { min-width: 0; padding: 12px; margin: 6px 0 0; border: 1px solid #dfe2e7; border-radius: 8px; background: #fff; }
.picker-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.picker-row input { flex: 1; min-width: 0; }
.direct-option { display: flex; align-items: center; gap: 8px; min-height: 36px; cursor: pointer; font-weight: 600; }
.picker-list { list-style: none; padding: 0; margin: 0 0 10px; }
.proxy-option-row { display: flex; align-items: center; gap: 4px; border-bottom: 1px solid #f1f3f6; }
.proxy-option-label { flex: 1; min-width: 0; display: flex; align-items: center; gap: 8px; min-height: 40px; cursor: pointer; padding: 4px 0; }
.p-latency { min-width: 44px; text-align: right; font-size: 12px; color: var(--muted); }
.p-latency.ok { color: #047857; font-weight: 600; }
.p-latency.bad { color: #b91c1c; }
.proxy-latency-btn { width: 32px; min-width: 32px; height: 32px; padding: 4px; }
.spin { animation: spin 1s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.p-name { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.p-type { color: #6b7280; font-size: 12px; }
.proxy-scope-hint { margin: 4px 0 0; color: #6b7280; }
</style>
