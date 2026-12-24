<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Bell, Bot, Boxes, DatabaseBackup, FileCode, FolderKanban, History, LayoutDashboard, ListTodo, LogOut, Menu, MonitorCheck, RefreshCw, ScrollText, Server, Settings2, ShieldCheck, Workflow, Globe, Cpu, X } from '@lucide/vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { useSessionStore } from '../session'
import ToastStack from './ToastStack.vue'

defineEmits<{ refresh: [] }>()
const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const mobileOpen = ref(false)
const mobile = ref(window.innerWidth <= 760)
const menuButton = ref<HTMLButtonElement | null>(null)
const drawer = ref<HTMLElement | null>(null)
const logoutError = ref('')
const loggingOut = ref(false)
const title = computed(() => String(route.meta.title ?? 'FLS Go'))
const exactActive = computed(() => {
  const name = String(route.name ?? '')
  const map: Record<string, string> = {
    dashboard: 'dashboard', service: 'service',
    tasks: 'tasks', 'task-new': 'tasks', 'task-edit': 'tasks', 'task-config': 'tasks',
    collections: 'collections', collection: 'collections',
    runs: 'runs', run: 'runs',
    scripts: 'scripts', 'online-scripts': 'online-scripts', dependencies: 'dependencies',
    logs: 'ops', operations: 'ops', operation: 'ops', environment: 'environment', backups: 'backups',
    notifications: 'notifications', bots: 'bots',
    proxies: 'proxies', 'proxy-overview': 'proxy-overview',
    'panel-settings': 'settings', 'account-security': 'security',
  }
  return map[name] ?? ''
})
let originalOverflow = ''

function closeDrawer() { mobileOpen.value = false }
async function toggleDrawer() {
  mobileOpen.value = !mobileOpen.value
  if (mobileOpen.value) {
    await nextTick()
    drawer.value?.querySelector<HTMLElement>('a[aria-current="page"], a, button')?.focus()
  }
}
function keydown(event: KeyboardEvent) {
  if (!mobileOpen.value || !mobile.value) return
  if (event.key === 'Escape') { event.preventDefault(); closeDrawer() }
  if (event.key !== 'Tab') return
  const targets = Array.from(drawer.value?.querySelectorAll<HTMLElement>('a[href],button:not(:disabled)') ?? [])
  const first = targets[0]
  const last = targets.at(-1)
  if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
  else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
}
function resize() { mobile.value = window.innerWidth <= 760; if (!mobile.value) closeDrawer() }
watch(mobileOpen, async open => {
  if (open) { originalOverflow = document.body.style.overflow; document.body.style.overflow = 'hidden' }
  else { document.body.style.overflow = originalOverflow; await nextTick(); menuButton.value?.focus() }
})
watch(() => route.path, closeDrawer)
onMounted(() => { window.addEventListener('resize', resize); document.addEventListener('keydown', keydown) })
onBeforeUnmount(() => {
  window.removeEventListener('resize', resize)
  document.removeEventListener('keydown', keydown)
  if (mobileOpen.value) document.body.style.overflow = originalOverflow
})
async function logout() {
  if (loggingOut.value) return
  loggingOut.value = true
  logoutError.value = ''
  try { await session.logout(); await router.replace({ name: 'login' }) }
  catch { logoutError.value = session.error ?? '无法确认是否已退出登录，请重新检查登录状态。'; await router.replace({ name: 'login' }) }
  finally { loggingOut.value = false }
}
</script>

<template>
  <div class="app-layout">
    <button v-if="mobileOpen" type="button" class="drawer-backdrop" aria-label="关闭导航" tabindex="-1" @click="closeDrawer"></button>
    <aside id="panel-navigation" ref="drawer" class="sidebar" :class="{ open: mobileOpen }" :role="mobile && mobileOpen ? 'dialog' : undefined" :aria-modal="mobile && mobileOpen ? true : undefined" aria-label="主导航" :aria-hidden="mobile && !mobileOpen ? true : undefined" :inert="mobile && !mobileOpen ? true : undefined">
      <div class="sidebar-brand"><Server :size="22" aria-hidden="true" /><span class="title-2">FLS Go</span><button class="icon-button mobile-only" type="button" aria-label="关闭导航" title="关闭导航" @click="closeDrawer"><X :size="20" aria-hidden="true" /></button></div>
      <nav class="main-navigation">
        <section class="nav-group" aria-labelledby="nav-overview-title">
          <h2 id="nav-overview-title" class="nav-group-title">概览</h2>
          <RouterLink to="/" :class="{ 'router-link-active': exactActive === 'dashboard' }" :aria-current="exactActive === 'dashboard' ? 'page' : undefined"><LayoutDashboard :size="19" aria-hidden="true" /><span>仪表盘</span></RouterLink>
          <RouterLink to="/service" :class="{ 'router-link-active': exactActive === 'service' }" :aria-current="exactActive === 'service' ? 'page' : undefined"><MonitorCheck :size="19" aria-hidden="true" /><span>服务状态</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-automation-title">
          <h2 id="nav-automation-title" class="nav-group-title">自动化</h2>
          <RouterLink to="/tasks" :class="{ 'router-link-active': exactActive === 'tasks' }" :aria-current="exactActive === 'tasks' ? 'page' : undefined"><ListTodo :size="19" aria-hidden="true" /><span>任务</span></RouterLink>
          <RouterLink to="/collections" :class="{ 'router-link-active': exactActive === 'collections' }" :aria-current="exactActive === 'collections' ? 'page' : undefined"><FolderKanban :size="19" aria-hidden="true" /><span>合集</span></RouterLink>
          <RouterLink to="/runs" :class="{ 'router-link-active': exactActive === 'runs' }" :aria-current="exactActive === 'runs' ? 'page' : undefined"><History :size="19" aria-hidden="true" /><span>运行记录</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-scripts-title">
          <h2 id="nav-scripts-title" class="nav-group-title">脚本与运行环境</h2>
          <RouterLink to="/scripts" :class="{ 'router-link-active': exactActive === 'scripts' }" :aria-current="exactActive === 'scripts' ? 'page' : undefined"><FileCode :size="19" aria-hidden="true" /><span>脚本文件</span></RouterLink>
          <RouterLink to="/online-scripts" :class="{ 'router-link-active': exactActive === 'online-scripts' }" :aria-current="exactActive === 'online-scripts' ? 'page' : undefined"><Globe :size="19" aria-hidden="true" /><span>在线脚本</span></RouterLink>
          <RouterLink to="/dependencies" :class="{ 'router-link-active': exactActive === 'dependencies' }" :aria-current="exactActive === 'dependencies' ? 'page' : undefined"><Cpu :size="19" aria-hidden="true" /><span>运行环境</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-ops-title">
          <h2 id="nav-ops-title" class="nav-group-title">运维</h2>
          <RouterLink to="/logs" :class="{ 'router-link-active': exactActive === 'ops' }" :aria-current="exactActive === 'ops' ? 'page' : undefined"><ScrollText :size="19" aria-hidden="true" /><span>日志与运维</span></RouterLink>
          <RouterLink to="/environment" :class="{ 'router-link-active': exactActive === 'environment' }" :aria-current="exactActive === 'environment' ? 'page' : undefined"><Boxes :size="19" aria-hidden="true" /><span>环境变量</span></RouterLink>
          <RouterLink to="/backups" :class="{ 'router-link-active': exactActive === 'backups' }" :aria-current="exactActive === 'backups' ? 'page' : undefined"><DatabaseBackup :size="19" aria-hidden="true" /><span>备份与恢复</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-comm-title">
          <h2 id="nav-comm-title" class="nav-group-title">消息与连接</h2>
          <RouterLink to="/notifications" :class="{ 'router-link-active': exactActive === 'notifications' }" :aria-current="exactActive === 'notifications' ? 'page' : undefined"><Bell :size="19" aria-hidden="true" /><span>通知渠道</span></RouterLink>
          <RouterLink to="/bots" :class="{ 'router-link-active': exactActive === 'bots' }" :aria-current="exactActive === 'bots' ? 'page' : undefined"><Bot :size="19" aria-hidden="true" /><span>机器人</span></RouterLink>
          <RouterLink to="/proxies" :class="{ 'router-link-active': exactActive === 'proxies' }" :aria-current="exactActive === 'proxies' ? 'page' : undefined"><Workflow :size="19" aria-hidden="true" /><span>代理管理</span></RouterLink>
          <RouterLink to="/proxy-overview" :class="{ 'router-link-active': exactActive === 'proxy-overview' }" :aria-current="exactActive === 'proxy-overview' ? 'page' : undefined"><Globe :size="19" aria-hidden="true" /><span>代理总览</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-system-title">
          <h2 id="nav-system-title" class="nav-group-title">系统</h2>
          <RouterLink to="/settings" :class="{ 'router-link-active': exactActive === 'settings' }" :aria-current="exactActive === 'settings' ? 'page' : undefined"><Settings2 :size="19" aria-hidden="true" /><span>系统设置</span></RouterLink>
          <RouterLink to="/security" :class="{ 'router-link-active': exactActive === 'security' }" :aria-current="exactActive === 'security' ? 'page' : undefined"><ShieldCheck :size="19" aria-hidden="true" /><span>账户安全</span></RouterLink>
        </section>
      </nav>
      <div class="sidebar-instance caption-2"><span>当前服务</span><span class="mono">{{ session.instanceId ?? '未加载' }}</span></div>
    </aside>
    <div class="workspace" :inert="mobile && mobileOpen ? true : undefined" :aria-hidden="mobile && mobileOpen ? true : undefined">
      <header class="workspace-header">
        <button ref="menuButton" class="icon-button mobile-only" type="button" aria-label="打开导航" title="打开导航" :aria-expanded="mobileOpen" aria-controls="panel-navigation" @click="toggleDrawer"><Menu :size="20" aria-hidden="true" /></button>
        <span class="title-3 page-title"><span class="mobile-brand">FLS Go</span><span>{{ title }}</span></span>
        <span class="session-subject caption-2">{{ session.session?.subject }}</span>
        <button class="icon-button" type="button" aria-label="刷新当前页面" title="刷新当前页面" @click="$emit('refresh')"><RefreshCw :size="20" aria-hidden="true" /></button>
        <button class="icon-button" type="button" aria-label="退出登录" title="退出登录" :disabled="loggingOut" @click="logout"><LogOut :size="20" aria-hidden="true" /></button>
      </header>
      <main class="workspace-main">
        <ToastStack><p v-if="logoutError" class="error body-6" role="alert">{{ logoutError }}</p></ToastStack>
        <slot />
      </main>
    </div>
  </div>
</template>

<style scoped>
.main-navigation { display: grid; gap: 0; }
.nav-group { display: grid; gap: 2px; }
.nav-group + .nav-group { margin-top: 14px; padding-top: 14px; border-top: 1px solid var(--line); }
.nav-group-title { margin: 0 0 4px; padding: 0 10px; color: #8a8fa3; font-size: 11px; line-height: 16px; font-weight: 600; letter-spacing: .06em; text-transform: uppercase; }
</style>
