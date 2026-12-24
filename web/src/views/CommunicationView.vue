<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import NotificationsView from './NotificationsView.vue'
import BotsView from './BotsView.vue'

const route = useRoute()
const router = useRouter()
type Tab = 'channels' | 'deliveries' | 'bots'
const active = ref<Tab>('channels')

function resolveTab(): Tab {
  if (route.path === '/bots') return 'bots'
  if (route.query.tab === 'bots') return 'bots'
  return route.query.tab === 'deliveries' ? 'deliveries' : 'channels'
}

watch(() => [route.path, route.query.tab], () => { active.value = resolveTab() }, { immediate: true })

function select(tab: Tab) {
  active.value = tab
  if (tab === 'bots') { void router.replace({ path: '/bots' }); return }
  void router.replace({ path: '/notifications', query: tab === 'deliveries' ? { tab: 'deliveries' } : {} })
}
</script>

<template>
  <section class="communication-page" aria-labelledby="communication-title">
    <div class="section-heading"><h1 id="communication-title" class="heading-6">通知与机器人</h1></div>
    <nav class="page-tabs" role="tablist" aria-label="通知功能">
      <button type="button" role="tab" :aria-selected="active === 'channels'" @click="select('channels')">通知渠道</button>
      <button type="button" role="tab" :aria-selected="active === 'deliveries'" @click="select('deliveries')">投递记录</button>
      <button type="button" role="tab" :aria-selected="active === 'bots'" @click="select('bots')">机器人</button>
    </nav>
    <div v-show="active !== 'bots'"><NotificationsView :show="active === 'deliveries' ? 'deliveries' : 'channels'" /></div>
    <div v-show="active === 'bots'"><BotsView embedded /></div>
  </section>
</template>

<style scoped>
.communication-page { min-width: 0; }
</style>
