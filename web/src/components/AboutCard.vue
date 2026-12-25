<script setup lang="ts">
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
  <section class="settings-group about-card" aria-label="关于面板">
    <h2 class="heading-6">关于 FLS Go</h2>
    <p class="caption-2">FLS（签到与脚本自动化面板）的现代 Go 重构版本，单二进制内嵌前端，支持多脚本任务调度、在线脚本目录、Bot 与多渠道通知。</p>
    <dl class="data-list" v-if="build">
      <div><dt>面板版本</dt><dd>{{ build.version }}</dd></div>
      <div><dt>代码提交</dt><dd class="mono">{{ build.commit.slice(0, 12) }}</dd></div>
      <div><dt>构建时间</dt><dd>{{ formatDateTime(build.build_time) }}</dd></div>
      <div><dt>运行平台</dt><dd>{{ build.platform }} · {{ build.go_version }}</dd></div>
    </dl>
    <dl class="data-list">
      <div><dt>开源仓库</dt><dd><a href="https://github.com/liyw0205/fls-go" target="_blank" rel="noopener noreferrer">https://github.com/liyw0205/fls-go <ExternalLink :size="13" /></a></dd></div>
      <div><dt>作者 / 维护者</dt><dd>liyw0205</dd></div>
      <div><dt>作者主页</dt><dd><a href="https://github.com/liyw0205" target="_blank" rel="noopener noreferrer">https://github.com/liyw0205 <ExternalLink :size="13" /></a></dd></div>
    </dl>
  </section>
</template>

<style scoped>
.about-card .data-list a { display: inline-flex; align-items: center; gap: 4px; color: var(--primary, #2563eb); }
</style>
