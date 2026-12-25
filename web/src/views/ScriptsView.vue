<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { ChevronLeft, ChevronRight, FileText, Folder, MoreHorizontal, Plus, RefreshCw, Search, X } from '@lucide/vue'
import { ApiError } from '../api'
import DirectoryCreator from '../components/DirectoryCreator.vue'
import ChangeEditor from '../components/ChangeEditor.vue'
import FileEditor from '../components/FileEditor.vue'
import ScriptImporter from '../components/ScriptImporter.vue'
import ScriptRepoPull from '../components/ScriptRepoPull.vue'
import ScriptDebug from '../components/ScriptDebug.vue'
import ScriptCopyDialog from '../components/ScriptCopyDialog.vue'
import { listScriptTree, parseScriptsSearch, readScriptFile, scriptDownloadURL, type ScriptEntry, type ScriptTree } from '../scripts'
import { useSessionStore } from '../session'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const result = ref<ScriptTree | null>(null)
const error = ref('')
const loading = ref(false)
const search = ref('')
const selection = ref({ path: '', file: '', q: '', page: 1 })
const openMenu = ref<string | null>(null)
const dialog = ref<{ kind: 'edit' | 'debug' | 'rename' | 'move' | 'delete'; entry: Pick<ScriptEntry, 'name' | 'path'> } | null>(null)
const copyEntry = ref<ScriptEntry | null>(null)
const createOpen = ref(false)
const createTab = ref<'file' | 'folder' | 'import' | 'repo'>('file')
const actionError = ref('')
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
const dialogTitle = computed(() => {
  const kind = dialog.value?.kind
  return kind === 'edit' ? '编辑' : kind === 'debug' ? '调试' : kind === 'rename' ? '重命名' : kind === 'move' ? '移动' : kind === 'delete' ? '删除' : ''
})
const moveBase = computed(() => {
  const current = dialog.value
  if (!current || current.kind !== 'move') return ''
  const parent = current.entry.path.split('/').slice(0, -1).join('/')
  return parent ? `${parent}/` : ''
})
let controller: AbortController | null = null
let generation = 0
function target(path: string, page = 1, q = '', file = '') {
  return { path: '/scripts', query: { ...(path ? { path } : {}), ...(page > 1 ? { page: String(page) } : {}), ...(q ? { q } : {}), ...(file ? { file } : {}) } }
}
async function refresh() {
  generation++
  controller?.abort()
  loading.value = false
  error.value = ''
  try { selection.value = parseScriptsSearch(route.fullPath.slice(route.path.length)) }
  catch (cause) { selection.value = { path: '', file: '', q: '', page: 1 }; error.value = cause instanceof ApiError ? cause.message : '目录路径有误，请重试。'; return }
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
  } catch (cause) { if (current()) error.value = cause instanceof ApiError ? cause.message : '无法加载脚本目录。' }
  finally { if (current()) loading.value = false }
}
function searchFiles() {
  const next = target(selection.value.path, 1, search.value.trim(), selection.value.file)
  try { parseScriptsSearch(router.resolve(next).fullPath.slice('/scripts'.length)) }
  catch { error.value = '搜索内容太长或包含不支持的字符。'; return }
  if (router.resolve(next).fullPath === route.fullPath) void refresh()
  else void router.replace(next)
}
function refreshPage() { void refresh() }
function fileSaved(path?: string) {
  createOpen.value = false
  if (!path) { void refresh(); return }
  void router.replace(target(path.split('/').slice(0, -1).join('/'), 1, '', path))
}
function openDialog(kind: 'edit' | 'debug' | 'rename' | 'move' | 'delete', entry: ScriptEntry) {
  openMenu.value = null
  actionError.value = ''
  dialog.value = { kind, entry }
}
function openCreate() {
  actionError.value = ''
  createTab.value = 'file'
  createOpen.value = true
}
function directoryCreated() { createOpen.value = false; void refresh() }
async function downloadEntry(entry: ScriptEntry) {
  openMenu.value = null
  actionError.value = ''
  if (entry.kind !== 'file') return
  try {
    const file = await readScriptFile(entry.path)
    const link = document.createElement('a')
    link.href = scriptDownloadURL(file)
    link.download = entry.name
    document.body.append(link)
    link.click()
    link.remove()
  } catch (cause) { actionError.value = cause instanceof ApiError ? cause.message : '无法下载该文件。' }
}
function closeAction() {
  dialog.value = null
  if (selection.value.file) void router.replace(target(selection.value.path, selection.value.page, selection.value.q))
}
function closeDialogs() {
  openMenu.value = null
  dialog.value = null
  copyEntry.value = null
  createOpen.value = false
}
watch(() => route.fullPath, () => {
  closeDialogs()
  void refresh()
  const path = selection.value.file
  if (path) dialog.value = { kind: 'edit', entry: { path, name: path.split('/').at(-1) ?? path } }
}, { immediate: true })
watch([() => session.instanceId, () => session.session], () => { closeDialogs(); void refresh() }, { flush: 'sync' })
onBeforeUnmount(() => { generation++; controller?.abort() })
defineExpose({ refresh: refreshPage })
</script>

<template>
  <section class="scripts-page" aria-labelledby="scripts-title" :aria-busy="loading" @click="openMenu = null">
    <div class="section-heading"><h1 id="scripts-title" class="heading-6">脚本文件</h1><button type="button" class="icon-button" title="刷新脚本目录" aria-label="刷新脚本目录" :disabled="loading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" /></button></div>
    <nav v-if="result" class="script-breadcrumbs body-6" aria-label="脚本路径">
      <template v-for="(crumb, index) in result.breadcrumbs" :key="crumb.path"><span v-if="index" aria-hidden="true">/</span><RouterLink :to="target(crumb.path)" :aria-current="crumb.path === result.path ? 'location' : undefined">{{ crumb.name }}</RouterLink></template>
    </nav>
    <div class="script-toolbar">
      <form class="script-search" role="search" @submit.prevent="searchFiles">
        <div class="field"><label for="script-search">搜索文件</label><input id="script-search" v-model="search" type="search" autocomplete="off" /></div>
        <button type="submit" class="button-sm script-search-button" :disabled="loading"><Search :size="16" aria-hidden="true" />搜索</button>
      </form>
      <button type="button" class="primary-action button-sm script-create" @click="openCreate"><Plus :size="16" aria-hidden="true" />新建</button>
    </div>
    <p v-if="loading && !result" class="body-6" role="status">正在加载目录</p>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <p v-if="actionError" class="error body-6" role="alert">{{ actionError }}</p>
    <template v-if="result && !error">
      <p class="body-6">{{ result.total }} 项 · 第 {{ result.page }} / {{ pages }} 页</p>
      <p v-if="!result.items.length" class="body-6">{{ selection.q ? '没有符合条件的文件' : '目录为空' }}</p>
      <ul class="script-list" aria-label="脚本目录">
        <li v-for="entry in result.items" :key="entry.path">
          <div class="script-row-main">
            <Folder v-if="entry.kind === 'directory'" :size="20" aria-hidden="true" /><FileText v-else :size="20" aria-hidden="true" />
            <RouterLink v-if="entry.kind === 'directory' || entry.kind === 'file'" class="body-5 script-name" :to="entry.kind === 'directory' ? target(entry.path) : target(selection.path, selection.page, selection.q, entry.path)" :aria-current="entry.path === selection.file ? 'true' : undefined">{{ entry.name }}</RouterLink><span v-else class="body-5 script-name">{{ entry.name }}</span>
            <span class="body-6 script-size">{{ entry.kind === 'directory' ? '目录' : entry.kind === 'file' ? `${entry.size} 字节` : '无法打开' }}</span>
            <time class="body-6">{{ new Date(entry.modified_at).toLocaleString('zh-CN', { hour12: false }) }}</time>
          </div>
          <div v-if="entry.kind === 'directory' || entry.kind === 'file'" class="script-row-actions">
            <button v-if="entry.kind === 'file'" type="button" class="button-sm script-action" :aria-label="`编辑 ${entry.name}`" @click="openDialog('edit', entry)">编辑</button>
            <button type="button" class="button-sm script-action" :aria-label="`重命名 ${entry.name}`" @click="openDialog('rename', entry)">重命名</button>
            <button v-if="entry.kind === 'file'" type="button" class="button-sm script-action" :aria-label="`调试 ${entry.name}`" @click="openDialog('debug', entry)">调试</button>
            <div class="script-menu" @click.stop @keydown.esc.stop.prevent="openMenu = null">
              <button class="icon-button" type="button" :aria-label="`更多脚本操作 ${entry.name}`" :aria-expanded="openMenu === entry.path" :title="`更多脚本操作 ${entry.name}`" @click="openMenu = openMenu === entry.path ? null : entry.path"><MoreHorizontal :size="18" aria-hidden="true" /></button>
              <div v-if="openMenu === entry.path" class="script-menu-items" role="group" :aria-label="`${entry.name} 操作`">
                <button type="button" @click="openMenu = null; copyEntry = entry">复制</button>
                <button type="button" @click="openDialog('move', entry)">移动</button>
                <button v-if="entry.kind === 'file'" type="button" @click="downloadEntry(entry)">下载</button>
                <button class="danger" type="button" @click="openDialog('delete', entry)">删除</button>
              </div>
            </div>
          </div>
        </li>
      </ul>
      <nav class="script-pagination" aria-label="脚本分页"><button type="button" class="icon-button" title="上一页" aria-label="上一页" :disabled="selection.page <= 1" @click="router.replace(target(selection.path, selection.page - 1, selection.q, selection.file))"><ChevronLeft :size="18" aria-hidden="true" /></button><span class="body-6">{{ selection.page }} / {{ pages }}</span><button type="button" class="icon-button" title="下一页" aria-label="下一页" :disabled="selection.page >= pages" @click="router.replace(target(selection.path, selection.page + 1, selection.q, selection.file))"><ChevronRight :size="18" aria-hidden="true" /></button></nav>
    </template>
    <Teleport to="body">
      <div v-if="dialog" class="dialog-overlay" @click.self="dialog.kind !== 'edit' && closeAction()">
        <section class="dialog-card wide script-dialog" role="dialog" aria-modal="true" aria-labelledby="script-dialog-title">
          <header class="dialog-heading">
            <div><p class="dialog-kicker">脚本文件</p><h2 id="script-dialog-title" class="title-2">{{ dialogTitle }} {{ dialog.entry.name }}</h2></div>
            <button class="icon-button" type="button" aria-label="关闭脚本操作" title="关闭脚本操作" @click="closeAction"><X :size="18" aria-hidden="true" /></button>
          </header>
          <div class="dialog-body">
            <FileEditor v-if="dialog.kind === 'edit'" :path="dialog.entry.path" :create-directory="result && !error ? selection.path : undefined" @saved="fileSaved" />
            <ScriptDebug v-else-if="dialog.kind === 'debug'" :path="dialog.entry.path" />
            <ChangeEditor v-else :initial-path="dialog.entry.path" :initial-action="dialog.kind === 'delete' ? 'delete' : 'rename'" :initial-destination="dialog.kind === 'move' ? moveBase : ''" :lock-action="true" :directory="selection.path" @changed="refresh" />
          </div>
        </section>
      </div>
      <div v-if="createOpen" class="dialog-overlay" @click.self="createOpen = false">
        <section class="dialog-card wide" role="dialog" aria-modal="true" aria-labelledby="script-create-title">
          <header class="dialog-heading">
            <div><p class="dialog-kicker">脚本文件</p><h2 id="script-create-title" class="title-2">新建</h2></div>
            <button class="icon-button" type="button" aria-label="关闭新建" title="关闭新建" @click="createOpen = false"><X :size="18" aria-hidden="true" /></button>
          </header>
          <div class="dialog-body">
            <p class="body-6">当前目录：<span class="mono">{{ selection.path || 'scripts' }}</span></p>
            <nav class="create-tabs" role="tablist" aria-label="新建方式">
              <button type="button" role="tab" :aria-selected="createTab === 'file'" @click="createTab = 'file'">新建文本文件</button>
              <button type="button" role="tab" :aria-selected="createTab === 'folder'" @click="createTab = 'folder'">新建文件夹</button>
              <button type="button" role="tab" :aria-selected="createTab === 'import'" @click="createTab = 'import'">导入文件</button>
              <button type="button" role="tab" :aria-selected="createTab === 'repo'" @click="createTab = 'repo'">从仓库拉取</button>
            </nav>
            <FileEditor v-if="createTab === 'file' && result && !error" :create-directory="selection.path" @saved="fileSaved" />
            <DirectoryCreator v-if="createTab === 'folder' && result && !error" :directory="selection.path" @created="directoryCreated" />
            <ScriptImporter v-else-if="createTab === 'import' && result && !error" :directory="selection.path" />
            <ScriptRepoPull v-else-if="createTab === 'repo' && result && !error" :directory="selection.path" />
          </div>
          <div class="dialog-actions"><button class="button-sm" type="button" @click="createOpen = false">关闭</button></div>
        </section>
      </div>
      <ScriptCopyDialog v-if="copyEntry" :path="copyEntry.path" :directory="selection.path" @done="refresh" @close="copyEntry = null" />
    </Teleport>
  </section>
</template>

<style scoped>
.scripts-page { min-width: 0; }
a { color: #056451; }
.script-breadcrumbs { display: flex; flex-wrap: wrap; gap: 8px; margin: 0 0 16px; padding: 10px 14px; border: 1px solid var(--line); border-radius: 8px; background: var(--surface); }
.script-breadcrumbs a { overflow-wrap: anywhere; min-width: 0; }
.script-toolbar { display: flex; align-items: end; gap: 10px; margin-bottom: 16px; }
.script-search { display: flex; align-items: end; gap: 8px; flex: 0 1 420px; min-width: 0; }
.script-search .field { flex: 1; min-width: 0; }
.script-search .field input { min-height: 36px; height: 36px; padding: 5px 10px; font-size: 13px; }
.script-search-button { padding: 6px 10px; font-size: 13px; line-height: 18px; min-height: 36px; height: 36px; white-space: nowrap; }
.script-create { padding: 6px 12px; font-size: 13px; line-height: 18px; min-height: 36px; height: 36px; white-space: nowrap; }
.script-list { list-style: none; margin: 0; padding: 0; }
.script-list li { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px 12px; border-top: 1px solid #dfe2e7; padding: 10px 0; }
.script-row-main { display: grid; grid-template-columns: 20px minmax(0, 1fr) auto auto; gap: 12px; align-items: center; flex: 1 1 320px; min-width: 0; }
.script-row-actions { margin-left: auto; display: flex; flex-wrap: wrap; align-items: center; gap: 4px; min-width: 0; }
.script-action { padding: 4px 8px; min-height: 36px; }
.script-name, time { overflow-wrap: anywhere; min-width: 0; }
.script-size, time { color: #60646c; }
.script-menu { position: relative; }
.script-menu-items { position: absolute; right: 0; top: 100%; z-index: 20; display: grid; min-width: 116px; padding: 4px; border: 1px solid var(--line); border-radius: 10px; background: var(--surface); box-shadow: 0 12px 30px -12px rgba(24, 32, 45, .28); }
.script-menu-items button { display: flex; align-items: center; gap: 8px; padding: 8px 10px; border: 0; border-radius: 6px; background: transparent; color: inherit; font-size: 13px; text-align: left; cursor: pointer; }
.script-menu-items button:hover { background: rgba(5, 100, 81, .08); }
.script-menu-items .danger { color: #b92f4a; }
.script-pagination { display: flex; align-items: center; justify-content: flex-end; gap: 12px; margin-top: 16px; }
.script-dialog .dialog-body { padding-bottom: 4px; }
.script-dialog { grid-template-rows: auto minmax(0, 1fr); }
.script-dialog :deep(.change-editor) { border-top: 0; margin-top: 0; padding-top: 0; }
.script-dialog :deep(.file-editor), .script-dialog :deep(.script-debug) { border-top: 0; margin-top: 0; padding-top: 0; }
.create-tabs { display: flex; flex-wrap: wrap; gap: 6px; }
.create-tabs button { padding: 6px 12px; border: 1px solid var(--line); border-radius: 999px; background: transparent; color: inherit; font-size: 13px; cursor: pointer; }
.create-tabs button[aria-selected="true"] { border-color: var(--primary); color: var(--primary); font-weight: 600; }
.dialog-body :deep(.section-heading) { margin-top: 4px; }
.dialog-body :deep(.script-import) { border-top: 0; margin-top: 0; padding-top: 0; }
.dialog-body :deep(.script-repo) { border-top: 0; margin-top: 0; padding-top: 0; }
.dialog-body :deep(.directory-creator) { border-top: 0; margin-top: 0; padding-top: 0; }
@media (max-width: 760px) { .script-row-main { grid-template-columns: 20px minmax(0, 1fr); gap: 4px 12px; } .script-size, time { grid-column: 2; } }
</style>
