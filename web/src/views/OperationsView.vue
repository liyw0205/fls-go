<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Search } from '@lucide/vue'
import OperationPanel from '../components/OperationPanel.vue'
import { listReferences, ReferenceError, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import { referenceTargetLabel } from '../operation-labels'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const input = ref('')
const inputError = ref('')
const references = ref<StoredReference[]>([])
const storageError = ref('')
const selected = ref<{ requestId?: string; operationId?: string } | null>(null)
const referenceLabels: Record<string, string> = { pending: '待确认', prepared: '已准备', accepted: '已接收', queued: '排队中', running: '运行中', succeeded: '已成功', failed: '已失败', cancelled: '已取消', partial: '部分完成', unknown: '结果未知', rejected: '已拒绝', not_found: '尚未找到' }
const hasScope = computed(() => Boolean(session.instanceId && session.session))

function readReferences() {
  references.value = []
  storageError.value = ''
  if (!session.instanceId || !session.session) return
  try { references.value = listReferences(session.instanceId, session.session.subject).reverse() }
  catch (cause) { storageError.value = cause instanceof ReferenceError ? cause.message : '无法加载操作记录。' }
}

function select(value: string) {
  inputError.value = ''
  if (/^[0-9a-f]{32}$/.test(value)) return router.replace({ name: 'operations', query: { request_id: value } })
  if (/^op_[0-9a-f]{32}$/.test(value)) return router.replace({ name: 'operation', params: { id: value } })
  inputError.value = '请输入正确的操作编号或记录编号。'
}

function routeSelection() {
  selected.value = null
  inputError.value = ''
  const id = route.params.id ?? route.query.operation_id ?? route.query.request_id
  if (id === undefined) { input.value = ''; return }
  if (typeof id !== 'string') { inputError.value = '输入内容无效，请重新输入编号。'; return }
  input.value = id
  if (/^op_[0-9a-f]{32}$/.test(id) && (route.params.id !== undefined || route.query.operation_id !== undefined)) selected.value = { operationId: id }
  else if (/^[0-9a-f]{32}$/.test(id) && route.query.request_id !== undefined) selected.value = { requestId: id }
  else inputError.value = '输入内容无效，请重新输入编号。'
}

watch(() => route.fullPath, routeSelection, { immediate: true })
watch([() => session.instanceId, () => session.session], readReferences, { immediate: true })
</script>

<template>
  <div class="section-heading"><h1 class="heading-6">操作记录</h1></div>
  <form class="operation-search" @submit.prevent="select(input.trim())"><div class="field"><label for="operation-query">操作编号 / 记录编号</label><input id="operation-query" v-model="input" autocomplete="off" spellcheck="false" :disabled="!hasScope" :aria-invalid="Boolean(inputError)" :aria-describedby="inputError ? 'operation-query-error' : undefined" /></div><button type="submit" :disabled="!hasScope"><Search :size="18" aria-hidden="true" />查找</button></form>
  <p v-if="inputError" id="operation-query-error" role="alert" class="error body-6">{{ inputError }}</p>
  <p v-if="storageError" role="alert" class="error body-6">{{ storageError }}</p>
  <OperationPanel v-if="selected" :request-id="selected.requestId" :operation-id="selected.operationId" @reference-change="readReferences" @inspect-request="select" @inspect-operation="select" />
  <section class="saved-requests" aria-label="本机操作记录"><h2 class="title-2">本机操作记录</h2><p v-if="!references.length" class="body-6 empty-records">暂无记录</p><ul v-else><li v-for="reference in references" :key="reference.request_id"><button type="button" class="reference-button" @click="select(reference.operation_id ?? reference.request_id)"><span class="mono">{{ reference.request_id }}</span><span class="reference-meta"><span>{{ referenceTargetLabel(reference.target) }}</span><span class="mono target-tech">{{ reference.target }}</span><span>{{ referenceLabels[reference.status ?? 'unknown'] ?? '结果未知' }}</span></span></button></li></ul></section>
</template>

<style scoped>
.operation-search { display: flex; align-items: flex-end; gap: 12px; min-width: 0; }
.operation-search .field { flex: 1; margin: 0; }
.operation-search button { flex-shrink: 0; }
.operation-search + .error { margin-top: 16px; }
.saved-requests { border-top: 1px solid #dfe2e7; padding-top: 24px; margin-top: 32px; }
.saved-requests ul { padding: 0; margin: 16px 0 0; list-style: none; }
.saved-requests li { border-bottom: 1px solid #dfe2e7; }
.reference-button { display: grid; justify-items: start; width: 100%; min-width: 0; border: 0; border-radius: 0; padding: 12px 0; text-align: left; background: transparent; font-size: 14px; line-height: 20px; }
.reference-button .mono { overflow-wrap: anywhere; max-width: 100%; }
.reference-meta { display: flex; flex-wrap: wrap; gap: 4px 12px; color: #60646c; font-weight: 400; width: 100%; }
.target-tech { color: #9aa1b5; font-size: 11px; }
.empty-records { color: #60646c; }
@media (max-width: 420px) { .operation-search { align-items: stretch; flex-direction: column; } .operation-search button { align-self: flex-end; } }
</style>
