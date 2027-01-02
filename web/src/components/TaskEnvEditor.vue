<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { msg } from '../i18n'
import { Plus, RotateCcw, Trash2 } from '@lucide/vue'

// 任务级环境变量编辑器。值是只写的：面板只会回传键名（env_set），
// 因此编辑走补丁语义——填了新值才覆盖，标记删除才移除，没动过的键
// 保持原密文不变；用户没有改动时整个 env 字段不会出现在请求体里。
type EnvRow = { key: string; value: string; existing: boolean; removed: boolean }

const props = defineProps<{ keys: string[]; disabled?: boolean }>()
const emit = defineEmits<{ change: [patch: Record<string, string | null> | undefined] }>()

const namePattern = /^[A-Za-z_][A-Za-z0-9_]{0,199}$/
const encoder = new TextEncoder()
const rows = ref<EnvRow[]>([])
const error = ref<(() => string) | null>(null)
const kept = computed(() => rows.value.filter(row => !row.removed).length)

function current(): Record<string, string | null> | undefined {
  const patch: Record<string, string | null> = {}
  let dirty = false
  for (const row of rows.value) {
    if (row.existing) {
      if (row.removed) { patch[row.key] = null; dirty = true }
      else if (row.value !== '') { patch[row.key] = row.value; dirty = true }
      continue
    }
    const key = row.key.trim()
    if (!key && row.value === '') continue
    patch[key] = row.value
    dirty = true
  }
  return dirty ? patch : undefined
}

function rebuild(): void {
  rows.value = [...props.keys].sort().map(key => reactive<EnvRow>({ key, value: '', existing: true, removed: false }))
  error.value = null
  emit('change', undefined)
}
watch(() => props.keys.join('\u0000'), rebuild, { immediate: true })

function edit(): void {
  error.value = null
  emit('change', current())
}

function add(): void {
  rows.value.push(reactive<EnvRow>({ key: '', value: '', existing: false, removed: false }))
  edit()
}

function toggleLabel(row: EnvRow) {
  if (!row.existing) return msg('移除此行')
  return msg(row.removed ? '恢复环境变量 {key}' : '删除环境变量 {key}', { key: row.key })
}

function toggle(row: EnvRow): void {
  if (row.existing) row.removed = !row.removed
  else rows.value = rows.value.filter(item => item !== row)
  edit()
}

function validate(): boolean {
  const seen = new Set<string>()
  for (const row of rows.value) {
    const key = row.key.trim()
    if (!row.existing && !key && row.value === '') continue
    if (!namePattern.test(key)) { error.value = () => msg('变量名“{key}”无效：只能使用字母、数字和下划线，并以字母或下划线开头，最长 200 字节。', { key: key || msg('未填写') }); return false }
    if (seen.has(key)) { error.value = () => msg('变量名“{key}”重复。', { key }); return false }
    seen.add(key)
    if (!row.removed && row.value && encoder.encode(row.value).byteLength > 16384) { error.value = () => msg('变量“{key}”的值超过 16384 字节。', { key }); return false }
  }
  if (kept.value > 200) { error.value = () => msg('环境变量最多 200 项。'); return false }
  error.value = null
  return true
}

defineExpose({ validate, reset: rebuild })
</script>

<template>
  <section class="task-env" :aria-label="msg('环境变量')">
    <div class="task-env-heading">
      <h3 class="title-3">{{ msg('环境变量') }}</h3>
      <span class="task-env-count body-6">{{ msg('{count} / 200 项', { count: kept }) }}</span>
    </div>
    <p class="task-env-note body-6">{{ msg('变量值加密保存且不会回显：留空表示保持该键原值不变，删除后执行时不再注入。') }}</p>
    <ul class="task-env-list">
      <li v-for="(row, index) in rows" :key="`${row.key}-${index}`" class="task-env-row" :class="{ removed: row.removed }">
        <span v-if="row.existing" class="task-env-key mono">{{ row.key }}</span>
        <input v-else v-model="row.key" class="task-env-key-input mono" type="text" spellcheck="false" autocomplete="off" :placeholder="msg('变量名')" :aria-label="msg('新环境变量名')" :disabled="disabled" @input="edit" />
        <input v-model="row.value" class="task-env-value" type="text" spellcheck="false" autocomplete="off" :placeholder="row.existing ? msg('留空保持原值') : msg('变量值')" :aria-label="row.existing ? msg('覆盖环境变量 {key} 的值', { key: row.key }) : msg('新环境变量的值')" :disabled="disabled || row.removed" @input="edit" />
        <button type="button" class="icon-button" :title="toggleLabel(row)" :aria-label="toggleLabel(row)" :disabled="disabled" @click="toggle(row)">
          <RotateCcw v-if="row.removed" :size="16" aria-hidden="true" />
          <Trash2 v-else :size="16" aria-hidden="true" />
        </button>
      </li>
      <li v-if="!rows.length" class="task-env-empty body-6">{{ msg('尚未设置环境变量。') }}</li>
    </ul>
    <div class="task-env-actions">
      <button type="button" class="button-sm" :disabled="disabled || kept >= 200" @click="add"><Plus :size="16" aria-hidden="true" />{{ msg('添加变量') }}</button>
      <p v-if="error" class="task-env-error body-6" role="alert">{{ error() }}</p>
    </div>
  </section>
</template>

<style scoped>
.task-env { display: grid; gap: 10px; min-width: 0; max-width: 100%; padding: 14px 16px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); overflow-wrap: anywhere; }
.task-env-heading { display: flex; flex-wrap: wrap; align-items: baseline; justify-content: space-between; gap: 8px; }
.task-env-heading h3 { margin: 0; }
.task-env-count { margin: 0; color: var(--muted); }
.task-env-note { margin: 0; color: var(--muted); overflow-wrap: anywhere; }
.task-env-list { list-style: none; margin: 0; padding: 0; display: grid; gap: 8px; }
.task-env-row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; min-width: 0; }
.task-env-key { flex: 1 1 140px; min-width: 0; overflow-wrap: anywhere; font-size: 13px; }
.task-env-key-input { flex: 1 1 140px; min-width: 0; min-height: 40px; padding: 8px 10px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--bg); }
.task-env-value { flex: 1 1 180px; min-width: 0; min-height: 40px; padding: 8px 10px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--bg); }
.task-env-row.removed .task-env-key { text-decoration: line-through; color: var(--muted); }
.task-env-empty { margin: 0; color: var(--muted); }
.task-env-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
.task-env-error { margin: 0; color: #a0263b; overflow-wrap: anywhere; }
@media (max-width: 480px) {
  .task-env-key, .task-env-key-input, .task-env-value { flex: 1 1 100%; }
}
</style>
