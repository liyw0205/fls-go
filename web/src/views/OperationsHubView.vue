<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import LogsView from './LogsView.vue'
import BackupView from './BackupView.vue'
import EnvironmentView from './EnvironmentView.vue'

const route = useRoute()
const router = useRouter()
type Tab = 'logs' | 'backups' | 'environment'

function resolveTab(): Tab {
  if (route.path === '/backups') return 'backups'
  if (route.path === '/environment') return 'environment'
  if (route.query.tab === 'backups') return 'backups'
  if (route.query.tab === 'environment') return 'environment'
  return 'logs'
}

const active = ref<Tab>(resolveTab())
watch(() => [route.path, route.query.tab], () => { active.value = resolveTab() })

function select(tab: Tab) {
  active.value = tab
  void router.replace({ path: tab === 'backups' ? '/backups' : tab === 'environment' ? '/environment' : '/logs' })
}
</script>

<template>
  <section class="operations-hub" aria-labelledby="operations-hub-title">
    <div class="section-heading"><h1 id="operations-hub-title" class="heading-6">运维</h1></div>
    <nav class="page-tabs" role="tablist" aria-label="运维功能">
      <button type="button" role="tab" :aria-selected="active === 'logs'" @click="select('logs')">日志管理</button>
      <button type="button" role="tab" :aria-selected="active === 'backups'" @click="select('backups')">数据备份</button>
      <button type="button" role="tab" :aria-selected="active === 'environment'" @click="select('environment')">全局环境变量</button>
    </nav>
    <div v-show="active === 'logs'"><LogsView embedded /></div>
    <div v-show="active === 'backups'"><BackupView embedded /></div>
    <div v-show="active === 'environment'"><EnvironmentView embedded /></div>
  </section>
</template>

<style scoped>
.operations-hub { min-width: 0; }
</style>
