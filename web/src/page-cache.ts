// Lightweight in-memory page cache with stale-while-revalidate, in-flight deduplication and idle prefetch.
const cache = new Map<string, { at: number; data: unknown }>()
const inflight = new Map<string, Promise<unknown>>()

export function peekCache<T>(key: string): T | undefined {
  const entry = cache.get(key)
  return entry ? (entry.data as T) : undefined
}

export function isFresh(key: string, maxAgeMs = 15000): boolean {
  const entry = cache.get(key)
  return !!entry && Date.now() - entry.at < maxAgeMs
}

export function putCache(key: string, data: unknown): void {
  cache.set(key, { at: Date.now(), data })
  if (cache.size > 80) {
    const oldest = cache.keys().next().value
    if (oldest) cache.delete(oldest)
  }
}

// Share an in-flight read for the same cache key so prefetch and page mount do not double-fetch.
export function dedupFetch<T>(key: string, run: () => Promise<T>): Promise<T> {
  const existing = inflight.get(key)
  if (existing) return existing as Promise<T>
  const promise = run().finally(() => { inflight.delete(key) })
  inflight.set(key, promise)
  return promise
}

export function invalidateCache(prefix?: string): void {
  if (!prefix) { cache.clear(); inflight.clear(); return }
  for (const k of cache.keys()) if (k.startsWith(prefix)) cache.delete(k)
}

export function taskCacheKey(query: { q: string; enabled: string; collectionId?: string; page: number; pageSize: number }): string {
  return 'tasks:' + JSON.stringify({ q: query.q, enabled: query.enabled, collectionId: query.collectionId || '', page: query.page, pageSize: query.pageSize })
}

export function prefetchIdle(): void {
  const run = (fn: () => void) => {
    const w = window as unknown as { requestIdleCallback?: (cb: () => void, opts?: { timeout: number }) => number }
    if (w.requestIdleCallback) w.requestIdleCallback(fn, { timeout: 2500 })
    else setTimeout(fn, 400)
  }
  // 1. Preload lazy route chunks so switching routes or refreshing is instant.
  run(() => {
    const chunks = [
      () => import('./views/CollectionsView.vue'),
      () => import('./views/RunsView.vue'),
      () => import('./views/ScriptsView.vue'),
      () => import('./views/OnlineScriptsView.vue'),
      () => import('./views/DependenciesView.vue'),
      () => import('./views/ProxiesView.vue'),
      () => import('./views/PanelSettingsView.vue'),
      () => import('./views/AccountSecurityView.vue'),
      () => import('./views/OperationsView.vue'),
      () => import('./views/TaskFormView.vue'),
      () => import('./views/BotsView.vue'),
    ]
    chunks.forEach(load => { try { void (load() as Promise<unknown>).catch(() => {}) } catch { /* ignore */ } })
  })
  // 2. Prefetch default list data with keys that match what each view actually reads.
  run(() => {
    void import('./models').then(m => {
      const key = taskCacheKey({ page: 1, pageSize: 20, q: '', enabled: '', collectionId: '' })
      return dedupFetch(key, () => m.listTasks({ page: 1, pageSize: 20, q: '', enabled: '' })).then(v => putCache(key, v)).catch(() => {})
    }).catch(() => {})

    void import('./proxies').then(m => {
      return dedupFetch('proxies:1:', () => m.listProxies(1, '')).then(v => putCache('proxies:1:', v)).catch(() => {})
    }).catch(() => {})
    void fetch('/api/v1/dependencies/status', { headers: { Accept: 'application/json' } }).then(r => r.ok ? r.json() : null).then(j => { if (j?.ok) putCache('deps:status', j.data) }).catch(() => {})
    void fetch('/api/v1/service/control', { headers: { Accept: 'application/json' } }).then(r => r.ok ? r.json() : null).then(j => { if (j?.ok) putCache('service:control', j.data) }).catch(() => {})
  })
}

export function clearAll(): void { cache.clear(); inflight.clear() }
