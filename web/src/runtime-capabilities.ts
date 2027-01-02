import { onScopeDispose, shallowRef, watch } from 'vue'
import { listRuntimes, type Runtime, type RuntimeCatalog } from './dependencies'
import { useSessionStore } from './session'
import { msg } from './i18n'

const platformLabels: Record<string, string> = {
  linux: 'Linux', termux: 'Termux', android: '原生 Android', proot: 'PRoot 容器',
}

export function runtimePlatformLabel(platform?: string): string {
  return platform ? msg(platformLabels[platform] ?? platform) : ''
}

const names: Record<string, string> = {
  py: 'python', pyw: 'python', sh: 'bash', bash: 'bash', js: 'node', mjs: 'node', cjs: 'node',
  ts: 'typescript', mts: 'typescript', cts: 'typescript', ps1: 'powershell', bat: 'cmd', cmd: 'cmd', php: 'php', rb: 'ruby', pl: 'perl', pm: 'perl', lua: 'lua', jar: 'java',
}

// Windows script types are rejected on every supported panel host, even when
// an interpreter happens to exist, so they resolve to a fixed result.
const unsupportedRuntime = (name: string, label: string): Runtime => ({
  name, label, status: 'unsupported', command: '', version: '', error: '',
  install_supported: false, manual_url: '', reason: '面板不再支持运行 Windows 脚本；仍可查看和编辑已有脚本。',
})

export function scriptRuntime(catalog: RuntimeCatalog | null, path: string): Runtime | undefined {
  const extension = /\.([a-z0-9]+)$/i.exec(path)?.[1]?.toLowerCase()
  if (extension === 'ps1') return unsupportedRuntime('powershell', 'PowerShell')
  if (extension === 'bat' || extension === 'cmd') return unsupportedRuntime('cmd', 'Windows 批处理')
  const name = extension ? names[extension] : undefined
  return name ? catalog?.items.find(item => item.name === name) : undefined
}

export function runtimeIssue(runtime: Runtime | undefined): string {
  if (!runtime || runtime.status === 'available') return ''
  if (runtime.reason) return msg(runtime.reason)
  const params = { name: msg(runtime.label) }
  if (runtime.status === 'unsupported') return msg('运行面板的设备不支持 {name}。', params)
  if (runtime.status === 'error') return msg('无法检测 {name}，请到「运行环境」重新检测。', params)
  if (!runtime.install_supported) return msg('运行面板的设备没有可用的 {name}，请到「运行环境」查看配置方法。', params)
  return msg('运行面板的设备尚未安装 {name}，请到「运行环境」安装。', params)
}

// Match literal fls-go `task` lines only. Shell syntax and variable expansion
// must be checked on the server, not guessed from extensions in arguments.
export function commandRuntime(catalog: RuntimeCatalog | null, command: string, unsupportedOnly = false): Runtime | undefined {
  if (!catalog) return undefined
  let missing: Runtime | undefined
  for (const line of command.split(/\r?\n|\r/)) {
    const match = /^\s*task[ \t]+(?:(?:-l|-m[ \t]+[\d.]+[smhd]?)[ \t]+)*(?:"([^"\\]*)"|'([^']*)'|([^\s"'\\]+))(?=\s|$)/.exec(line)
    const path = match?.[1] ?? match?.[2] ?? match?.[3]
    if (!path || /[$`%]/.test(path)) continue
    const runtime = scriptRuntime(catalog, path)
    if (runtime?.status === 'unsupported') return runtime
    if (runtime?.status === 'missing' && !unsupportedOnly) missing ??= runtime
  }
  return missing
}

// Capability checks are optional and never block loading the rest of a page.
// The backend still validates each write and run if this data is stale or absent.
export function useRuntimeCatalog() {
  const session = useSessionStore()
  const catalog = shallowRef<RuntimeCatalog | null>(null)
  let controller: AbortController | undefined
  async function refresh() {
    controller?.abort()
    if (!session.authenticated) return
    const active = new AbortController()
    controller = active
    try {
      const result = await listRuntimes(active.signal)
      if (!active.signal.aborted) catalog.value = result
    } catch { /* No inference from the browser or a failed request. */ }
  }
  watch([() => session.instanceId, () => session.session], () => {
    catalog.value = null
    void refresh()
  }, { immediate: true, flush: 'post' })
  onScopeDispose(() => controller?.abort())
  return { catalog, refresh }
}
