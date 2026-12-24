<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { History } from '@lucide/vue'
import NotificationsView from './NotificationsView.vue'
import BotsView from './BotsView.vue'

const route = useRoute()
const router = useRouter()
const showDeliveries = ref(route.query.tab === 'deliveries')

watch(() => [route.path, route.query.tab], () => {
  if (route.path === '/bots') showDeliveries.value = false
  else showDeliveries.value = route.query.tab === 'deliveries'
})

function toggleDeliveries() {
  showDeliveries.value = !showDeliveries.value
  void router.replace({
    path: '/notifications',
    query: showDeliveries.value ? { tab: 'deliveries' } : {},
  })
}
</script>

<template>
  <section class="communication-page" :aria-busy="false">
    <div class="comm-topbar" v-if="route.path !== '/bots'">
      <button type="button" class="button-sm" :aria-pressed="showDeliveries" @click="toggleDeliveries">
        <History :size="15" aria-hidden="true" />{{ showDeliveries ? '返回通知渠道' : '投递记录' }}
      </button>
    </div>
    <NotificationsView v-if="route.path !== '/bots'" :show="showDeliveries ? 'deliveries' : 'channels'" />
    <BotsView v-else />
  </section>
</template>

<style scoped>
.communication-page { min-width: 0; }
.comm-topbar { display: flex; justify-content: flex-end; margin-bottom: 8px; }
</style>
