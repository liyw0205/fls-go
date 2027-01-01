<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Bell, Bot, Boxes, DatabaseBackup, FileCode, FolderKanban, History, LayoutDashboard, ListTodo, LogOut, Menu, MonitorCheck, ScrollText, Server, Settings2, ShieldCheck, Workflow, Globe, Cpu, RefreshCw, X } from '@lucide/vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { useSessionStore } from '../session'
import { msg } from '../i18n'
import LanguageSwitch from './LanguageSwitch.vue'
import ToastStack from './ToastStack.vue'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const mobileOpen = ref(false)
const mobile = ref(window.innerWidth <= 760)
const menuButton = ref<HTMLButtonElement | null>(null)
const drawer = ref<HTMLElement | null>(null)
const drawerProgress = ref(0)
const drawerDragging = ref(false)
const logoutError = ref('')
const loggingOut = ref(false)
const title = computed(() => msg(String(route.meta.title ?? 'FLS Go')))
const exactActive = computed(() => {
  const name = String(route.name ?? '')
  const map: Record<string, string> = {
    dashboard: 'dashboard', service: 'service',
    tasks: 'tasks', 'task-new': 'tasks', 'task-edit': 'tasks', 'task-config': 'tasks',
    collections: 'collections', collection: 'collections',
    runs: 'runs', run: 'runs',
    scripts: 'scripts', 'online-scripts': 'online-scripts', subscriptions: 'subscriptions', dependencies: 'dependencies',
    logs: 'logs', environment: 'environment', backups: 'backups',
    notifications: 'notifications', bots: 'bots',
    proxies: 'proxies',
    'panel-settings': 'settings', 'account-security': 'security',
  }
  return map[name] ?? ''
})
let originalOverflow = ''

function closeDrawer() { drawerProgress.value = 0; drawerDragging.value = false; mobileOpen.value = false }
async function toggleDrawer() {
  mobileOpen.value = !mobileOpen.value
  drawerProgress.value = mobileOpen.value ? 1 : 0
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
let touchStartX = 0
let touchStartY = 0
let gestureStartedAtEdge = false
let touchTracking = false
let touchCancelled = false
let touchStartTarget: EventTarget | null = null
let touchSelectionLocked = false
let touchMode: 'open' | 'close' | null = null
let touchWidth = 304
let touchStartTime = 0
const EDGE_SWIPE = 48
const PAGE_SWIPE = 96
const VERTICAL_CANCEL = 12
function touchStart(event: TouchEvent) {
  if (!mobile.value || !event.touches || event.touches.length !== 1) { touchTracking = false; return }
  const touch = event.touches[0]!
  touchStartX = touch.clientX
  touchStartY = touch.clientY
  touchTracking = true
  touchCancelled = false
  touchMode = null
  drawerDragging.value = false
  gestureStartedAtEdge = touchStartX <= EDGE_SWIPE
  touchStartTarget = event.target
  const startElement = touchStartTarget instanceof Element ? touchStartTarget : null
  const editable = Boolean(startElement?.closest('input, textarea, select, [contenteditable="true"]'))
  if (!editable) {
    document.documentElement.classList.add('drawer-gesture-selection-lock')
    touchSelectionLocked = true
  }
  touchStartTime = performance.now()
  touchWidth = drawer.value?.getBoundingClientRect().width || 304
}
function beginDrag(mode: 'open' | 'close') {
  touchMode = mode
  drawerDragging.value = true
  if (mode === 'open') mobileOpen.value = true
}
function hasVisibleModal() {
  return Array.from(document.querySelectorAll<HTMLElement>('[role="dialog"][aria-modal="true"], .dialog-overlay')).some(el => {
    const style = getComputedStyle(el)
    return style.display !== 'none' && style.visibility !== 'hidden'
  })
}
function touchMove(event: TouchEvent) {
  if (!touchTracking || !mobile.value || !event.touches || event.touches.length !== 1) {
    touchTracking = false
    touchCancelled = true
    return
  }
  const touch = event.touches[0]!
  const dx = touch.clientX - touchStartX
  const dy = touch.clientY - touchStartY
  if (touchMode !== 'close' && Math.abs(dy) > VERTICAL_CANCEL && Math.abs(dy) >= Math.abs(dx)) { touchCancelled = true; return }
  if (touchCancelled) return
  const startElement = touchStartTarget instanceof Element ? touchStartTarget : null
  if (!touchMode) {
    if (!mobileOpen.value) {
      const blocked = Boolean(startElement?.closest('input, textarea, select, button, a, summary, [contenteditable="true"], .page-tabs, [role="tablist"], [role="tab"], [role="dialog"], .dialog-overlay, [data-no-drawer-swipe], .sidebar, .drawer-backdrop'))
      const modal = hasVisibleModal()
      const intentDistance = gestureStartedAtEdge ? 8 : 16
      if (blocked || modal || dx < intentDistance || dx <= Math.abs(dy) * 1.35) return
      beginDrag('open')
    } else if (startElement?.closest('.sidebar, .drawer-backdrop') && dx < -8 && Math.abs(dx) > Math.abs(dy) * 1.25) {
      beginDrag('close')
    } else return
  }
  drawerProgress.value = touchMode === 'open'
    ? Math.max(0, Math.min(1, dx / touchWidth))
    : Math.max(0, Math.min(1, 1 + dx / touchWidth))
}
function touchEnd(event: TouchEvent) {
  if (!touchTracking || !mobile.value) { touchTracking = false; unlockTouchSelection(); return }
  touchTracking = false
  if (touchCancelled) {
    const mode = touchMode
    touchStartTarget = null
    touchMode = null
    drawerDragging.value = false
    if (mode === 'open') closeDrawer()
    else if (mode === 'close' && mobileOpen.value) drawerProgress.value = 1
    unlockTouchSelection()
    return
  }
  const touch = event.changedTouches[0]
  if (!touch) { unlockTouchSelection(); return }
  const dx = touch.clientX - touchStartX
  const dy = touch.clientY - touchStartY
  if (touchMode) {
    const mode = touchMode
    const velocity = (touch.clientX - touchStartX) / Math.max(1, performance.now() - touchStartTime)
    const shouldOpen = mode === 'open' && (drawerProgress.value >= .30 || velocity > .30)
    const shouldClose = mode === 'close' && (drawerProgress.value <= .75 || velocity < -.30)
    drawerDragging.value = false
    touchMode = null
    if (shouldOpen) { drawerProgress.value = 1; mobileOpen.value = true }
    else if (shouldClose) closeDrawer()
    else if (mode === 'open') closeDrawer()
    else if (mobileOpen.value) drawerProgress.value = 1
    else drawerProgress.value = 0
    touchStartTarget = null
    unlockTouchSelection()
    return
  }
  if (!mobileOpen.value) {
    const startElement = (touchStartTarget instanceof Element ? touchStartTarget : event.target instanceof Element ? event.target : null)
    const blockedStart = Boolean(startElement?.closest('input, textarea, select, button, a, summary, [contenteditable="true"], .page-tabs, [role="tablist"], [role="tab"], [role="dialog"], .dialog-overlay, [data-no-drawer-swipe], .sidebar, .drawer-backdrop'))
    const inModal = hasVisibleModal()
    if (blockedStart || inModal) { unlockTouchSelection(); return }
    const horizontalScrollable = startElement?.closest('[data-no-drawer-swipe], [style*="overflow-x"], .online-modal-tabs, .markdown-body table')
    if (horizontalScrollable) { unlockTouchSelection(); return }
    const threshold = gestureStartedAtEdge ? EDGE_SWIPE : PAGE_SWIPE
    if (dx >= threshold && dx > Math.abs(dy) * 1.25) {
      mobileOpen.value = true
      nextTick(() => drawer.value?.querySelector<HTMLElement>('a[aria-current="page"], a')?.focus())
    }
  } else {
    const startElement = (touchStartTarget instanceof Element ? touchStartTarget : event.target instanceof Element ? event.target : null)
    if ((startElement?.closest('.sidebar, .drawer-backdrop')) && dx <= -48 && Math.abs(dx) > Math.abs(dy) * 1.25) closeDrawer()
  }
  touchStartTarget = null
  unlockTouchSelection()
}
function unlockTouchSelection() {
  if (!touchSelectionLocked) return
  document.documentElement.classList.remove('drawer-gesture-selection-lock')
  touchSelectionLocked = false
}
function touchCancel() { touchTracking = false; touchStartTarget = null; touchMode = null; drawerDragging.value = false; drawerProgress.value = mobileOpen.value ? 1 : 0; unlockTouchSelection() }
watch(mobileOpen, async open => {
  if (open) { originalOverflow = document.body.style.overflow; document.body.style.overflow = 'hidden'; if (!drawerDragging.value) drawerProgress.value = 1 }
  else { document.body.style.overflow = originalOverflow; if (!drawerDragging.value) drawerProgress.value = 0; await nextTick(); menuButton.value?.focus() }
})
watch(() => route.path, closeDrawer)
onMounted(() => {
  window.addEventListener('resize', resize)
  document.addEventListener('keydown', keydown)
  window.addEventListener('touchstart', touchStart, { passive: true })
  window.addEventListener('touchmove', touchMove, { passive: true })
  window.addEventListener('touchend', touchEnd, { passive: true })
  window.addEventListener('touchcancel', touchCancel, { passive: true })
})
onBeforeUnmount(() => {
  window.removeEventListener('resize', resize)
  document.removeEventListener('keydown', keydown)
  window.removeEventListener('touchstart', touchStart)
  window.removeEventListener('touchmove', touchMove)
  window.removeEventListener('touchend', touchEnd)
  window.removeEventListener('touchcancel', touchCancel)
  if (mobileOpen.value) document.body.style.overflow = originalOverflow
  unlockTouchSelection()
})
async function logout() {
  if (loggingOut.value) return
  loggingOut.value = true
  logoutError.value = ''
  try { await session.logout(); await router.replace({ name: 'login' }) }
  catch { logoutError.value = session.error ?? msg('无法确认是否已退出登录，请重新检查登录状态。'); await router.replace({ name: 'login' }) }
  finally { loggingOut.value = false }
}
</script>

<template>
  <div class="app-layout">
    <button v-if="mobileOpen" type="button" class="drawer-backdrop" :style="{ opacity: drawerProgress }" :aria-label="msg('关闭导航')" tabindex="-1" @click="closeDrawer"></button>
    <aside id="panel-navigation" ref="drawer" class="sidebar" :class="{ open: mobileOpen, dragging: drawerDragging }" :style="mobile ? { transform: `translate3d(${(drawerProgress - 1) * 100}%, 0, 0)`, transition: drawerDragging ? 'none' : undefined } : undefined" :role="mobile && mobileOpen ? 'dialog' : undefined" :aria-modal="mobile && mobileOpen ? true : undefined" :aria-label="msg('主导航')" :aria-hidden="mobile && !mobileOpen ? true : undefined" :inert="mobile && !mobileOpen ? true : undefined">
      <div class="sidebar-brand"><Server :size="22" aria-hidden="true" /><span class="title-2">FLS Go</span><button class="icon-button mobile-only" type="button" :aria-label="msg('关闭导航')" :title="msg('关闭导航')" @click="closeDrawer"><X :size="20" aria-hidden="true" /></button></div>
      <nav class="main-navigation">
        <section class="nav-group" aria-labelledby="nav-overview-title">
          <h2 id="nav-overview-title" class="nav-group-title">{{ msg('概览') }}</h2>
          <RouterLink to="/" :class="{ 'router-link-active': exactActive === 'dashboard' }" :aria-current="exactActive === 'dashboard' ? 'page' : undefined"><LayoutDashboard :size="19" aria-hidden="true" /><span>{{ msg('仪表盘') }}</span></RouterLink>
          <RouterLink to="/service" :class="{ 'router-link-active': exactActive === 'service' }" :aria-current="exactActive === 'service' ? 'page' : undefined"><MonitorCheck :size="19" aria-hidden="true" /><span>{{ msg('服务状态') }}</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-automation-title">
          <h2 id="nav-automation-title" class="nav-group-title">{{ msg('自动化') }}</h2>
          <RouterLink to="/tasks" :class="{ 'router-link-active': exactActive === 'tasks' }" :aria-current="exactActive === 'tasks' ? 'page' : undefined"><ListTodo :size="19" aria-hidden="true" /><span>{{ msg('任务') }}</span></RouterLink>
          <RouterLink to="/collections" :class="{ 'router-link-active': exactActive === 'collections' }" :aria-current="exactActive === 'collections' ? 'page' : undefined"><FolderKanban :size="19" aria-hidden="true" /><span>{{ msg('合集') }}</span></RouterLink>
          <RouterLink to="/runs" :class="{ 'router-link-active': exactActive === 'runs' }" :aria-current="exactActive === 'runs' ? 'page' : undefined"><History :size="19" aria-hidden="true" /><span>{{ msg('运行记录') }}</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-scripts-title">
          <h2 id="nav-scripts-title" class="nav-group-title">{{ msg('脚本与运行环境') }}</h2>
          <RouterLink to="/scripts" :class="{ 'router-link-active': exactActive === 'scripts' }" :aria-current="exactActive === 'scripts' ? 'page' : undefined"><FileCode :size="19" aria-hidden="true" /><span>{{ msg('脚本文件') }}</span></RouterLink>
          <RouterLink to="/online-scripts" :class="{ 'router-link-active': exactActive === 'online-scripts' }" :aria-current="exactActive === 'online-scripts' ? 'page' : undefined"><Globe :size="19" aria-hidden="true" /><span>{{ msg('在线脚本') }}</span></RouterLink>
          <RouterLink to="/subscriptions" :class="{ 'router-link-active': exactActive === 'subscriptions' }" :aria-current="exactActive === 'subscriptions' ? 'page' : undefined"><RefreshCw :size="19" aria-hidden="true" /><span>{{ msg('订阅管理') }}</span></RouterLink>
          <RouterLink to="/dependencies" :class="{ 'router-link-active': exactActive === 'dependencies' }" :aria-current="exactActive === 'dependencies' ? 'page' : undefined"><Cpu :size="19" aria-hidden="true" /><span>{{ msg('运行环境') }}</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-ops-title">
          <h2 id="nav-ops-title" class="nav-group-title">{{ msg('运维') }}</h2>
          <RouterLink to="/logs" :class="{ 'router-link-active': exactActive === 'ops' }" :aria-current="exactActive === 'ops' ? 'page' : undefined"><ScrollText :size="19" aria-hidden="true" /><span>{{ msg('日志管理') }}</span></RouterLink>
          <RouterLink to="/environment" :class="{ 'router-link-active': exactActive === 'environment' }" :aria-current="exactActive === 'environment' ? 'page' : undefined"><Boxes :size="19" aria-hidden="true" /><span>{{ msg('环境变量') }}</span></RouterLink>
          <RouterLink to="/backups" :class="{ 'router-link-active': exactActive === 'backups' }" :aria-current="exactActive === 'backups' ? 'page' : undefined"><DatabaseBackup :size="19" aria-hidden="true" /><span>{{ msg('备份与恢复') }}</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-comm-title">
          <h2 id="nav-comm-title" class="nav-group-title">{{ msg('消息与连接') }}</h2>
          <RouterLink to="/notifications" :class="{ 'router-link-active': exactActive === 'notifications' }" :aria-current="exactActive === 'notifications' ? 'page' : undefined"><Bell :size="19" aria-hidden="true" /><span>{{ msg('通知渠道') }}</span></RouterLink>
          <RouterLink to="/bots" :class="{ 'router-link-active': exactActive === 'bots' }" :aria-current="exactActive === 'bots' ? 'page' : undefined"><Bot :size="19" aria-hidden="true" /><span>{{ msg('机器人') }}</span></RouterLink>
          <RouterLink to="/proxies" :class="{ 'router-link-active': exactActive === 'proxies' }" :aria-current="exactActive === 'proxies' ? 'page' : undefined"><Workflow :size="19" aria-hidden="true" /><span>{{ msg('代理管理') }}</span></RouterLink>
        </section>
        <section class="nav-group" aria-labelledby="nav-system-title">
          <h2 id="nav-system-title" class="nav-group-title">{{ msg('系统') }}</h2>
          <RouterLink to="/settings" :class="{ 'router-link-active': exactActive === 'settings' }" :aria-current="exactActive === 'settings' ? 'page' : undefined"><Settings2 :size="19" aria-hidden="true" /><span>{{ msg('系统设置') }}</span></RouterLink>
          <RouterLink to="/security" :class="{ 'router-link-active': exactActive === 'security' }" :aria-current="exactActive === 'security' ? 'page' : undefined"><ShieldCheck :size="19" aria-hidden="true" /><span>{{ msg('账户安全') }}</span></RouterLink>
        </section>
      </nav>
      <div class="sidebar-instance caption-2"><span>{{ msg('当前服务') }}</span><span class="mono">{{ session.instanceId ?? msg('未加载') }}</span></div>
      <LanguageSwitch />
    </aside>
    <div class="workspace" :inert="mobile && mobileOpen ? true : undefined" :aria-hidden="mobile && mobileOpen ? true : undefined">
      <header class="workspace-header">
        <button ref="menuButton" class="icon-button mobile-only" type="button" :aria-label="msg('打开导航')" :title="msg('打开导航')" :aria-expanded="mobileOpen" aria-controls="panel-navigation" @click="toggleDrawer"><Menu :size="20" aria-hidden="true" /></button>
        <span class="title-3 page-title"><span class="mobile-brand">FLS Go</span><span>{{ title }}</span></span>
        <span class="session-subject caption-2">{{ session.session?.subject }}</span>
        <button class="icon-button" type="button" :aria-label="msg('退出登录')" :title="msg('退出登录')" :disabled="loggingOut" @click="logout"><LogOut :size="20" aria-hidden="true" /></button>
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
