<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { ChevronLeft, ChevronRight, FileText, Folder, RefreshCw, Search } from '@lucide/vue'
import { ApiError } from '../api'
import DirectoryCreator from '../components/DirectoryCreator.vue'
import ChangeEditor from '../components/ChangeEditor.vue'
import FileEditor from '../components/FileEditor.vue'
import ScriptImporter from '../components/ScriptImporter.vue'
import ScriptRepoPull from '../components/ScriptRepoPull.vue'
import ScriptDebug from '../components/ScriptDebug.vue'
import { listScriptTree, parseScriptsSearch, type ScriptTree } from '../scripts'
import { useSessionStore } from '../session'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const result = ref<ScriptTree | null>(null)
const error = ref('')
const loading = ref(false)
const search = ref('')
const selection = ref({ path: '', file: '', q: '', page: 1 })
const editor = ref<InstanceType<typeof FileEditor> | null>(null)
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
let controller: AbortController | null = null
let generation = 0
function target(path: string, page = 1, q = '', file = '') {
  return { path: '/scripts', query: { ...(path ? { path } : {}), ...(page > 1 ? { page: String(page) } : {}), ...(q ? { q } : {}), ...(file ? { file } : {}) } }
}
async function refresh() {
  generation++
  controller?.abort()
  result.value = null
  loading.value = false
  error.value = ''
  try { selection.value = parseScriptsSearch(route.fullPath.slice(route.path.length)) }
  catch (cause) { selection.value = { path: '', file: '', q: '', page: 1 }; error.value = cause instanceof ApiError ? cause.message : '目录参数无效。'; return }
  search.value = selection.value.q
  if (!session.authenticated) return
  const epoch = generation
  const scope = { instance: session.instanceId, session: session.session }
  controller = new AbortController()
  const signal = controller.signal
  const current = () => generation === epoch && !signal.aborted && scope.instance === session.instanceId && scope.session === session.session
  loading.value = true
  try {
    const value = await listScriptTree({ ...selection.value, pageSize: 20 }, signal)
    if (!current()) return
    result.value = value
    if (selection.value.page > pages.value) void router.replace(target(selection.value.path, pages.value, selection.value.q, selection.value.file))
  } catch (cause) { if (current()) error.value = cause instanceof ApiError ? cause.message : '无法读取脚本目录。' }
  finally { if (current()) loading.value = false }
}
function searchFiles() {
  const next = target(selection.value.path, 1, search.value.trim(), selection.value.file)
  try { parseScriptsSearch(router.resolve(next).fullPath.slice('/scripts'.length)) }
  catch { error.value = '搜索词不能超过 200 字节，且不能包含无效字符。'; return }
  if (router.resolve(next).fullPath === route.fullPath) void refresh()
  else void router.replace(next)
}
function refreshPage() { void refresh(); void editor.value?.refresh() }
function fileSaved(path?: string) {
  if (path) void router.replace(target(path.split('/').slice(0, -1).join('/'), 1, '', path))
  else void refresh()
}
watch(() => route.fullPath, refresh, { immediate: true })
watch([() => session.instanceId, () => session.session], refresh, { flush: 'sync' })
onBeforeUnmount(() => { generation++; controller?.abort() })
defineExpose({ refresh: refreshPage })
</script>

<template>
  <section class="scripts-page" aria-labelledby="scripts-title" :aria-busy="loading">
    <div class="section-heading"><h1 id="scripts-title" class="heading-6">脚本文件</h1><button type="button" class="icon-button" title="刷新脚本目录" aria-label="刷新脚本目录" :disabled="loading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" /></button></div>
    <nav v-if="result" class="script-breadcrumbs body-6" aria-label="脚本路径"><template v-for="(crumb, index) in result.breadcrumbs" :key="crumb.path"><span v-if="index" aria-hidden="true">/</span><RouterLink :to="target(crumb.path)" :aria-current="crumb.path === result.path ? 'location' : undefined">{{ crumb.name }}</RouterLink></template></nav>
    <DirectoryCreator v-if="result && !error" :directory="selection.path" @created="refresh" />
    <ScriptImporter v-if="result && !error" :directory="selection.path" />
    <ScriptRepoPull v-if="result && !error" :directory="selection.path" />
    <form class="script-search" role="search" @submit.prevent="searchFiles"><div class="field"><label for="script-search">搜索文件</label><input id="script-search" v-model="search" type="search" autocomplete="off" /></div><button type="submit" class="button-sm" :disabled="loading"><Search :size="18" aria-hidden="true" />搜索</button></form>
    <p v-if="loading" class="body-6" role="status">正在读取目录</p>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <template v-if="result && !error && !loading">
      <p class="body-6">{{ result.total }} 项 · 第 {{ result.page }} / {{ pages }} 页</p>
      <p v-if="!result.items.length" class="body-6">{{ selection.q ? '没有符合条件的文件' : '目录为空' }}</p>
      <ul class="script-list" aria-label="脚本目录"><li v-for="entry in result.items" :key="entry.path">
        <Folder v-if="entry.kind === 'directory'" :size="20" aria-hidden="true" /><FileText v-else :size="20" aria-hidden="true" />
        <RouterLink v-if="entry.kind === 'directory' || entry.kind === 'file'" class="body-5 script-name" :to="entry.kind === 'directory' ? target(entry.path) : target(selection.path, selection.page, selection.q, entry.path)" :aria-current="entry.path === selection.file ? 'true' : undefined">{{ entry.name }}</RouterLink><span v-else class="body-5 script-name">{{ entry.name }}</span>
        <span class="body-6 script-size">{{ entry.kind === 'directory' ? '目录' : entry.kind === 'file' ? `${entry.size} 字节` : '不可读取' }}</span><time class="body-6">{{ entry.modified_at }}</time>
      </li></ul>
      <nav class="script-pagination" aria-label="脚本分页"><button type="button" class="icon-button" title="上一页" aria-label="上一页" :disabled="selection.page <= 1" @click="router.replace(target(selection.path, selection.page - 1, selection.q, selection.file))"><ChevronLeft :size="18" aria-hidden="true" /></button><span class="body-6">{{ selection.page }} / {{ pages }}</span><button type="button" class="icon-button" title="下一页" aria-label="下一页" :disabled="selection.page >= pages" @click="router.replace(target(selection.path, selection.page + 1, selection.q, selection.file))"><ChevronRight :size="18" aria-hidden="true" /></button></nav>
    </template>
    <FileEditor ref="editor" :path="selection.file || undefined" :create-directory="result && !error ? selection.path : undefined" @saved="fileSaved" />
    <ScriptDebug v-if="selection.file" :path="selection.file" />
    <ChangeEditor v-if="session.authenticated" :initial-path="selection.file || selection.path || undefined" :directory="selection.path" />
  </section>
</template>

<style scoped>
.scripts-page { min-width: 0; }
a { color: #056451; }
.script-breadcrumbs { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 20px; }
.script-breadcrumbs a { overflow-wrap: anywhere; min-width: 0; }
.script-search { display: flex; align-items: end; gap: 12px; }
.script-search .field { flex: 1; min-width: 0; }
.script-list { list-style: none; margin: 0; padding: 0; }
.script-list li { display: grid; grid-template-columns: 20px minmax(0, 1fr) 120px 220px; gap: 12px; align-items: center; border-top: 1px solid #dfe2e7; padding: 12px 0; }
.script-name, time { overflow-wrap: anywhere; min-width: 0; }
.script-size, time { color: #60646c; }
.script-pagination { display: flex; align-items: center; justify-content: flex-end; gap: 12px; margin-top: 16px; }
@media (max-width: 760px) { .script-list li { grid-template-columns: 20px minmax(0, 1fr); gap: 8px 12px; } .script-size, time { grid-column: 2; } }
</style>
