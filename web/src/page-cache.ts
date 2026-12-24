// Lightweight in-memory page cache with stale-while-revalidate + idle prefetch.
const cache = new Map<string, { at: number; data: unknown }>()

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
  // Keep bounded (max 60 entries)
  if (cache.size > 60) {
    const oldest = cache.keys().next().value
    if (oldest) cache.delete(oldest)
  }
}

export function invalidateCache(prefix?: string): void {
  if (!prefix) { cache.clear(); return }
  for (const k of cache.keys()) if (k.startsWith(prefix)) cache.delete(k)
}

export function prefetchIdle(): void {
  const run = (fn: () => void) => {
    const w = window as unknown as { requestIdleCallback?: (cb: () => void, opts?: { timeout: number }) => number }
    if (w.requestIdleCallback) w.requestIdleCallback(fn, { timeout: 3000 })
    else setTimeout(fn, 800)
  }
  // 1. Preload lazy route chunks so switching routes is instant.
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
      () => import('./views/ProxyOverviewView.vue'),
    ]
    chunks.forEach(load => { try { void (load() as Promise<unknown>).catch(() => {}) } catch { /* ignore */ } })
  })
  // 2. Prefetch basic list data silently.
  run(() => {
    void import('./models').then(m => {
      m.listTasks({ page: 1, pageSize: 20, q: '', enabled: '' } as never).then(v => putCache('tasks:' + JSON.stringify({ page: 1, pageSize: 20, q: '', enabled: '' }), v)).catch(() => {})
    }).catch(() => {})
    void import('./run-history').then(m => {
      const q = m.parseRunHistorySearch('')
      m.listRunHistory(q).then(v => putCache('runs:' + JSON.stringify(q), v)).catch(() => {})
    }).catch(() => {})
    void import('./proxies').then(m => {
      m.listProxies(1, '').then(v => putCache('proxies:1:', v)).catch(() => {})
    }).catch(() => {})
    void fetch('/api/v1/dependencies/status', { headers: { Accept: 'application/json' } }).then(r => r.ok ? r.json() : null).then(j => { if (j?.ok) putCache('deps:status', j.data) }).catch(() => {})
    void fetch('/api/v1/service/control', { headers: { Accept: 'application/json' } }).then(r => r.ok ? r.json() : null).then(j => { if (j?.ok) putCache('service:control', j.data) }).catch(() => {})
    void import('./notifications').then(m => {
      if (typeof m.listChannels === 'function') {
        m.listChannels(1, '').then(v => putCache('channels:1:', v)).catch(() => {})
      }
    }).catch(() => {})
  })
}

export function clearAll(): void { cache.clear() }
