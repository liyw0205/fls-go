<script setup lang="ts">
import { formatDateTime } from '../datetime'
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue'
import { Search } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { previewCollection, validCollectionInput, writeCollection, type Collection, type CollectionAction, type CollectionChange, type CollectionPreview } from '../collections'
import type { Operation } from '../models'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from './ConfirmDialog.vue'
import OperationPanel from './OperationPanel.vue'
import ToastStack from './ToastStack.vue'
import ModalCard from './ModalCard.vue'

const props = defineProps<{ mode: CollectionAction | null; collection: Collection | null }>()
const emit = defineEmits<{ cancel: []; reload: []; saved: [receipt: Operation, action: CollectionAction] }>()
const session = useSessionStore()
const id = useId()
const name = ref('')
const remark = ref('')
const preview = ref<CollectionPreview | null>(null)
const snapshot = ref<CollectionChange | null>(null)
const confirmation = ref(false)
const loading = ref(false)
const writing = ref(false)
const error = ref('')
const stale = ref(false)
const storageError = ref('')
const pending = ref<StoredReference | null>(null)
const now = ref(Date.now())
const unresolved = new Set(['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'])
let controller: AbortController | null = null
let generation = 0
let writeGeneration = 0
let timer: ReturnType<typeof setInterval> | undefined
let disposed = false
const names: Record<CollectionAction, string> = { create: '新建合集', update: '编辑合集', delete: '删除合集' }
// Read-only previews never lock behind an unresolved write; confirming a write still does.
const previewBlocked = computed(() => loading.value || writing.value || !session.authenticated)
const blocked = computed(() => previewBlocked.value || Boolean(storageError.value)
  || Boolean(pending.value && unresolved.has(pending.value.status ?? 'unknown')))
const expired = computed(() => Boolean(preview.value && Date.parse(preview.value.expires_at) <= now.value))
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
const current = (value: NonNullable<ReturnType<typeof scope>>) => !disposed && value.instance === session.instanceId && value.session === session.session
const message = (cause: unknown) => cause instanceof Error ? cause.message : '合集操作失败，请查看操作记录。'
function syncReference() {
  const value = scope()
  if (!value) { pending.value = null; return }
  try {
    const references = listReferences(value.instance, value.session.subject).filter(item => item.target?.startsWith('collections.'))
    const waiting = references.filter(item => unresolved.has(item.status ?? 'unknown'))
    pending.value = waiting.at(-1) ?? references.find(item => item.request_id === pending.value?.request_id) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
function invalidate() {
  generation++
  controller?.abort()
  loading.value = false
  preview.value = null
  snapshot.value = null
  confirmation.value = false
}
async function makePreview() {
  syncReference()
  const value = scope()
  if (!value || !props.mode || previewBlocked.value) return
  const input = { name: name.value, remark: remark.value }
  if (props.mode !== 'delete' && !validCollectionInput(input)) { error.value = '名称必填且最多 200 个字符，备注最多 2000 个字符。'; return }
  invalidate()
  const epoch = generation
  const request = new AbortController()
  controller = request
  const change: CollectionChange = { action: props.mode, collection: props.collection ? { ...props.collection } : null, input }
  error.value = ''
  loading.value = true
  try {
    const result = await previewCollection(change, request.signal)
    if (epoch !== generation || !current(value) || request.signal.aborted) return
    snapshot.value = change
    preview.value = result
  } catch (cause) {
    if (epoch === generation && current(value) && !request.signal.aborted) {
      error.value = message(cause)
      stale.value = cause instanceof ApiError && cause.code === 'stale_revision'
    }
  } finally { if (epoch === generation && current(value)) loading.value = false }
}
async function confirm() {
  syncReference()
  const value = scope()
  const change = snapshot.value
  const result = preview.value
  if (!value || !change || !result || blocked.value || expired.value) { confirmation.value = false; return }
  const reference = { ...newRequestRef(), target: `collections.${change.action}`, status: 'unknown' as const }
  confirmation.value = false
  error.value = ''
  try { saveReference(value.instance, value.session.subject, reference) }
  catch (cause) { storageError.value = message(cause); return }
  const epoch = ++writeGeneration
  pending.value = reference
  writing.value = true
  try {
    const receipt = await writeCollection(change, result.confirmation_token, reference)
    if (epoch !== writeGeneration || !current(value)) return
    updateReference(value.instance, value.session.subject, reference.request_id, { status: receipt.state, operation_id: receipt.id })
    pending.value = { ...reference, status: receipt.state, operation_id: receipt.id }
    invalidate()
    emit('saved', receipt, change.action)
  } catch (cause) {
    if (epoch !== writeGeneration || !current(value)) return
    error.value = message(cause)
    stale.value = cause instanceof ApiError && cause.code === 'stale_revision'
    // Any error other than an explicit unknown/busy outcome is a known rejection
    // (including plain network TypeError before the server could commit).
    if (!(cause instanceof ApiError) || cause.kind !== 'unknown' && cause.kind !== 'busy') {
      try {
        updateReference(value.instance, value.session.subject, reference.request_id, { status: 'rejected' })
        pending.value = { ...reference, status: 'rejected' }
        invalidate()
      } catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally { if (epoch === writeGeneration && current(value)) writing.value = false }
}
watch([() => props.mode, () => props.collection?.id], () => {
  invalidate()
  name.value = props.collection?.name ?? ''
  remark.value = props.collection?.remark ?? ''
  error.value = ''
  stale.value = false
  syncReference()
}, { immediate: true, flush: 'sync' })
watch([name, remark], invalidate, { flush: 'sync' })
watch(() => props.collection?.revision, () => { invalidate(); stale.value = false }, { flush: 'sync' })
watch([() => session.instanceId, () => session.session], () => {
  invalidate()
  writeGeneration++
  writing.value = false
  pending.value = null
  storageError.value = ''
  error.value = ''
  name.value = ''
  remark.value = ''
  syncReference()
}, { flush: 'sync' })
watch(preview, value => {
  clearInterval(timer)
  if (value) { now.value = Date.now(); timer = setInterval(() => { now.value = Date.now() }, 1000) }
})
function foreground() { if (document.visibilityState === 'visible') { now.value = Date.now(); syncReference() } }
document.addEventListener('visibilitychange', foreground)
window.addEventListener('pageshow', foreground)
onBeforeUnmount(() => { disposed = true; invalidate(); writeGeneration++; clearInterval(timer); document.removeEventListener('visibilitychange', foreground); window.removeEventListener('pageshow', foreground) })
</script>

<template>
  <ModalCard v-if="mode" :title="msg(names[mode])" :kicker="msg('合集管理')" :close-label="msg('取消编辑合集')" :close-disabled="writing" :z-index="160" @close="emit('cancel')">
    <section class="collection-editor collection-editor-modal" :aria-label="msg('合集管理')" :aria-busy="loading || writing">
    <form @submit.prevent="makePreview">
      <template v-if="mode !== 'delete'">
        <div class="field"><label :for="`${id}-name`">{{ msg('合集名称') }}</label><input :id="`${id}-name`" v-model="name" :disabled="writing" autocomplete="off" /></div>
        <div class="field"><label :for="`${id}-remark`">{{ msg('合集备注') }}</label><textarea :id="`${id}-remark`" v-model="remark" rows="3" :disabled="writing" /></div>
      </template>
      <p v-else class="body-6">{{ msg('{name}：删除合集只解除 {count} 项任务的归属，任务与运行记录保留，不停止执行。', { name: collection?.name ?? '', count: collection?.task_count ?? 0 }) }}</p>
      <button type="submit" class="button-sm" :disabled="previewBlocked"><Search aria-hidden="true" />{{ loading ? msg('正在预览') : msg('预览合集变更') }}</button>
    </form>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p><p v-if="storageError" class="error body-6" role="alert">{{ msg(storageError) }}</p></ToastStack>
    <div v-if="stale" class="body-6" role="alert"><p>{{ msg('合集已在别处更新，你的修改已保留。') }}</p><button type="button" class="button-sm" :disabled="writing" @click="emit('reload')">{{ msg('载入最新内容') }}</button></div>
    <button v-if="storageError" type="button" class="button-sm" @click="syncReference">{{ msg('重新加载操作记录') }}</button>
    <div v-if="preview && snapshot" class="editor-preview">
      <h3 class="title-3">{{ msg('合集变更预览') }}</h3>
      <p class="body-5">{{ snapshot.action === 'delete' ? snapshot.collection?.name : preview.effects.name }}</p>
      <p v-if="snapshot.action !== 'delete'" class="body-6 collection-remark">{{ preview.effects.remark || msg('无备注') }}</p>
      <p v-else class="body-6">{{ msg('将 {count} 个任务移出合集；任务和运行记录都会保留。', { count: String(preview.effects.detached) }) }}</p>
      <p class="body-6">{{ msg('预览有效至 {time}', { time: formatDateTime(preview.expires_at) }) }}</p>
      <p v-if="expired" class="error body-6" role="alert">{{ msg('预览已过期，请重新预览。') }}</p>
      <button type="button" class="button-sm" :disabled="blocked || expired" @click="confirmation = true">{{ msg('{action}确认', { action: msg(names[snapshot.action]) }) }}</button>
    </div>
    <div v-if="pending && !writing && unresolved.has(pending.status ?? 'unknown')" class="body-6" role="status">
      {{ msg('上次合集操作结果尚未确认，请不要重复操作') }}
      <OperationPanel compact :request-id="pending.request_id" @reference-change="syncReference" />
    </div>
    </section>
  </ModalCard>
  <section v-if="!mode && (pending || storageError)" class="collection-editor collection-pending-strip" :aria-label="msg('合集管理')">
    <div v-if="pending && !writing && unresolved.has(pending.status ?? 'unknown')" class="body-6" role="status">
      {{ msg('上次合集操作结果尚未确认，请不要重复操作') }}
      <OperationPanel compact :request-id="pending.request_id" @reference-change="syncReference" />
    </div>
    <button v-if="storageError" type="button" class="button-sm" @click="syncReference">{{ msg('重新加载操作记录') }}</button>
  </section>
  <section v-else class="collection-modals-inline">
    <ConfirmDialog v-if="confirmation && preview && snapshot" :title="msg(names[snapshot.action])" :target="snapshot.action === 'create' ? snapshot.input.name : snapshot.collection?.id ?? ''" :target-label="msg('合集')" :version="String(snapshot.collection?.revision ?? 0)" :confirm-label="msg('确认{action}', { action: msg(names[snapshot.action]) })" :disabled="blocked || expired" @cancel="confirmation = false" @confirm="confirm">
      <p class="body-6">{{ snapshot.action === 'delete' ? msg('解除 {count} 项任务归属，保留任务与运行记录。', { count: String(preview.effects.detached) }) : snapshot.input.name }}</p>
      <p v-if="expired" class="error body-6">{{ msg('预览已过期，请重新预览。') }}</p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.collection-editor { min-width: 0; }
.collection-editor-modal { padding: 0; margin: 0; border: 0; }
.collection-editor-modal form { display: grid; gap: 4px; }
.editor-heading { display: flex; justify-content: space-between; align-items: center; gap: 12px; margin-bottom: 16px; }
.editor-heading h2 { min-width: 0; overflow-wrap: anywhere; }
.editor-preview { margin-top: 16px; }
.editor-preview h3 { margin: 0; }
.editor-preview p, .collection-editor p { overflow-wrap: anywhere; }
.collection-remark { white-space: pre-wrap; }
.editor-reference { display: flex; flex-wrap: wrap; gap: 8px 12px; margin-top: 16px; }
.editor-reference > * { overflow-wrap: anywhere; min-width: 0; }
.editor-reference a { color: #056451; min-height: 44px; display: inline-flex; align-items: center; }
.editor-receipt { margin-top: 8px; }
.editor-receipt summary { min-height: 44px; padding: 12px 0; cursor: pointer; }
</style>
