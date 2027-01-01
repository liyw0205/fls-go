import type { Pinia } from 'pinia'
import { watch } from 'vue'
import { createRouter, createWebHistory, type RouterHistory } from 'vue-router'
import { locale, msg } from './i18n'
import { useSessionStore } from './session'
import { useOnboardingStore } from './onboarding'
import SetupView from './views/SetupView.vue'
import OnboardingView from './views/OnboardingView.vue'
import LoginView from './views/LoginView.vue'
import VerifyView from './views/VerifyView.vue'
import ServiceView from './views/ServiceView.vue'
import DashboardView from './views/DashboardView.vue'
import TasksView from './views/TasksView.vue'
import CommunicationView from './views/CommunicationView.vue'
import { parseRunHistorySearch } from './run-history'
import { isCollectionID } from './collections'
import { parseScriptsSearch } from './scripts'

function taskReturnPath(value: unknown): string | null {
  if (typeof value !== 'string') return null
  if (value === '/tasks' || value === '/tasks/new') return value
  if (/^\/tasks\/(?:task_)?[a-f0-9]{32}\/edit$/.test(value)) return value
  if (/^\/tasks\/(?:task_)?[a-f0-9]{32}\/config$/.test(value)) return value
  if (/^\/tasks\?/.test(value)) return value
  return null
}

function runsReturnPath(url: URL): string | null {
  if (url.pathname !== '/runs') return null
  try { parseRunHistorySearch(url.search); return `${url.pathname}${url.search}` }
  catch { return '/runs' }
}

function strictRunsReturnPath(value: string): string | null {
  if (!value.startsWith('/runs')) return null
  let url: URL
  try { url = new URL(value, 'http://panel.invalid') } catch { return null }
  if (url.origin !== 'http://panel.invalid' || url.pathname !== '/runs'
    || value !== `${url.pathname}${url.search}`) return null
  try {
    decodeURIComponent(url.search)
    parseRunHistorySearch(url.search)
  } catch { return null }
  return `${url.pathname}${url.search}`
}

function runDetailReturnPath(url: URL): string | null {
  if (!/^\/runs\/run_[a-f0-9]{32}$/.test(url.pathname)) return null
  if (!url.search) return url.pathname
  try { decodeURIComponent(url.search) } catch { return null }
  const entries = [...url.searchParams.entries()]
  if (entries.length !== 1 || entries[0][0] !== 'return') return null
  const historyPath = strictRunsReturnPath(entries[0][1])
  return historyPath ? `${url.pathname}${url.search}` : null
}

export function safeReturnPath(value: unknown): string {
  if (typeof value !== 'string') return '/service'
  let url: URL
  try { url = new URL(value, 'http://panel.invalid') } catch { return '/service' }
  if (url.origin !== 'http://panel.invalid' || value !== `${url.pathname}${url.search}`) return '/service'
  if (value === '/') return '/'
  if (url.pathname === '/scripts') {
    try { parseScriptsSearch(url.search); return value } catch { return '/scripts' }
  }
  if (url.pathname === '/subscriptions') {
    const entries = Array.from(url.searchParams.entries())
    if (new Set(entries.map(([key]) => key)).size === entries.length && entries.every(([key, item]) =>
      key === 'page' && /^[1-9]\d{0,6}$/.test(item) && Number(item) <= 1000000)) return value
    return '/subscriptions'
  }
  if (url.pathname === '/online-scripts') {
    const entries = Array.from(url.searchParams.entries())
    if (new Set(entries.map(([key]) => key)).size === entries.length && entries.every(([key, item]) =>
      (key === 'q' || key === 'category') && new TextEncoder().encode(item).byteLength <= 200 && !item.includes('\u0000')
      || key === 'page' && /^[1-9]\d{0,6}$/.test(item) && Number(item) <= 1000000)) return value
    return '/online-scripts'
  }
  if (/^\/tasks\/(?:task_)?[a-f0-9]{32}\/config$/.test(url.pathname)) return url.pathname
  if (url.pathname === '/collections' || /^\/collections\/(?:collection_)?[a-f0-9]{32}$/.test(url.pathname)) {
    const entries = [...url.searchParams.entries()]
    if (new Set(entries.map(([key]) => key)).size === entries.length && entries.every(([key, item]) =>
      key === 'q' && new TextEncoder().encode(item).byteLength <= 200 && !item.includes('\u0000')
      || key === 'page' && /^[1-9]\d{0,6}$/.test(item) && Number(item) <= 1000000
      || key === 'tab' && url.pathname !== '/collections' && item === 'add')) return `${url.pathname}${url.search}`
    return url.pathname
  }
  const runsPath = runsReturnPath(url)
  if (runsPath) return runsPath
  const runDetailPath = runDetailReturnPath(url)
  if (runDetailPath) return runDetailPath
  const taskPath = taskReturnPath(url.pathname + url.search)
  if (taskPath) {
    const entries = Array.from(url.searchParams.entries())
    if (!entries.length || new Set(entries.map(([key]) => key)).size === entries.length && entries.every(([key, item]) => key === 'q' && new TextEncoder().encode(item).byteLength <= 200 && !item.includes('\u0000') || key === 'enabled' && (item === 'true' || item === 'false') || key === 'collection_id' && isCollectionID(item) || key === 'page' && /^[1-9]\d{0,6}$/.test(item) && Number(item) <= 1000000))
      return taskPath
    return '/tasks'
  }
  if (!/^(?:\/service|\/proxies|\/notifications|\/bots|\/dependencies|\/logs|\/backups|\/environment|\/settings|\/security|\/onboarding|\/operations(?:\/op_[a-f0-9]{32})?)$/.test(url.pathname)) return '/service'
  if (!url.search) return url.pathname
  if (url.pathname === '/proxies' || url.pathname === '/proxy-overview' || url.pathname === '/notifications' || url.pathname === '/logs' || url.pathname === '/backups' || url.pathname === '/environment' || url.pathname === '/settings' || url.pathname === '/security') return url.pathname
  const entries = Array.from(url.searchParams.entries())
  if (url.pathname !== '/operations' || entries.length !== 1) return '/service'
  const entry = entries[0]!
  if (entry[0] === 'request_id' && /^[a-f0-9]{32}$/.test(entry[1]) || entry[0] === 'operation_id' && /^op_[a-f0-9]{32}$/.test(entry[1])) return `${url.pathname}?${url.searchParams}`
  return '/service'
}


const routeLoaders: Record<string, () => Promise<unknown>> = {
  'task-edit': () => import('./views/TaskFormView.vue'),
  'task-new': () => import('./views/TaskFormView.vue'),
  'task-config': () => import('./views/TaskConfigView.vue'),
  '/operations': () => import('./views/OperationsView.vue'),
  '/collections': () => import('./views/CollectionsView.vue'),
  '/runs': () => import('./views/RunsView.vue'),
  '/scripts': () => import('./views/ScriptsView.vue'),
  '/online-scripts': () => import('./views/OnlineScriptsView.vue'),
  '/subscriptions': () => import('./views/SubscriptionsView.vue'),
  '/dependencies': () => import('./views/DependenciesView.vue'),
  '/settings': () => import('./views/PanelSettingsView.vue'),
  '/security': () => import('./views/AccountSecurityView.vue'),
  '/proxies': () => import('./views/ProxiesView.vue'),
}

export function createPanelRouter(pinia: Pinia, history: RouterHistory = createWebHistory()) {
  const router = createRouter({
    history,
    routes: [
      { path: '/', name: 'dashboard', component: DashboardView, meta: { title: '仪表盘', requiresAuth: true } },
      { path: '/setup', name: 'setup', component: SetupView, meta: { title: '初始化' } },
      { path: '/login', name: 'login', component: LoginView, meta: { title: '登录' } },
      { path: '/verify', name: 'verify', component: VerifyView, meta: { title: '身份验证' } },
      { path: '/onboarding', name: 'onboarding', component: OnboardingView, meta: { title: '首次配置', requiresAuth: true } },
      { path: '/service', name: 'service', component: ServiceView, meta: { title: '服务状态', requiresAuth: true } },
      { path: '/operations', name: 'operations', component: () => import('./views/OperationsView.vue'), meta: { title: '操作记录', requiresAuth: true } },
      { path: '/operations/:id(op_[a-f0-9]{32})', name: 'operation', component: () => import('./views/OperationsView.vue'), meta: { title: '操作记录', requiresAuth: true } },
      { path: '/tasks', name: 'tasks', component: TasksView, meta: { title: '任务', requiresAuth: true } },
      { path: '/collections', name: 'collections', component: () => import('./views/CollectionsView.vue'), meta: { title: '合集', requiresAuth: true } },
      { path: '/collections/:id(collection_[a-f0-9]{32}|[a-f0-9]{32})', name: 'collection', component: () => import('./views/CollectionsView.vue'), meta: { title: '合集详情', requiresAuth: true } },
      { path: '/runs', name: 'runs', component: () => import('./views/RunsView.vue'), meta: { title: '运行记录', requiresAuth: true } },
      { path: '/runs/:id(run_[a-f0-9]{32})', name: 'run', component: () => import('./views/RunDetailView.vue'), meta: { title: '运行详情', requiresAuth: true } },
      { path: '/tasks/new', name: 'task-new', component: () => import('./views/TaskFormView.vue'), meta: { title: '新建任务', requiresAuth: true } },
      { path: '/tasks/:id(task_[a-f0-9]{32}|[a-f0-9]{32})/edit', name: 'task-edit', component: () => import('./views/TaskFormView.vue'), meta: { title: '编辑任务', requiresAuth: true } },
      { path: '/tasks/:id(task_[a-f0-9]{32}|[a-f0-9]{32})/config', name: 'task-config', component: () => import('./views/TaskConfigView.vue'), meta: { title: '任务配置', requiresAuth: true } },
      { path: '/scripts', name: 'scripts', component: () => import('./views/ScriptsView.vue'), meta: { title: '脚本文件', requiresAuth: true } },
      { path: '/online-scripts', name: 'online-scripts', component: () => import('./views/OnlineScriptsView.vue'), meta: { title: '在线脚本', requiresAuth: true } },
      { path: '/subscriptions', name: 'subscriptions', component: () => import('./views/SubscriptionsView.vue'), meta: { title: '订阅管理', requiresAuth: true } },
      { path: '/dependencies', name: 'dependencies', component: () => import('./views/DependenciesView.vue'), meta: { title: '运行环境', requiresAuth: true } },
      { path: '/logs', name: 'logs', component: () => import('./views/LogsView.vue'), meta: { title: '日志管理', requiresAuth: true } },
      { path: '/backups', name: 'backups', component: () => import('./views/BackupView.vue'), meta: { title: '备份与恢复', requiresAuth: true } },
      { path: '/settings', name: 'panel-settings', component: () => import('./views/PanelSettingsView.vue'), meta: { title: '系统设置', requiresAuth: true } },
      { path: '/security', name: 'account-security', component: () => import('./views/AccountSecurityView.vue'), meta: { title: '账户安全', requiresAuth: true } },
      { path: '/environment', name: 'environment', component: () => import('./views/EnvironmentView.vue'), meta: { title: '环境变量', requiresAuth: true } },
      { path: '/proxies', name: 'proxies', component: () => import('./views/ProxiesView.vue'), meta: { title: '代理', requiresAuth: true } },
      { path: '/proxy-overview', redirect: '/proxies?tab=overview' },
      { path: '/notifications', name: 'notifications', component: CommunicationView, meta: { title: '通知渠道', requiresAuth: true } },
      { path: '/bots', name: 'bots', component: () => import('./views/BotsView.vue'), meta: { title: '机器人', requiresAuth: true } },
    ],
  })
  router.beforeEach(async (to, from) => {
    const session = useSessionStore(pinia)
    if (!session.initialized) {
      try { await session.initialize() } catch { /* The authentication view displays the connection error. */ }
    }
    if (from.name === 'verify' && to.name !== 'verify' && session.challenge && !session.authenticated) session.clear()
    if (session.setup?.required && to.name !== 'setup') return { name: 'setup' }
    if (session.setup?.migration_required && to.name !== 'login') return { name: 'login', query: { return: safeReturnPath(to.fullPath) } }
    if (to.name === 'setup' && session.setup && (!session.setup.required || session.setup.migration_required)) return { name: 'login' }
    if (to.meta.requiresAuth && session.authenticated) { const loader = routeLoaders[String(to.name)] || routeLoaders[to.path]; if (loader) void loader().catch(() => {}) }
    if (to.meta.requiresAuth && !session.authenticated) return { name: 'login', query: { return: safeReturnPath(to.fullPath) } }
    if (to.name === 'verify' && !session.challenge) return { name: 'login', query: { return: safeReturnPath(to.query.return) } }
    if (session.authenticated && session.session?.must_change_password) {
      if (to.name !== 'account-security') return { name: 'account-security', query: { initial_password: '1' } }
      return true
    }
    const onboarding = useOnboardingStore(pinia)
    if (to.name === 'onboarding') {
      if (onboarding.phase === 'idle') await onboarding.load()
      if (onboarding.complete) return safeReturnPath(to.query.return ?? '/service')
      return true
    }
    // Every protected route honors the flow; read failures never block existing panel routes.
    if (session.authenticated && to.meta.requiresAuth && to.name !== 'onboarding') {
      // Race guard: never block navigation longer than 3s waiting for onboarding state.
      if (onboarding.phase === 'idle' || onboarding.phase === 'error') {
        // Warm data in background without stalling the first paint when slow.
        const slowGuard = new Promise(resolve => setTimeout(resolve, 600))
        await Promise.race([onboarding.load(), slowGuard])
      }
      if (session.authenticated && !onboarding.complete && (onboarding.phase === 'ready' || onboarding.phase === 'blocked')) {
        return { name: 'onboarding', query: { return: safeReturnPath(to.fullPath) } }
      }
    }
    if (session.authenticated && (to.name === 'login' || to.name === 'verify')) return safeReturnPath(to.query.return)
    return true
  })
  router.afterEach(to => { document.title = `${msg(String(to.meta.title ?? 'FLS Go'))} | FLS Go` })
  // Re-title the live route when the interface language toggles.
  watch(locale, () => { document.title = `${msg(String(router.currentRoute.value.meta.title ?? 'FLS Go'))} | FLS Go` })
  return router
}
