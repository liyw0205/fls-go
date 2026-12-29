import { api } from './api'
import { isObject } from './models'

export interface PanelAccess {
  scope: 'local' | 'network' | 'custom' | 'container'
  port: number
  local_url?: string
}

export async function readPanelAccess(signal?: AbortSignal): Promise<PanelAccess | null> {
  const result = await api.request('system-info', (value, status): value is Record<string, unknown> => status === 200 && isObject(value), { signal })
  const access = result.access
  if (!isObject(access) || !['local', 'network', 'custom', 'container'].includes(String(access.scope))
    || typeof access.port !== 'number' || !Number.isSafeInteger(access.port) || access.port < 1 || access.port > 65535) return null
  const scope = access.scope as PanelAccess['scope']
  const local_url = typeof access.local_url === 'string'
    && new RegExp(`^http://(?:localhost|127\\.0\\.0\\.1|\\[::1\\]):${access.port}/?$`).test(access.local_url)
    && scope !== 'container' ? access.local_url : undefined
  return { scope, port: access.port, local_url }
}
