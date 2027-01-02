<script setup lang="ts">
import { msg } from '../i18n'
import { onMounted, ref } from 'vue'
import { ensureProxyCache } from '../service-proxy-cache'
import GithubAccelSelect from './GithubAccelSelect.vue'
import ProxyScopeSelect from './ProxyScopeSelect.vue'

defineProps<{ compact?: boolean }>()
const loading = ref(false)
const message = ref('')
const error = ref('')

const accelFields: { key: string; label: string; hint: string }[] = [
  { key: 'panel_update', label: '面板更新', hint: '用于获取版本列表与下载更新包（可选直连、内置 GitHub 加速源或 HTTP/SOCKS 代理）' },
  { key: 'online_scripts', label: '在线脚本', hint: '用于刷新在线脚本目录、拉取脚本文件与克隆仓库' },
]
const networkFields: { key: string; label: string; hint: string }[] = [
  { key: 'bots', label: 'Telegram 机器人', hint: '用于机器人与平台通信（仅选择代理列表里的 HTTP/SOCKS 网络代理）' },
  { key: 'auth_telegram', label: '账号安全 Telegram 验证', hint: '用于登录二次验证发送 Telegram 验证码（仅网络代理）' },
  { key: 'backup', label: 'WebDAV 备份', hint: '用于上传/下载 WebDAV 备份（仅网络代理；不设置时直连）' },
]

async function load() {
  loading.value = true
  error.value = ''
  try {
    await ensureProxyCache(true)
    message.value = ''
  } catch (e) {
    error.value = e instanceof Error ? e.message : '加载代理配置失败'
  } finally {
    loading.value = false
  }
}

function syncLocal(scope: string, value: string) {
  void scope
  void value
  message.value = '代理配置已保存并立即生效'
}

onMounted(load)
</script>

<template>
  <section class="service-proxy-box" :aria-label="msg('其他功能代理绑定')">
    <div class="box-head">
      <h3 class="heading-6">{{ msg('功能模块代理总览') }}</h3>
      <span class="caption-2">{{ msg('除任务外，为以下功能单独指定下载加速源或网络代理（默认直连）') }}</span>
    </div>
    <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
    <p v-if="message" class="success body-6" role="status">{{ msg(message) }}</p>
    <div class="binding-grid">
      <div v-for="f in accelFields" :key="f.key" class="field binding-item">
        <label>{{ msg(f.label) }}</label>
        <GithubAccelSelect :scope="f.key" :label="msg(f.label)" @saved="(v: string) => syncLocal(f.key, v)" />
        <small v-if="!compact" class="caption-2">{{ msg(f.hint) }}</small>
      </div>
      <div v-for="f in networkFields" :key="f.key" class="field binding-item">
        <label>{{ msg(f.label) }}</label>
        <ProxyScopeSelect :scope="f.key" :label="msg(f.label)" hint="" @saved="(v: string) => syncLocal(f.key, v)" />
        <small v-if="!compact" class="caption-2">{{ msg(f.hint) }}</small>
      </div>
    </div>
    <div class="actions">
      <button type="button" class="button-sm" :disabled="loading" @click="load">{{ msg('刷新代理绑定') }}</button>
    </div>
  </section>
</template>

<style scoped>
.service-proxy-box { margin-bottom: 20px; padding: 16px; border: 1px solid var(--line, #dfe2e7); border-radius: 10px; background: #fff; }
.box-head { display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 8px; margin-bottom: 12px; }
.box-head h3 { margin: 0; }
.binding-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 230px), 1fr)); gap: 14px; }
.binding-item { display: flex; flex-direction: column; gap: 5px; margin: 0; }
.binding-item > label { font-weight: 600; font-size: 13px; }
.binding-item small { color: #6b7280; line-height: 1.4; }
.binding-item :deep(.proxy-scope-wrap) { margin: 0; max-width: none; }
.actions { margin-top: 14px; }
</style>
