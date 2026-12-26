import { readonly, ref } from 'vue'
import { listProxies, type ProxyConfig } from './proxies'
import { getServiceProxies, saveServiceProxies, type ProxyBindings } from './service-proxies'

const cachedItems = ref<ProxyConfig[]>([])
const cachedBindings = ref<ProxyBindings>({})
const cacheLoaded = ref(false)
let inflight: Promise<void> | null = null
let saveQueue: Promise<unknown> = Promise.resolve()
let bindingsRevision = 0

export function cachedProxyItems(): ProxyConfig[] { return cachedItems.value }
export const cachedProxyItemsRef = readonly(cachedItems)
export function cachedProxyId(scope: string): string { return cachedBindings.value[scope] || '' }
export const cachedProxyBindings = readonly(cachedBindings)

export function ensureProxyCache(force = false): Promise<void> {
  if (inflight) return inflight
  if (cacheLoaded.value && !force) return Promise.resolve()
  const revision = bindingsRevision
  inflight = Promise.all([loadAllProxies(), getServiceProxies()]).then(([items, b]) => {
    cachedItems.value = items
    if (bindingsRevision === revision) cachedBindings.value = b
    cacheLoaded.value = true
  }).finally(() => { inflight = null })
  return inflight
}

async function loadAllProxies(): Promise<ProxyConfig[]> {
  const first = await listProxies(1, '')
  const items = [...first.items]
  const pages = Math.max(1, Math.ceil(first.total / first.page_size))
  for (let page = 2; page <= pages; page++) {
    const next = await listProxies(page, '')
    items.push(...next.items)
  }
  return items
}

export function updateCachedBindings(next: ProxyBindings): void {
  bindingsRevision++
  cachedBindings.value = { ...next }
}

export function invalidateProxyCache(): void {
  cacheLoaded.value = false
}

export function saveCachedBinding(scope: string, id: string): Promise<ProxyBindings> {
  const run = saveQueue.then(async () => {
    const fresh = await getServiceProxies()
    fresh[scope] = id
    const saved = await saveServiceProxies(fresh)
    updateCachedBindings(saved)
    return saved
  })
  saveQueue = run.catch(() => {})
  return run
}
