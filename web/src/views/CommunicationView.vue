<script setup lang="ts">
import { msg } from '../i18n'
import { useRoute, useRouter } from 'vue-router'
import NotificationsView from './NotificationsView.vue'
import BotsView from './BotsView.vue'

const route = useRoute()
const router = useRouter()

function switchTab(tab: 'channels' | 'deliveries') {
  void router.replace({
    path: '/notifications',
    query: tab === 'deliveries' ? { tab: 'deliveries' } : {},
  })
}
</script>

<template>
  <section class="communication-page" :aria-busy="false">
    <nav v-if="route.path !== '/bots'" class="page-tabs comm-tabs" role="tablist" :aria-label="msg('通知功能')">
      <button type="button" role="tab" :aria-selected="route.query.tab !== 'deliveries'" @click="switchTab('channels')">{{ msg('通知渠道') }}</button>
      <button type="button" role="tab" :aria-selected="route.query.tab === 'deliveries'" @click="switchTab('deliveries')">{{ msg('发送记录') }}</button>
    </nav>
    <NotificationsView v-if="route.path !== '/bots'" :show="route.query.tab === 'deliveries' ? 'deliveries' : 'channels'" />
    <BotsView v-else />
  </section>
</template>

<style scoped>
.communication-page { min-width: 0; }
.comm-tabs { margin-bottom: 16px; }
</style>
