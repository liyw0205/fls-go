<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onMounted, ref } from 'vue'
import { RefreshCw } from '@lucide/vue'
import { cachedProxyBindings, cachedProxyItemsRef, ensureProxyCache } from '../service-proxy-cache'
import { listTasks, type Task } from '../models'
import ServiceProxyBindings from '../components/ServiceProxyBindings.vue'

defineProps<{ embedded?: boolean }>()

const proxies = computed(() => cachedProxyItemsRef.value)
const taskProxies = ref<Task[]>([])
const bindings = cachedProxyBindings
const loading = ref(false)
const error = ref('')

const bindingLabels: Record<string, string> = {
  panel_update: '面板更新',
  online_scripts: '在线脚本',
  bots: '机器人',
  auth_telegram: '账号安全 Telegram 验证',
  backup: 'WebDAV 备份',
}

const builtinNames: Record<string, string> = {
  'builtin:gh-proxy': 'gh-proxy.com 加速',
  'builtin:ghfast': 'ghfast.top 加速',
  'builtin:ghproxy-net': 'ghproxy.net 加速',
  'builtin:ghproxy-icu': 'ghproxy.icu 加速',
}
const boundRows = computed(() => Object.entries(bindingLabels).map(([key, label]) => {
  const pid = bindings.value[key] || ''
  const builtinName = builtinNames[pid]
  const p = pid && !builtinName ? proxies.value.find(x => x.id === pid) : null
  return { key, label: msg(label), id: pid, name: builtinName ? msg(builtinName) : p ? p.name : msg(pid ? '代理已被删除' : '直连'), type: builtinName ? 'builtin' : (p?.type || '') }
}))

const tasksByProxy = computed(() => {
  const map = new Map<string, Task[]>()
  for (const t of taskProxies.value) {
    if (!t.proxy_id) continue
    const arr = map.get(t.proxy_id) || []
    arr.push(t)
    map.set(t.proxy_id, arr)
  }
  return map
})

async function load() {
  loading.value = true
  error.value = ''
  try {
    await ensureProxyCache(true)
    // Collect tasks bound to a proxy (fetch pages until we have all or reasonable cap)
    const all: Task[] = []
    let page = 1
    while (page <= 10) {
      const res = await listTasks({ page, pageSize: 100, q: '', enabled: '' } as never)
      for (const t of res.items) if (t.proxy_id) all.push(t)
      if (page * 100 >= res.total || res.items.length === 0) break
      page++
    }
    taskProxies.value = all
  } catch (e) {
    error.value = e instanceof Error ? e.message : '加载代理总览失败'
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <section aria-labelledby="proxy-overview-title">
    <div class="section-heading">
      <h1 v-if="!embedded" id="proxy-overview-title" class="heading-6">{{ msg('代理总览') }}</h1>
      <h2 v-else id="proxy-overview-title" class="title-2">{{ msg('代理总览') }}</h2>
      <div class="heading-toolbar"><button type="button" class="icon-button" :title="msg('刷新代理总览')" :aria-label="msg('刷新代理总览')" :disabled="loading" @click="load"><RefreshCw :size="18" aria-hidden="true" /></button></div>
    </div>
    <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>

    <section class="ov-card">
      <h2 class="heading-6">{{ msg('各功能代理绑定一览') }}</h2>
      <p class="caption-2">{{ msg('在对应功能页面的设置中修改代理绑定；这里汇总当前所有非任务场景的代理状态。') }}</p>
      <div class="ov-grid">
        <div v-for="row in boundRows" :key="row.key" class="ov-item">
          <span class="ov-label">{{ row.label }}</span>
          <strong :class="{ muted: !row.id }">{{ row.name }}</strong>
          <span v-if="row.type" class="caption-2">{{ row.type === 'builtin' ? msg('内置加速源') : row.type.toUpperCase() }}</span>
        </div>
      </div>
    </section>

    <ServiceProxyBindings />

    <section class="ov-card">
      <h2 class="heading-6">{{ msg('任务代理使用情况（共 {count} 项任务绑定了代理）', { count: taskProxies.length }) }}</h2>
      <p v-if="!taskProxies.length" class="body-6">{{ msg('当前没有任务单独绑定代理（或全部使用直连）。') }}</p>
      <div class="task-proxy-groups">
        <div v-for="p in proxies" :key="p.id" class="task-proxy-card" v-show="tasksByProxy.get(p.id)?.length">
          <div class="tp-head"><strong>{{ p.name }}</strong><span class="caption-2">{{ p.type.toUpperCase() }} · {{ msg('{count} 个任务', { count: tasksByProxy.get(p.id)?.length ?? 0 }) }}</span></div>
          <ul class="tp-list">
            <li v-for="t in tasksByProxy.get(p.id)" :key="t.id">
              <RouterLink :to="{ name: 'task-edit', params: { id: t.id } }">{{ t.name }}</RouterLink>
              <span v-if="!t.enabled" class="caption-2">{{ msg('（已停用）') }}</span>
            </li>
          </ul>
        </div>
      </div>
    </section>
  </section>
</template>

<style scoped>
.ov-card { overflow-wrap: anywhere; margin-bottom: 20px; padding: 18px 20px; border: 1px solid var(--line, #dfe2e7); border-radius: 12px; background: #fff; }
.ov-card h2 { margin-top: 0; }
.ov-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 210px), 1fr)); gap: 12px; margin-top: 12px; }
.ov-item { padding: 12px 14px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; display: grid; gap: 4px; }
.ov-label { font-size: 13px; color: #4b5563; font-weight: 600; }
.muted { color: #9ca3af; font-weight: 400; }
.task-proxy-groups { display: grid; gap: 12px; margin-top: 12px; }
.task-proxy-card { padding: 12px 14px; border: 1px solid #e5e7eb; border-radius: 10px; background: #fafbfe; }
.tp-head { display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 8px; margin-bottom: 8px; }
.tp-list { margin: 0; padding-left: 20px; display: grid; gap: 4px; }
</style>
