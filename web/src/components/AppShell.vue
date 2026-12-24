<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Bell, FileCode, LayoutDashboard, ListTodo, LogOut, Menu, RefreshCw, ScrollText, Server, Settings2, X } from '@lucide/vue'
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
const sectionByRoute: Record<string, string> = {
  dashboard: 'overview', service: 'overview',
  tasks: 'automation', 'task-new': 'automation', 'task-edit': 'automation', 'task-config': 'automation',
  collections: 'automation', collection: 'automation', runs: 'automation', run: 'automation',
  scripts: 'scripts', 'online-scripts': 'scripts', dependencies: 'scripts',
  logs: 'ops', backups: 'ops', environment: 'ops',
  notifications: 'comm', bots: 'comm',
  'panel-settings': 'settings', 'account-security': 'settings', proxies: 'settings', operations: 'settings', operation: 'settings',
}
const activeSection = computed(() => sectionByRoute[String(route.name ?? '')] ?? '')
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
          <RouterLink to="/" :class="{ 'router-link-active': activeSection === 'overview' }" :aria-current="activeSection === 'overview' ? 'page' : undefined"><LayoutDashboard :size="20" aria-hidden="true" /><span>仪表盘</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-automation-title">
          <h2 id="nav-automation-title" class="nav-group-title">自动化</h2>
          <RouterLink to="/tasks" :class="{ 'router-link-active': activeSection === 'automation' }" :aria-current="activeSection === 'automation' ? 'page' : undefined"><ListTodo :size="20" aria-hidden="true" /><span>任务</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-scripts-title">
          <h2 id="nav-scripts-title" class="nav-group-title">脚本与依赖</h2>
          <RouterLink to="/scripts" :class="{ 'router-link-active': activeSection === 'scripts' }" :aria-current="activeSection === 'scripts' ? 'page' : undefined"><FileCode :size="20" aria-hidden="true" /><span>脚本</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-ops-title">
          <h2 id="nav-ops-title" class="nav-group-title">运维与通知</h2>
          <RouterLink to="/logs" :class="{ 'router-link-active': activeSection === 'ops' }" :aria-current="activeSection === 'ops' ? 'page' : undefined"><ScrollText :size="20" aria-hidden="true" /><span>运维</span></RouterLink>
          <RouterLink to="/notifications" :class="{ 'router-link-active': activeSection === 'comm' }" :aria-current="activeSection === 'comm' ? 'page' : undefined"><Bell :size="20" aria-hidden="true" /><span>通知</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-system-title">
          <h2 id="nav-system-title" class="nav-group-title">系统</h2>
          <RouterLink to="/settings" :class="{ 'router-link-active': activeSection === 'settings' }" :aria-current="activeSection === 'settings' ? 'page' : undefined"><Settings2 :size="20" aria-hidden="true" /><span>系统设置</span></RouterLink>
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
