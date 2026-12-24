<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { listProxies, type ProxyConfig } from '../proxies'
import { getServiceProxies, saveServiceProxies, type ProxyBindings } from '../service-proxies'

const props = defineProps<{ compact?: boolean }>()
const items = ref<ProxyConfig[]>([])
const bindings = ref<ProxyBindings>({ panel_update: '', online_scripts: '', notify: '', bots: '', auth_telegram: '' })
const loading = ref(false)
const saving = ref(false)
const message = ref('')
const error = ref('')

const fields: { key: string; label: string; hint: string }[] = [
  { key: 'panel_update', label: '面板更新', hint: '用于获取版本列表、测速和下载更新包（网络代理或 GitHub 加速源均可）' },
  { key: 'online_scripts', label: '在线脚本', hint: '用于刷新在线脚本目录、下载脚本文件、Git 克隆和安装依赖（GitHub 类型代理会作为下载加速前缀）' },
  { key: 'notify', label: '通知渠道', hint: '用于 Telegram、Webhook 等通知渠道发送消息（网络代理 http/socks5）' },
  { key: 'bots', label: 'Telegram 机器人', hint: '用于 Telegram / QQ 机器人与平台通信（网络代理 http/socks5）' },
  { key: 'auth_telegram', label: '账号安全 Telegram 验证', hint: '用于登录二次验证时发送 Telegram 验证码（网络代理 http/socks5）' },
]

async function load() {
  loading.value = true
  error.value = ''
  try {
    const [p, b] = await Promise.all([listProxies(1, ''), getServiceProxies()])
    items.value = p.items
    bindings.value = { panel_update: b.panel_update || '', online_scripts: b.online_scripts || '', notify: b.notify || '', bots: b.bots || '', auth_telegram: b.auth_telegram || '' }
  } catch (e) {
    error.value = e instanceof Error ? e.message : '加载代理配置失败'
  } finally {
    loading.value = false
  }
}

async function save() {
  saving.value = true
  message.value = ''
  error.value = ''
  try {
    bindings.value = await saveServiceProxies(bindings.value)
    message.value = '代理配置已保存并立即生效'
  } catch (e) {
    error.value = e instanceof Error ? e.message : '保存失败'
  } finally {
    saving.value = false
  }
}

onMounted(load)
void props
</script>

<template>
  <section class="service-proxy-box" aria-label="其他功能代理绑定">
    <div class="box-head">
      <h3 class="heading-6">功能模块代理总览</h3>
      <span class="caption-2">除任务外，为以下功能单独指定代理（默认直连）</span>
    </div>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <p v-if="message" class="success body-6" role="status">{{ message }}</p>
    <div class="binding-grid">
      <div v-for="f in fields" :key="f.key" class="field binding-item">
        <label :for="'sp-' + f.key">{{ f.label }}</label>
        <select :id="'sp-' + f.key" v-model="bindings[f.key]" :disabled="loading || saving">
          <option value="">直连（不使用代理）</option>
          <option v-for="p in items" :key="p.id" :value="p.id" :disabled="!p.enabled">
            {{ p.name }}（{{ p.type === 'github' ? 'GitHub 加速' : p.type }}）{{ p.enabled ? '' : '·已停用' }}
          </option>
        </select>
        <small v-if="!compact" class="caption-2">{{ f.hint }}</small>
      </div>
    </div>
    <div class="actions">
      <button type="button" class="button-sm primary-button" :disabled="loading || saving" @click="save">{{ saving ? '保存中…' : '保存代理配置' }}</button>
    </div>
  </section>
</template>

<style scoped>
.service-proxy-box { margin-bottom: 20px; padding: 16px; border: 1px solid var(--line, #dfe2e7); border-radius: 10px; background: #fff; }
.box-head { display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 8px; margin-bottom: 12px; }
.box-head h3 { margin: 0; }
.binding-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(230px, 1fr)); gap: 12px; }
.binding-item { display: flex; flex-direction: column; gap: 5px; }
.binding-item label { font-weight: 600; font-size: 13px; }
.binding-item small { color: #6b7280; line-height: 1.4; }
.actions { margin-top: 14px; }
</style>
