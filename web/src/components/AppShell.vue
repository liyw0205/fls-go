<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Activity, Bell, Bot, ClipboardList, FileCode, Folder, History, LayoutDashboard, ListTodo, LogOut, Menu, Network, Package, RefreshCw, ScrollText, Server, Settings2, Shield, X, Globe, KeyRound, Archive } from '@lucide/vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { useSessionStore } from '../session'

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
  catch { logoutError.value = session.error ?? '退出未确认，请重新连接核实会话。'; await router.replace({ name: 'login' }) }
  finally { loggingOut.value = false }
}
</script>

<template>
  <div class="app-layout">
    <button v-if="mobileOpen" type="button" class="drawer-backdrop" aria-label="关闭导航" tabindex="-1" @click="closeDrawer"></button>
    <aside id="panel-navigation" ref="drawer" class="sidebar" :class="{ open: mobileOpen }" :role="mobile && mobileOpen ? 'dialog' : undefined" :aria-modal="mobile && mobileOpen ? true : undefined" aria-label="主导航" :aria-hidden="mobile && !mobileOpen ? true : undefined" :inert="mobile && !mobileOpen ? true : undefined">
      <div class="sidebar-brand"><Server :size="22" aria-hidden="true" /><span class="title-2">FLS Go</span><button class="icon-button mobile-only" type="button" aria-label="关闭导航" title="关闭导航" @click="closeDrawer"><X :size="20" aria-hidden="true" /></button></div>
      <nav class="main-navigation">
        <RouterLink to="/"><LayoutDashboard :size="20" aria-hidden="true" /><span>仪表盘</span></RouterLink>
        <RouterLink to="/service"><Activity :size="20" aria-hidden="true" /><span>服务状态</span></RouterLink>
        <RouterLink to="/tasks" :class="{ 'router-link-active': route.name === 'task-config' }" :aria-current="route.name === 'task-config' ? 'page' : undefined"><ListTodo :size="20" aria-hidden="true" /><span>任务</span></RouterLink>
        <RouterLink to="/scripts"><FileCode :size="20" aria-hidden="true" /><span>脚本文件</span></RouterLink>
        <RouterLink to="/online-scripts"><Globe :size="20" aria-hidden="true" /><span>在线脚本</span></RouterLink>
        <RouterLink to="/backups"><Archive :size="20" aria-hidden="true" /><span>业务备份</span></RouterLink>
        <RouterLink to="/dependencies"><Package :size="20" aria-hidden="true" /><span>依赖与运行器</span></RouterLink>
        <RouterLink to="/logs"><ScrollText :size="20" aria-hidden="true" /><span>日志管理</span></RouterLink>
        <RouterLink to="/environment"><KeyRound :size="20" aria-hidden="true" /><span>全局环境变量</span></RouterLink>
        <RouterLink to="/settings"><Settings2 :size="20" aria-hidden="true" /><span>面板设置</span></RouterLink>
        <RouterLink to="/security"><Shield :size="20" aria-hidden="true" /><span>账户安全</span></RouterLink>
        <RouterLink to="/proxies"><Network :size="20" aria-hidden="true" /><span>代理</span></RouterLink>
        <RouterLink to="/notifications"><Bell :size="20" aria-hidden="true" /><span>通知</span></RouterLink>
        <RouterLink to="/bots"><Bot :size="20" aria-hidden="true" /><span>机器人</span></RouterLink>
        <RouterLink to="/collections" :class="{ 'router-link-active': route.name === 'collection' }" :aria-current="route.name === 'collection' ? 'page' : undefined"><Folder :size="20" aria-hidden="true" /><span>合集</span></RouterLink>
        <RouterLink to="/runs"><History :size="20" aria-hidden="true" /><span>运行记录</span></RouterLink>
        <RouterLink to="/operations" :class="{ 'router-link-active': route.name === 'operation' }"><ClipboardList :size="20" aria-hidden="true" /><span>原操作</span></RouterLink>
      </nav>
      <div class="sidebar-instance caption-2"><span>当前实例</span><span class="mono">{{ session.instanceId ?? '未读取' }}</span></div>
    </aside>
    <div class="workspace" :inert="mobile && mobileOpen ? true : undefined" :aria-hidden="mobile && mobileOpen ? true : undefined">
      <header class="workspace-header">
        <button ref="menuButton" class="icon-button mobile-only" type="button" aria-label="打开导航" title="打开导航" :aria-expanded="mobileOpen" aria-controls="panel-navigation" @click="toggleDrawer"><Menu :size="20" aria-hidden="true" /></button>
        <span class="title-3 page-title"><span class="mobile-brand">FLS Go</span><span>{{ title }}</span></span>
        <span class="session-subject caption-2">{{ session.session?.subject }}</span>
        <button class="icon-button" type="button" aria-label="刷新当前页面" title="刷新当前页面" @click="$emit('refresh')"><RefreshCw :size="20" aria-hidden="true" /></button>
        <button class="icon-button" type="button" aria-label="退出登录" title="退出登录" :disabled="loggingOut" @click="logout"><LogOut :size="20" aria-hidden="true" /></button>
      </header>
      <main class="workspace-main"><p v-if="logoutError" class="error body-6" role="alert">{{ logoutError }}</p><slot /></main>
    </div>
  </div>
</template>
