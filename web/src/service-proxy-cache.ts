import { ref } from 'vue'
import { listProxies, type ProxyConfig } from './proxies'
import { getServiceProxies, type ProxyBindings } from './service-proxies'

const cachedItems = ref<ProxyConfig[]>([])
const cachedBindings = ref<ProxyBindings>({})
let inflight: Promise<void> | null = null

export function cachedProxyItems(): ProxyConfig[] { return cachedItems.value }
export function cachedProxyId(scope: string): string { return cachedBindings.value[scope] || '' }

export function ensureProxyCache(force = false): Promise<void> {
  if (inflight) return inflight
  if (cachedItems.value.length && !force) return Promise.resolve()
  inflight = Promise.all([listProxies(1, ''), getServiceProxies()]).then(([p, b]) => {
    cachedItems.value = p.items
    cachedBindings.value = b
  }).finally(() => { inflight = null })
  return inflight
}

export function updateCachedBindings(next: ProxyBindings): void {
  cachedBindings.value = next
}
