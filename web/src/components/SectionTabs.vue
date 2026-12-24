<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute } from 'vue-router'

type SectionKey = 'overview' | 'automation' | 'scripts'
interface SectionItem { label: string; to: string; names: string[]; paths: string[] }

const props = defineProps<{ section: SectionKey }>()

const sections: Record<SectionKey, { label: string; items: SectionItem[] }> = {
  overview: {
    label: '概览',
    items: [
      { label: '仪表盘', to: '/', names: ['dashboard'], paths: ['/'] },
      { label: '服务状态', to: '/service', names: ['service'], paths: ['/service'] },
    ],
  },
  automation: {
    label: '自动化',
    items: [
      { label: '任务', to: '/tasks', names: ['tasks', 'task-new', 'task-edit', 'task-config'], paths: ['/tasks'] },
      { label: '合集', to: '/collections', names: ['collections', 'collection'], paths: ['/collections'] },
      { label: '运行记录', to: '/runs', names: ['runs', 'run'], paths: ['/runs'] },
    ],
  },
  scripts: {
    label: '脚本与依赖',
    items: [
      { label: '脚本文件', to: '/scripts', names: ['scripts'], paths: ['/scripts'] },
      { label: '在线脚本', to: '/online-scripts', names: ['online-scripts'], paths: ['/online-scripts'] },
      { label: '运行环境', to: '/dependencies', names: ['dependencies'], paths: ['/dependencies'] },
    ],
  },
}

const route = useRoute()
const hasRouter = computed(() => Boolean(route))
const current = computed(() => sections[props.section])

function isActive(item: SectionItem): boolean {
  if (!route) return false
  const name = String(route.name ?? '')
  if (name) return item.names.includes(name) || route.path === item.to
  return item.paths.some(path => route.path === path || route.path.startsWith(`${path}/`))
}
</script>

<template>
  <nav v-if="hasRouter" class="section-tabs" :aria-label="`${current.label}模块`">
    <RouterLink
      v-for="item in current.items"
      :key="item.to"
      :to="item.to"
      :aria-current="isActive(item) ? 'page' : undefined"
    >{{ item.label }}</RouterLink>
  </nav>
</template>

<style scoped>
.section-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 2px;
  margin: 0 0 18px;
  border-bottom: 1px solid var(--line);
}
.section-tabs a {
  display: inline-flex;
  align-items: center;
  min-height: 42px;
  padding: 8px 14px;
  margin-bottom: -1px;
  border-bottom: 2px solid transparent;
  color: #6b7085;
  font-size: 14px;
  font-weight: 650;
  text-decoration: none;
}
.section-tabs a:hover { color: var(--primary); }
.section-tabs a[aria-current="page"] {
  color: var(--primary);
  border-bottom-color: var(--primary);
}
@media (max-width: 760px) {
  .section-tabs { flex-wrap: nowrap; overflow-x: auto; scrollbar-width: none; }
  .section-tabs > a { flex: 0 0 auto; }
}
</style>
