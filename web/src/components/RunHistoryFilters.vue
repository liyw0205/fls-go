<script setup lang="ts">
import { msg } from '../i18n'
import { computed, ref, watch } from 'vue'
import { Search } from '@lucide/vue'
import { parseRunHistoryQuery, type RunHistoryQuery } from '../run-history'
import { runStatuses, type RunSource, type RunStatus, runSourceLabels, runStatusLabels } from '../runs'

const props = defineProps<{ modelValue: RunHistoryQuery }>()
const emit = defineEmits<{ 'update:modelValue': [value: RunHistoryQuery] }>()

const q = ref(props.modelValue.q)
const taskId = ref(props.modelValue.taskId)
const status = ref<RunStatus | ''>(props.modelValue.status)
const source = ref<RunSource | ''>(props.modelValue.source)
const slotReleased = ref<RunHistoryQuery['slotReleased']>(props.modelValue.slotReleased)
const error = ref('')

const filtered = computed(() => Boolean(props.modelValue.q || props.modelValue.taskId || props.modelValue.status || props.modelValue.source || props.modelValue.slotReleased))

watch(() => props.modelValue, value => {
  q.value = value.q
  taskId.value = value.taskId
  status.value = value.status
  source.value = value.source
  slotReleased.value = value.slotReleased
})

function submit() {
  try {
    const parsed = parseRunHistoryQuery({
      q: q.value.trim(),
      task_id: taskId.value.trim(),
      status: status.value,
      source: source.value,
      ...(slotReleased.value ? { slot_released: slotReleased.value } : {}),
      page: '1',
      page_size: String(props.modelValue.pageSize),
    })
    error.value = ''
    emit('update:modelValue', parsed)
  } catch {
    error.value = '筛选条件无效，请检查搜索内容或任务编号。'
  }
}

function reset() {
  q.value = ''
  taskId.value = ''
  status.value = ''
  source.value = ''
  slotReleased.value = ''
  error.value = ''
  emit('update:modelValue', { q: '', taskId: '', status: '', source: '', slotReleased: '', page: 1, pageSize: props.modelValue.pageSize })
}
</script>

<template>
  <form class="run-history-filters" role="search" @submit.prevent="submit">
    <div class="field filter-q"><label for="run-history-q">{{ msg('搜索记录') }}</label><input id="run-history-q" v-model="q" type="search" maxlength="200" autocomplete="off" spellcheck="false" :aria-invalid="Boolean(error)" :aria-describedby="error ? 'run-history-filter-error' : undefined" /></div>
    <div class="field filter-task"><label for="run-history-task-id">{{ msg('任务编号') }}</label><input id="run-history-task-id" v-model="taskId" type="text" maxlength="37" autocomplete="off" spellcheck="false" placeholder="task_..." :aria-invalid="Boolean(error)" :aria-describedby="error ? 'run-history-filter-error' : undefined" /></div>
    <div class="field"><label for="run-history-status">{{ msg('运行状态') }}</label><select id="run-history-status" v-model="status"><option value="">{{ msg('全部') }}</option><option v-for="item in runStatuses" :key="item" :value="item">{{ msg(runStatusLabels[item]) }}</option></select></div>
    <div class="field"><label for="run-history-source">{{ msg('来源') }}</label><select id="run-history-source" v-model="source"><option value="">{{ msg('全部') }}</option><option v-for="item in (['manual', 'cron', 'retry', 'debug'] as const)" :key="item" :value="item">{{ msg(runSourceLabels[item]) }}</option></select></div>
    <div class="field"><label for="run-history-slot">{{ msg('运行名额') }}</label><select id="run-history-slot" v-model="slotReleased"><option value="">{{ msg('全部') }}</option><option value="false">{{ msg('使用中') }}</option><option value="true">{{ msg('已释放') }}</option></select></div>
    <div class="filter-actions">
      <button type="submit" class="button-sm"><Search :size="18" aria-hidden="true" />{{ msg('搜索') }}</button>
      <button v-if="filtered" type="button" class="button-sm reset-filters" @click="reset">{{ msg('清除筛选') }}</button>
    </div>
    <p v-if="error" id="run-history-filter-error" class="filter-error" role="alert">{{ msg(error) }}</p>
  </form>
</template>

<style scoped>
.run-history-filters { display: grid; grid-template-columns: minmax(220px, 2fr) minmax(190px, 1.4fr) repeat(3, minmax(120px, 1fr)); align-items: end; gap: 12px; margin-bottom: 24px; }
.field { margin: 0; }
.filter-actions { grid-column: 1 / -1; display: flex; justify-content: flex-end; gap: 12px; }
.filter-error { grid-column: 1 / -1; margin: 0; color: #a0263b; font-size: 14px; line-height: 20px; }
@media (max-width: 1120px) {
  .run-history-filters { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .filter-q, .filter-task { grid-column: span 2; }
}
@media (max-width: 560px) {
  .run-history-filters { grid-template-columns: minmax(0, 1fr); }
  .filter-q, .filter-task, .filter-actions, .filter-error { grid-column: 1; }
  .filter-actions { justify-content: flex-start; flex-wrap: wrap; }
  .reset-filters { margin-left: auto; }
}
</style>
