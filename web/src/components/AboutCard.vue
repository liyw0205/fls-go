<script setup lang="ts">
import { msg } from '../i18n'
import { onMounted, ref } from 'vue'
import { ExternalLink } from '@lucide/vue'
import { formatDateTime } from '../datetime'

interface BuildInfo { version: string; commit: string; build_time: string; platform: string; go_version: string; web_sha256: string }
const build = ref<BuildInfo | null>(null)
onMounted(async () => {
  try {
    const r = await fetch('/api/v1/health', { cache: 'no-store' })
    const j = await r.json()
    if (j.ok) build.value = j.data
  } catch { /* ignore */ }
})
</script>

<template>
  <section class="settings-group about-card" :aria-label="msg('关于面板')">
    <h2 class="heading-6">{{ msg('关于 FLS Go') }}</h2>
    <p class="body-6">{{ msg('FLS Go 是签到和脚本自动化面板。你可以安排脚本定时运行、查找在线脚本，并通过通知渠道或机器人接收任务结果。') }}</p>
    <dl class="data-list" v-if="build">
      <div><dt>{{ msg('面板版本') }}</dt><dd>{{ build.version }}</dd></div>
      <div><dt>{{ msg('代码提交') }}</dt><dd class="mono">{{ build.commit.slice(0, 12) }}</dd></div>
      <div><dt>{{ msg('构建时间') }}</dt><dd>{{ formatDateTime(build.build_time) }}</dd></div>
      <div><dt>{{ msg('运行平台') }}</dt><dd>{{ build.platform }} · {{ build.go_version }}</dd></div>
    </dl>
    <dl class="data-list">
      <div><dt>{{ msg('开源仓库') }}</dt><dd><a href="https://github.com/liyw0205/fls-go" target="_blank" rel="noopener noreferrer">https://github.com/liyw0205/fls-go <ExternalLink :size="13" /></a></dd></div>
      <div><dt>{{ msg('作者 / 维护者') }}</dt><dd>liyw0205</dd></div>
      <div><dt>{{ msg('作者主页') }}</dt><dd><a href="https://github.com/liyw0205" target="_blank" rel="noopener noreferrer">https://github.com/liyw0205 <ExternalLink :size="13" /></a></dd></div>
    </dl>
  </section>
</template>

<style scoped>
.about-card .data-list a { display: inline-flex; align-items: center; gap: 4px; color: var(--primary, #2563eb); }
</style>
