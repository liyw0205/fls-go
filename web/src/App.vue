<script setup lang="ts">
import { ref, watch } from 'vue'
import { RouterView, useRoute, useRouter } from 'vue-router'
import AppShell from './components/AppShell.vue'
import { useSessionStore } from './session'
import { safeReturnPath } from './router'
import { prefetchIdle, invalidateCache } from './page-cache'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const revision = ref(0)
const currentView = ref<{ refresh?: () => unknown } | null>(null)

function refreshPage(): void {
  if (route.path === '/' || route.path.startsWith('/tasks') || route.path.startsWith('/collections') || route.path === '/scripts' || route.path === '/runs' || route.name === 'run') { void currentView.value?.refresh?.(); return }
  revision.value++
}

let prefetchedOnce = false
watch(() => session.authenticated, (authenticated, previous) => {
  if (authenticated && !prefetchedOnce && import.meta.env.MODE !== 'test') {
    prefetchedOnce = true
    setTimeout(() => prefetchIdle(), 600)
  }
  if (!authenticated) { invalidateCache(); prefetchedOnce = false }
  if (previous && !authenticated && route.meta.requiresAuth) {
    void router.replace({ name: 'login', query: { return: safeReturnPath(route.fullPath) } })
  }
})
</script>

<template>
  <AppShell v-if="session.authenticated && route.meta.requiresAuth" @refresh="refreshPage">
    <RouterView v-slot="{ Component }">
      <component :is="Component" ref="currentView" :key="`${route.path}:${revision}`" />
    </RouterView>
  </AppShell>
  <RouterView v-else />
</template>
