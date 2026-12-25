<script setup lang="ts">
import { watch } from 'vue'
import { RouterView, useRoute, useRouter } from 'vue-router'
import AppShell from './components/AppShell.vue'
import { useSessionStore } from './session'
import { safeReturnPath } from './router'
import { prefetchIdle, invalidateCache } from './page-cache'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()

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
  <AppShell v-if="session.authenticated && route.meta.requiresAuth">
    <RouterView v-slot="{ Component }">
      <component :is="Component" :key="route.path" />
    </RouterView>
  </AppShell>
  <RouterView v-else />
</template>
