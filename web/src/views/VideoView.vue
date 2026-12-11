<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ExternalLink, Film, Pencil, RefreshCw, Search, Trash2, X } from '@lucide/vue'
import { RouterLink } from 'vue-router'
import { ApiError, newRequestRef, type RequestRef } from '../api'
import { useSessionStore } from '../session'
import {
  createVideoFavorite,
  deleteVideoFavorite,
  favoriteFromOperation,
  getVideoSources,
  listVideoFavorites,
  normalizeVideoTitle,
  normalizeVideoURL,
  updateVideoFavorite,
  type VideoFavorite,
  type VideoFavoritePage,
  type VideoSource,
} from '../video'

const session = useSessionStore()
const source = ref<VideoSource | null>(null)
const result = ref<VideoFavoritePage | null>(null)
const loading = ref(false)
const error = ref('')
const notice = ref('')
const searchError = ref('')
const query = ref({ page: 1, pageSize: 20, q: '' })
const searchDraft = ref('')
const formTitle = ref('')
const formURL = ref('')
const formError = ref('')
const editId = ref<string | null>(null)
const editTitle = ref('')
const editError = ref('')
const writePending = ref(false)
const blockedWrite = ref(false)
const writeError = ref('')
const original = ref<RequestRef | null>(null)
const deleteTarget = ref<VideoFavorite | null>(null)
const deleteError = ref('')
const dialog = ref<HTMLElement | null>(null)
let deleteButton: HTMLElement | null = null
let readController: AbortController | null = null
let generation = 0
let writeGeneration = 0
let inertLayout: HTMLElement | null = null

const totalPages = computed(() => result.value ? Math.max(1, Math.ceil(result.value.total / result.value.page_size)) : 1)
const filtered = computed(() => Boolean(query.value.q))
const empty = computed(() => !loading.value && !error.value && result.value !== null && result.value.items.length === 0)
const busy = computed(() => loading.value || writePending.value)

function safeMessage(cause: unknown): string {
  return cause instanceof ApiError ? cause.message : '无法读取视频源数据，请稍后重试。'
}

function stopRead() {
  generation++
  readController?.abort()
  readController = null
  loading.value = false
}

function clearPrivateState() {
  stopRead()
  writeGeneration++
  writePending.value = false
  source.value = null
  result.value = null
  error.value = ''
  notice.value = ''
  searchError.value = ''
  formTitle.value = ''
  formURL.value = ''
  formError.value = ''
  editId.value = null
  editTitle.value = ''
  editError.value = ''
  writeError.value = ''
  original.value = null
  blockedWrite.value = false
  closeDelete(false)
}

async function loadFavorites(clearSource = false) {
  stopRead()
  const epoch = generation
  readController = new AbortController()
  const signal = readController.signal
  loading.value = true
  error.value = ''
  searchError.value = ''
  if (clearSource) {
    source.value = null
    result.value = null
  }
  try {
    if (!source.value) source.value = await getVideoSources(signal)
    if (epoch !== generation || signal.aborted) return
    const page = await listVideoFavorites({ page: query.value.page, pageSize: query.value.pageSize, q: query.value.q }, signal)
    if (epoch !== generation || signal.aborted) return
    result.value = page
    if (page.items.length === 0 && page.total > 0 && query.value.page > 1) {
      const last = Math.max(1, Math.ceil(page.total / page.page_size))
      if (query.value.page <= last) throw new ApiError('read_error')
      query.value = { ...query.value, page: last }
      await loadFavorites()
    }
  } catch (cause) {
    if (epoch !== generation || signal.aborted) return
    error.value = safeMessage(cause)
    result.value = null
  } finally {
    if (epoch === generation) loading.value = false
  }
}

async function refresh(clearSource = false) {
  if (busy.value) return
  const recovering = blockedWrite.value
  await loadFavorites(clearSource)
  if (recovering && !loading.value && !error.value) {
    blockedWrite.value = false
    writeError.value = ''
    original.value = null
  }
}

function applySearch() {
  if (writePending.value) return
  const q = searchDraft.value.trim()
  if (new TextEncoder().encode(q).byteLength > 200) {
    searchError.value = '搜索内容不能超过 200 个 UTF-8 字节。'
    return
  }
  searchError.value = ''
  query.value = { page: 1, q, pageSize: 20 }
  void loadFavorites()
}

function clearSearch() {
  searchDraft.value = ''
  query.value = { page: 1, q: '', pageSize: 20 }
  void loadFavorites()
}

function goPage(page: number) {
  if (busy.value || page < 1 || page > totalPages.value || page === query.value.page) return
  query.value = { ...query.value, page }
  void loadFavorites()
}

function markWriteError(cause: unknown) {
  if (cause instanceof ApiError && cause.kind === 'unauthenticated') return
  blockedWrite.value = true
  original.value = cause instanceof ApiError && cause.kind === 'unknown' ? cause.reference ?? null : null
  if (cause instanceof ApiError && cause.code === 'favorite_exists') writeError.value = '该页面已在面板收藏中，请重新读取收藏列表。'
  else if (cause instanceof ApiError && cause.code === 'stale_revision') writeError.value = '收藏版本已变化，请重新读取后再操作。'
  else if (cause instanceof ApiError && cause.code === 'csrf_failed') writeError.value = '安全校验已失效，请重新读取会话后再操作。'
  else if (cause instanceof ApiError && cause.kind === 'not_found') writeError.value = '收藏已不存在，请重新读取收藏列表。'
  else writeError.value = cause instanceof ApiError ? cause.message : '写入结果不确定，请查询原请求，勿重复提交。'
}

async function reread() {
  editId.value = null
  editTitle.value = ''
  editError.value = ''
  notice.value = ''
  closeDelete(false)
  await refresh(!source.value)
}

async function submitCreate() {
  if (writePending.value || blockedWrite.value) return
  formError.value = ''
  notice.value = ''
  const title = normalizeVideoTitle(formTitle.value)
  const url = normalizeVideoURL(formURL.value)
  if (!title) { formError.value = '标题需为 1 至 200 个字符，且不能包含控制字符。'; return }
  if (!url) { formError.value = '请输入 missav.ai 的 HTTPS 页面链接，不能使用搜索、登录或收藏页。'; return }
  formTitle.value = title
  formURL.value = url
  const epoch = ++writeGeneration
  writePending.value = true
  try {
    const operation = await createVideoFavorite({ source_id: 'missav', url, title }, newRequestRef())
    if (epoch !== writeGeneration) return
    favoriteFromOperation(operation)
    formTitle.value = ''
    formURL.value = ''
    query.value = { page: 1, q: '', pageSize: 20 }
    searchDraft.value = ''
    notice.value = '已加入面板收藏，未同步到官网。'
    await loadFavorites()
  } catch (cause) {
    if (epoch === writeGeneration) markWriteError(cause)
  } finally {
    if (epoch === writeGeneration) writePending.value = false
  }
}

function beginEdit(favorite: VideoFavorite) {
  if (busy.value || blockedWrite.value) return
  editId.value = favorite.id
  editTitle.value = favorite.title
  editError.value = ''
}

function cancelEdit() {
  if (writePending.value) return
  editId.value = null
  editTitle.value = ''
  editError.value = ''
}

async function submitEdit(favorite: VideoFavorite) {
  if (writePending.value || blockedWrite.value) return
  const title = normalizeVideoTitle(editTitle.value)
  if (!title) { editError.value = '标题需为 1 至 200 个字符，且不能包含控制字符。'; return }
  editTitle.value = title
  editError.value = ''
  const epoch = ++writeGeneration
  writePending.value = true
  try {
    const operation = await updateVideoFavorite(favorite.id, title, favorite.revision, newRequestRef())
    if (epoch !== writeGeneration) return
    const updated = favoriteFromOperation(operation)
    if (result.value) result.value = { ...result.value, items: result.value.items.map(item => item.id === updated.id ? updated : item) }
    editId.value = null
    editTitle.value = ''
    notice.value = '面板收藏标题已更新，未同步到官网。'
  } catch (cause) {
    if (epoch === writeGeneration) markWriteError(cause)
  } finally {
    if (epoch === writeGeneration) writePending.value = false
  }
}

async function askDelete(favorite: VideoFavorite) {
  if (busy.value || blockedWrite.value) return
  deleteError.value = ''
  deleteTarget.value = favorite
  deleteButton = document.activeElement instanceof HTMLElement ? document.activeElement : null
  inertLayout = document.querySelector<HTMLElement>('.app-layout')
  if (inertLayout) inertLayout.inert = true
  document.addEventListener('keydown', dialogKeydown)
  await nextTick()
  dialog.value?.querySelector<HTMLButtonElement>('button')?.focus()
}

function closeDelete(restoreFocus = true) {
  document.removeEventListener('keydown', dialogKeydown)
  if (inertLayout) inertLayout.inert = false
  inertLayout = null
  deleteTarget.value = null
  deleteError.value = ''
  if (restoreFocus) void nextTick(() => deleteButton?.focus())
}

function dialogKeydown(event: KeyboardEvent) {
  if (!deleteTarget.value) return
  if (event.key === 'Escape') { event.preventDefault(); closeDelete() }
  if (event.key !== 'Tab') return
  const targets = Array.from(dialog.value?.querySelectorAll<HTMLElement>('button:not(:disabled)') ?? [])
  const first = targets[0]
  const last = targets.at(-1)
  if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
  else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
}

async function confirmDelete() {
  const favorite = deleteTarget.value
  if (!favorite || writePending.value || blockedWrite.value) return
  const epoch = ++writeGeneration
  writePending.value = true
  deleteError.value = ''
  try {
    await deleteVideoFavorite(favorite.id, favorite.revision, newRequestRef())
    if (epoch !== writeGeneration) return
    if (result.value) {
      result.value = { ...result.value, items: result.value.items.filter(item => item.id !== favorite.id), total: Math.max(0, result.value.total - 1) }
    }
    closeDelete()
    notice.value = '已从面板收藏删除，官网内容未受影响。'
  } catch (cause) {
    if (epoch !== writeGeneration) return
    closeDelete()
    markWriteError(cause)
  } finally {
    if (epoch === writeGeneration) writePending.value = false
  }
}

function formatDate(value: string): string {
  const parsed = Date.parse(value)
  return Number.isFinite(parsed) ? new Date(parsed).toLocaleString('zh-CN', { hour12: false }) : '时间无效'
}

watch(() => session.authenticated, authenticated => {
  if (!authenticated) clearPrivateState()
})

watch(() => [session.instanceId, session.session?.subject], () => {
  clearPrivateState()
  if (session.authenticated) void loadFavorites(true)
}, { immediate: true })

defineExpose({ refresh })

onBeforeUnmount(() => {
  clearPrivateState()
})
</script>

<template>
  <section class="video-page" aria-labelledby="videos-title" :aria-busy="loading || writePending">
    <div class="section-heading">
      <div>
        <h1 id="videos-title" class="heading-6">视频源</h1>
        <p class="page-intro body-6">官网入口与面板收藏分开管理。</p>
      </div>
      <button class="icon-button" type="button" aria-label="刷新视频源" title="刷新视频源" :disabled="busy" @click="refresh(true)">
        <RefreshCw :size="20" aria-hidden="true" />
      </button>
    </div>

    <p v-if="loading && !source" class="loading-state body-6" role="status">正在读取视频源</p>
    <div v-else-if="error" class="read-error" role="alert">
      <p class="error body-6">{{ error }}</p>
      <button type="button" class="button-sm" :disabled="loading" @click="refresh(true)"><RefreshCw :size="18" aria-hidden="true" />重试</button>
    </div>

    <template v-if="source">
      <section class="source-entry" aria-labelledby="source-name">
        <div class="source-mark" aria-hidden="true"><Film :size="24" /></div>
        <div class="source-copy">
          <p class="source-kicker caption-2">内置视频源</p>
          <h2 id="source-name" class="title-2">{{ source.name }}</h2>
          <p class="source-url mono body-6">{{ source.url }}</p>
          <div class="capabilities" aria-label="视频源能力">
            <span>面板收藏</span>
            <span>未同步到官网</span>
          </div>
        </div>
        <a href="https://missav.ai/" target="_blank" rel="noopener noreferrer" class="source-link button-sm">
          打开官网<ExternalLink :size="18" aria-hidden="true" />
        </a>
      </section>

      <div v-if="writeError" class="write-error" role="alert">
        <p class="error body-6">{{ writeError }}</p>
        <div class="error-actions">
          <button type="button" class="button-sm" :disabled="loading || writePending" @click="reread"><RefreshCw :size="18" aria-hidden="true" />重新读取收藏</button>
          <RouterLink v-if="original" :to="{ name: 'operations', query: { request_id: original.request_id } }" class="plain-link button-sm">查询原请求</RouterLink>
        </div>
        <p v-if="original" class="request-id mono body-6">{{ original.request_id }}</p>
      </div>
      <p v-if="notice" class="notice body-6" role="status">{{ notice }}</p>

      <section class="create-section" aria-labelledby="create-title">
        <div class="subsection-heading">
          <h2 id="create-title" class="title-3">新建面板收藏</h2>
          <span class="caption-2">仅保存在当前面板</span>
        </div>
        <form class="favorite-form" @submit.prevent="submitCreate">
          <div class="field">
            <label for="favorite-title">标题</label>
            <input id="favorite-title" v-model="formTitle" name="title" autocomplete="off" :disabled="writePending || blockedWrite" />
          </div>
          <div class="field url-field">
            <label for="favorite-url">页面链接</label>
            <input id="favorite-url" v-model="formURL" name="url" type="url" inputmode="url" autocomplete="off" placeholder="https://missav.ai/..." :disabled="writePending || blockedWrite" />
          </div>
          <div class="form-actions">
            <button type="submit" class="primary-button button-sm" :disabled="writePending || blockedWrite">{{ writePending ? '正在保存' : '加入收藏' }}</button>
          </div>
          <p v-if="formError" class="error body-6" role="alert">{{ formError }}</p>
        </form>
      </section>

      <section class="favorites-section" aria-labelledby="favorites-title">
        <div class="subsection-heading favorites-heading">
          <div>
            <h2 id="favorites-title" class="title-3">面板收藏</h2>
            <p class="caption-2">不会写入官网账户，也不会同步到官网。</p>
          </div>
          <form class="search-form" role="search" @submit.prevent="applySearch">
            <label class="sr-only" for="favorite-search">搜索面板收藏</label>
            <input id="favorite-search" v-model="searchDraft" type="search" autocomplete="off" placeholder="搜索标题或链接" :disabled="writePending" />
            <button type="submit" class="icon-button" aria-label="搜索收藏" title="搜索收藏" :disabled="loading || writePending"><Search :size="20" aria-hidden="true" /></button>
          </form>
        </div>
        <p v-if="searchError" class="error body-6" role="alert">{{ searchError }}</p>
        <p v-if="loading" class="loading-state body-6" role="status">正在读取面板收藏</p>
        <p v-else-if="result?.total" class="list-summary body-6" role="status">共 {{ result.total }} 项，第 {{ result.page }} / {{ totalPages }} 页</p>

        <div v-if="empty" class="empty-state">
          <p class="title-3">{{ filtered ? '没有符合条件的面板收藏' : '还没有面板收藏' }}</p>
          <button v-if="filtered" type="button" class="button-sm" @click="clearSearch">清除搜索</button>
        </div>
        <ul v-else-if="result?.items.length" class="favorite-list" aria-label="面板收藏列表">
          <li v-for="favorite in result.items" :key="favorite.id" class="favorite-row">
            <div class="favorite-main">
              <a :href="favorite.url" target="_blank" rel="noopener noreferrer" class="favorite-title title-3">{{ favorite.title }}<ExternalLink :size="16" aria-hidden="true" /></a>
              <p class="favorite-url mono body-6">{{ favorite.url }}</p>
              <p class="favorite-meta caption-2">更新于 {{ formatDate(favorite.updated_at) }} · 修订 {{ favorite.revision }}</p>
              <form v-if="editId === favorite.id" class="edit-form" @submit.prevent="submitEdit(favorite)">
                <label class="sr-only" :for="`edit-title-${favorite.id}`">编辑收藏标题</label>
                <input :id="`edit-title-${favorite.id}`" v-model="editTitle" :disabled="writePending" />
                <button type="submit" class="primary-button button-sm" :disabled="writePending || blockedWrite">保存</button>
                <button type="button" class="button-sm" :disabled="writePending" @click="cancelEdit">取消</button>
                <p v-if="editError" class="error body-6" role="alert">{{ editError }}</p>
              </form>
            </div>
            <div v-if="editId !== favorite.id" class="row-actions">
              <button type="button" class="button-sm" :aria-label="`编辑收藏 ${favorite.title}`" :disabled="busy || blockedWrite" @click="beginEdit(favorite)"><Pencil :size="18" aria-hidden="true" />编辑</button>
              <button type="button" class="danger-button button-sm" :aria-label="`删除收藏 ${favorite.title}`" :disabled="busy || blockedWrite" @click="askDelete(favorite)"><Trash2 :size="18" aria-hidden="true" />删除</button>
            </div>
          </li>
        </ul>
        <nav v-if="result && result.total > 0" class="pagination" aria-label="收藏分页">
          <button type="button" class="button-sm" :disabled="busy || query.page <= 1" @click="goPage(query.page - 1)">上一页</button>
          <span class="body-6">{{ query.page }} / {{ totalPages }}</span>
          <button type="button" class="button-sm" :disabled="busy || query.page >= totalPages" @click="goPage(query.page + 1)">下一页</button>
        </nav>
      </section>
    </template>

    <Teleport to="body">
      <div v-if="deleteTarget" class="dialog-backdrop" @click.self="closeDelete()">
        <section ref="dialog" class="confirm-dialog" role="dialog" aria-modal="true" aria-labelledby="delete-dialog-title">
          <div class="dialog-heading">
            <h2 id="delete-dialog-title" class="title-3">删除面板收藏</h2>
            <button type="button" class="icon-button" aria-label="关闭删除确认" title="关闭" @click="closeDelete()"><X :size="20" aria-hidden="true" /></button>
          </div>
          <p class="body-6">确定删除“{{ deleteTarget.title }}”吗？此操作不会影响官网内容。</p>
          <p v-if="deleteError" class="error body-6" role="alert">{{ deleteError }}</p>
          <div class="dialog-actions">
            <button type="button" class="button-sm" :disabled="writePending" @click="closeDelete()">取消</button>
            <button type="button" class="danger-button button-sm" :disabled="writePending" @click="confirmDelete">{{ writePending ? '正在删除' : '删除收藏' }}</button>
          </div>
        </section>
      </div>
    </Teleport>
  </section>
</template>

<style scoped>
.video-page { min-width: 0; display: grid; gap: 28px; }
.section-heading { margin-bottom: 0; align-items: flex-start; }
.page-intro { margin: 4px 0 0; color: #60646c; }
.loading-state { margin: 0; color: #60646c; }
.read-error, .write-error { display: grid; gap: 12px; justify-items: start; padding: 16px; border: 1px solid #e6c3c9; border-radius: 4px; background: #fff7f8; }
.read-error .error, .write-error .error { margin: 0; }
.error-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; }
.plain-link { min-height: 44px; display: inline-flex; align-items: center; padding: 8px 4px; color: #056451; font-weight: 600; text-decoration: underline; text-underline-offset: 3px; }
.request-id { margin: 0; overflow-wrap: anywhere; color: #60646c; }
.source-entry { display: grid; grid-template-columns: auto minmax(0, 1fr) auto; align-items: center; gap: 16px; padding: 20px 0; border-top: 1px solid #dfe2e7; border-bottom: 1px solid #dfe2e7; }
.source-mark { width: 48px; height: 48px; display: grid; place-items: center; border-radius: 8px; background: #fff0e6; color: #c34f00; }
.source-copy { min-width: 0; display: grid; gap: 2px; }
.source-kicker { margin: 0; color: #60646c; }
.source-copy h2, .source-copy p { margin: 0; }
.source-url { color: #51545b; overflow-wrap: anywhere; }
.capabilities { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 6px; }
.capabilities span { padding: 2px 8px; border-radius: 4px; background: #f1f3f5; color: #51545b; font-size: 12px; line-height: 18px; font-weight: 500; }
.capabilities span:first-child { background: #eaf5ef; color: #056451; }
.source-link { display: inline-flex; align-items: center; justify-content: center; gap: 8px; min-height: 44px; padding: 8px 12px; border: 1px solid #cfd2d8; border-radius: 4px; color: #202124; background: #fff; text-decoration: none; font-weight: 600; }
.source-link:hover { background: #ecedf0; }
.notice { margin: 0; padding: 12px 14px; border-left: 3px solid #057a65; background: #eef8f3; color: #056451; }
.create-section, .favorites-section { display: grid; gap: 16px; min-width: 0; }
.subsection-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; min-width: 0; }
.subsection-heading h2, .subsection-heading p { margin: 0; }
.subsection-heading .caption-2, .favorites-heading p { color: #60646c; }
.favorite-form { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr); gap: 0 16px; align-items: start; }
.favorite-form .field { margin-bottom: 12px; }
.favorite-form .field input, .search-form input, .edit-form input { min-width: 0; width: 100%; min-height: 44px; padding: 10px 12px; border: 1px solid #cfd2d8; border-radius: 4px; background: #fff; color: #202124; font-size: 16px; }
.form-actions { display: flex; justify-content: flex-end; grid-column: 1 / -1; }
.favorite-form > .error { grid-column: 1 / -1; margin: 0; }
.favorites-heading { align-items: center; }
.search-form { display: flex; align-items: center; gap: 4px; width: min(100%, 360px); }
.search-form input { flex: 1; }
.list-summary { margin: 0; color: #60646c; }
.empty-state { display: grid; justify-items: start; gap: 12px; padding: 28px 0; border-top: 1px solid #dfe2e7; }
.empty-state p { margin: 0; }
.favorite-list { list-style: none; margin: 0; padding: 0; border-top: 1px solid #dfe2e7; }
.favorite-row { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 16px; align-items: start; padding: 18px 0; border-bottom: 1px solid #dfe2e7; }
.favorite-main { min-width: 0; display: grid; gap: 6px; }
.favorite-title { display: inline-flex; align-items: center; gap: 6px; width: fit-content; max-width: 100%; color: #202124; text-decoration: none; overflow-wrap: anywhere; }
.favorite-title:hover { color: #056451; text-decoration: underline; text-underline-offset: 3px; }
.favorite-title svg { flex-shrink: 0; }
.favorite-url, .favorite-meta { margin: 0; overflow-wrap: anywhere; }
.favorite-url { color: #51545b; }
.favorite-meta { color: #60646c; }
.row-actions { display: flex; flex-wrap: wrap; gap: 8px; }
.danger-button { border-color: #e3b8bf; background: #fff5f6; color: #a0263b; }
.danger-button:hover:not(:disabled) { background: #fdebed; }
.edit-form { display: grid; grid-template-columns: minmax(0, 1fr) auto auto; gap: 8px; align-items: center; margin-top: 4px; }
.edit-form .error { grid-column: 1 / -1; margin: 0; }
.pagination { display: flex; flex-wrap: wrap; align-items: center; justify-content: center; gap: 16px; }
.sr-only { position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0; }
.dialog-backdrop { position: fixed; inset: 0; z-index: 100; display: grid; place-items: center; padding: 16px; background: rgb(32 33 36 / 38%); }
.confirm-dialog { width: min(100%, 420px); max-height: calc(100dvh - 32px); overflow: auto; display: grid; gap: 16px; padding: 20px; border: 1px solid #dfe2e7; border-radius: 8px; background: #fff; box-shadow: 0 16px 40px rgb(32 33 36 / 18%); }
.dialog-heading, .dialog-actions { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.confirm-dialog p { margin: 0; color: #51545b; overflow-wrap: anywhere; }
.dialog-actions { justify-content: flex-end; }
@media (max-width: 760px) {
  .video-page { gap: 24px; }
  .source-entry { grid-template-columns: auto minmax(0, 1fr); align-items: start; }
  .source-link { grid-column: 1 / -1; justify-self: start; }
  .favorite-form { grid-template-columns: minmax(0, 1fr); }
  .form-actions { grid-column: auto; justify-content: flex-start; }
  .favorites-heading { display: grid; align-items: start; }
  .search-form { width: 100%; }
}
@media (max-width: 560px) {
  .section-heading { align-items: center; }
  .source-entry { grid-template-columns: minmax(0, 1fr); }
  .source-mark { width: 44px; height: 44px; }
  .favorite-row { grid-template-columns: minmax(0, 1fr); }
  .row-actions { justify-content: flex-start; }
  .edit-form { grid-template-columns: minmax(0, 1fr); }
  .edit-form button { justify-self: start; }
  .dialog-actions { justify-content: stretch; }
  .dialog-actions button { flex: 1; }
}
</style>
