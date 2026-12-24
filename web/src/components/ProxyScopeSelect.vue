<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { saveServiceProxies } from '../service-proxies'
import { cachedProxyId, cachedProxyItems, ensureProxyCache, updateCachedBindings } from '../service-proxy-cache'

const props = defineProps<{ scope: string; label?: string; hint?: string; allowGithub?: boolean }>()
const loaded = ref(false)
const selected = ref(cachedProxyId(props.scope))
const saving = ref(false)
const status = ref('')
const error = ref('')

const items = computed(() => cachedProxyItems().filter(x => props.allowGithub !== false || x.type !== 'github'))

// Load quietly on mount only if the cache is already warm; otherwise defer network requests until user interaction.
onMounted(() => {
  if (cachedProxyItems().length) {
    selected.value = cachedProxyId(props.scope)
    loaded.value = true
  }
})

async function ensureLoaded() {
  if (loaded.value) return
  try {
    await ensureProxyCache()
    selected.value = cachedProxyId(props.scope)
    loaded.value = true
  } catch (e) {
    error.value = e instanceof Error ? e.message : '加载代理失败'
  }
}

async function onChange() {
  saving.value = true
  error.value = ''
  status.value = ''
  try {
    await ensureProxyCache()
    const next: Record<string, string> = {}
    // Persist by merging current server bindings fetched inside ensureProxyCache? Use saveServiceProxies with full map:
    // We read fresh bindings via getServiceProxies through saveServiceProxies caller below.
    void next
    const { getServiceProxies } = await import('../service-proxies')
    const fresh = await getServiceProxies()
    fresh[props.scope] = selected.value
    const saved = await saveServiceProxies(fresh)
    updateCachedBindings(saved)
    status.value = selected.value ? '已绑定代理，立即生效' : '已切换为直连'
  } catch (e) {
    error.value = e instanceof Error ? e.message : '保存失败'
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div class="proxy-scope-field" :class="{ compact: !hint }">
    <label :for="'proxy-scope-' + scope">{{ label || '使用代理' }}</label>
    <select :id="'proxy-scope-' + scope" v-model="selected" :disabled="saving" @pointerdown="ensureLoaded" @focus="ensureLoaded" @click="ensureLoaded" @change="onChange">
      <option v-if="!loaded && selected" :value="selected">已配置代理（点击加载列表）</option>
      <option value="">直连（不使用代理）</option>
      <template v-if="loaded">
        <option v-for="p in items" :key="p.id" :value="p.id" :disabled="!p.enabled">
          {{ p.name }}（{{ p.type === 'github' ? 'GitHub 加速' : p.type }}）{{ p.enabled ? '' : ' · 已停用' }}
        </option>
      </template>
    </select>
    <small v-if="hint || status || error" class="proxy-scope-hint" :class="{ error }">{{ error || status || hint }}</small>
  </div>
</template>

<style scoped>
.proxy-scope-field { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin: 6px 0; }
.proxy-scope-field label { font-size: 13px; font-weight: 500; white-space: nowrap; }
.proxy-scope-field select { flex: 1; min-width: 160px; max-width: 380px; height: 34px; }
.proxy-scope-hint { flex-basis: 100%; color: #6b7280; font-size: 12px; }
.proxy-scope-hint.error { color: #b91c1c; }
</style>
