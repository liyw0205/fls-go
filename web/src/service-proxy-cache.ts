import { listProxies, type ProxyConfig } from './proxies'
import { getServiceProxies, type ProxyBindings } from './service-proxies'

let cachedItems: ProxyConfig[] | null = null
let cachedBindings: ProxyBindings = {}
let inflight: Promise<void> | null = null

export function cachedProxyItems(): ProxyConfig[] { return cachedItems || [] }
export function cachedProxyId(scope: string): string { return cachedBindings[scope] || '' }

export function ensureProxyCache(force = false): Promise<void> {
  if (inflight) return inflight
  if (cachedItems && !force) return Promise.resolve()
  inflight = Promise.all([listProxies(1, ''), getServiceProxies()]).then(([p, b]) => {
    cachedItems = p.items
    cachedBindings = b
  }).finally(() => { inflight = null })
  return inflight
}

export function updateCachedBindings(next: ProxyBindings): void {
  cachedBindings = next
}
