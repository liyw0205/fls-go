<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue'
import { ChevronLeft, ChevronRight, RefreshCw, Search, X } from '@lucide/vue'
import PickerDialog from './PickerDialog.vue'
import { ApiError } from '../api'
import type { TaskNotify } from '../models'
import { getChannel, getDefaults, listChannels, notificationChannelLabel, type Channel, type ChannelPage, type NotifyDefaults } from '../notifications'
import { useSessionStore } from '../session'

const props = defineProps<{ modelValue: TaskNotify; disabled?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: TaskNotify] }>()
const session = useSessionStore()
const id = useId()
const metadata = ref<Record<string, Channel>>({})
const defaults = ref<NotifyDefaults | null>(null)
const selectedLoading = ref(false)
const selectionError = ref<string | (() => string)>('')
const dialog = ref<InstanceType<typeof PickerDialog> | null>(null)
const q = ref('')
const page = ref(1)
const result = ref<ChannelPage | null>(null)
const browseLoading = ref(false)
const browseError = ref('')
let selectedController: AbortController | null = null
let browseController: AbortController | null = null
let validationController: AbortController | null = null
let selectedGeneration = 0
let browseGeneration = 0
let validationGeneration = 0
const selectedIDs = computed(() => props.modelValue.mode === 'default' ? defaults.value?.ids ?? [] : props.modelValue.ids)
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
const signature = () => JSON.stringify(props.modelValue)
const scope = () => ({ instance: session.instanceId, session: session.session })
const current = (value: ReturnType<typeof scope>) => session.authenticated && value.instance === session.instanceId && value.session === session.session

function stopSelected() { selectedGeneration++; selectedController?.abort(); selectedLoading.value = false }
function stopBrowse() { browseGeneration++; browseController?.abort(); browseLoading.value = false }
function stopValidation() { validationGeneration++; validationController?.abort() }
function failure(cause: unknown) {
  return cause instanceof ApiError && cause.status === 404 ? '所选通知渠道不存在，请移除或重新选择。' : '无法加载通知配置，请重试；任务尚未保存。'
}
async function readChannels(ids: string[], signal: AbortSignal) {
  const channels: Channel[] = []
  for (let index = 0; index < ids.length; index += 4) {
    if (signal.aborted) return []
    channels.push(...await Promise.all(ids.slice(index, index + 4).map(value => getChannel(value, signal))))
  }
  return channels
}
function unavailable(channel: Channel) { return channel.auth_bound ? msg('仅用于登录验证') : !channel.enabled ? msg('已停用') : '' }

async function readSelected(refresh = false) {
  stopSelected()
  const mode = props.modelValue.mode
  if (mode === 'none' || !session.authenticated) return
  const epoch = selectedGeneration, context = scope(), original = signature()
  selectedController = new AbortController()
  const signal = selectedController.signal
  selectedLoading.value = true
  selectionError.value = ''
  try {
    const policy = mode === 'default' ? await getDefaults(signal) : null
    if (epoch !== selectedGeneration || signal.aborted || !current(context) || original !== signature()) return
    const ids = policy?.ids ?? [...props.modelValue.ids]
    if (ids.length > 100) { selectionError.value = '通知渠道不能超过100项，请调整默认策略。'; return }
    const channels = await readChannels(refresh ? ids : ids.filter(value => !metadata.value[value]), signal)
    if (epoch !== selectedGeneration || signal.aborted || !current(context) || original !== signature()) return
    for (const channel of channels) metadata.value[channel.id] = channel
    defaults.value = policy
    const invalid = ids.map(value => metadata.value[value]).find(value => value && unavailable(value))
    if (invalid) selectionError.value = () => msg('{name}：{reason}，请调整通知选择。', { name: invalid.name, reason: unavailable(invalid) })
  } catch (cause) {
    if (epoch === selectedGeneration && !signal.aborted && current(context)) selectionError.value = failure(cause)
  } finally { if (epoch === selectedGeneration) selectedLoading.value = false }
}

async function load(next = 1) {
  if (props.disabled || !session.authenticated) return
  stopBrowse()
  const epoch = browseGeneration, context = scope()
  browseController = new AbortController()
  const signal = browseController.signal
  page.value = next
  result.value = null
  browseLoading.value = true
  browseError.value = ''
  try {
    const value = await listChannels(next, q.value.trim(), signal)
    if (epoch !== browseGeneration || signal.aborted || !current(context)) return
    const last = Math.max(1, Math.ceil(value.total / 20))
    if (next > last) { await load(last); return }
    result.value = value
  } catch (cause) {
    if (epoch === browseGeneration && !signal.aborted && current(context)) browseError.value = failure(cause)
  } finally { if (epoch === browseGeneration) browseLoading.value = false }
}

function chooseMode(mode: TaskNotify['mode']) {
  if (props.disabled) return
  emit('update:modelValue', { mode, ids: mode === 'custom' ? [...props.modelValue.ids] : [] })
}
function select(channel: Channel, checked: boolean) {
  if (props.disabled || props.modelValue.mode !== 'custom') return
  if (checked && (unavailable(channel) || props.modelValue.ids.length >= 100)) return
  if (checked) metadata.value[channel.id] ??= channel
  const ids = props.modelValue.ids.filter(value => value !== channel.id)
  if (checked) ids.push(channel.id)
  emit('update:modelValue', { mode: 'custom', ids: ids.sort() })
}
function remove(value: string) {
  if (!props.disabled) emit('update:modelValue', { mode: 'custom', ids: props.modelValue.ids.filter(item => item !== value) })
}
function onOpen() { void load() }
function onClose() { stopBrowse() }

async function validate(): Promise<boolean> {
  stopValidation()
  selectionError.value = ''
  if (props.modelValue.mode === 'none') return session.authenticated
  if (selectedLoading.value) { selectionError.value = '通知配置仍在加载，请稍后保存。'; return false }
  const epoch = validationGeneration, context = scope(), original = signature()
  validationController = new AbortController()
  const signal = validationController.signal
  try {
    const policy = props.modelValue.mode === 'default' ? await getDefaults(signal) : null
    if (epoch !== validationGeneration || signal.aborted || !current(context) || original !== signature()) return false
    if (policy && (!defaults.value || policy.revision !== defaults.value.revision || JSON.stringify(policy.ids) !== JSON.stringify(defaults.value.ids))) {
      selectionError.value = '默认通知策略已变化，请刷新通知配置后确认。'; return false
    }
    const ids = policy?.ids ?? [...props.modelValue.ids]
    if (ids.length > 100 || !policy && !ids.length) { selectionError.value = '请选择 1–100 个通知渠道。'; return false }
    const channels = await readChannels(ids, signal)
    if (epoch !== validationGeneration || signal.aborted || !current(context) || original !== signature()) return false
    for (const channel of channels) {
      if (unavailable(channel)) { selectionError.value = () => msg('{name}：{reason}，请调整通知选择。', { name: channel.name, reason: unavailable(channel) }); return false }
      if (metadata.value[channel.id]?.revision !== channel.revision) { selectionError.value = () => msg('{name} 已更新，请刷新通知配置后确认。', { name: channel.name }); return false }
    }
    if (policy) {
      const latest = await getDefaults(signal)
      if (latest.revision !== policy.revision || JSON.stringify(latest.ids) !== JSON.stringify(policy.ids)) { selectionError.value = '默认通知策略已变化，请刷新通知配置后确认。'; return false }
    }
    return epoch === validationGeneration && !signal.aborted && current(context) && original === signature()
  } catch (cause) {
    if (epoch === validationGeneration && !signal.aborted && current(context)) selectionError.value = failure(cause)
    return false
  }
}

watch(() => signature(), () => { stopValidation(); selectionError.value = ''; if (props.modelValue.mode !== 'custom') { dialog.value?.close(); stopBrowse() } void readSelected() }, { immediate: true })
watch([() => session.instanceId, () => session.session], () => {
  stopSelected(); stopBrowse(); stopValidation()
  metadata.value = {}; defaults.value = null; result.value = null; dialog.value?.close(); q.value = ''; selectionError.value = ''; browseError.value = ''
  void readSelected()
})
watch(() => props.disabled, value => { if (value) { stopBrowse(); dialog.value?.close() } })
onBeforeUnmount(() => { stopSelected(); stopBrowse(); stopValidation() })
defineExpose({ validate })
</script>

<template>
  <section class="notification-picker" :aria-labelledby="`${id}-title`">
    <div class="picker-heading"><h2 :id="`${id}-title`" class="title-3">{{ msg('任务通知') }}</h2><RouterLink to="/notifications" class="body-6">{{ msg('通知渠道') }}</RouterLink></div>
    <fieldset class="notification-modes" :disabled="disabled || !session.authenticated" :aria-describedby="selectionError ? `${id}-error` : undefined">
      <legend class="body-6">{{ msg('通知方式') }}</legend>
      <label v-for="mode in [{ value: 'none', label: msg('不通知') }, { value: 'default', label: msg('默认策略') }, { value: 'custom', label: msg('自定义渠道') }] as const" :key="mode.value" class="body-6"><input type="radio" :name="id" :value="mode.value" :checked="modelValue.mode === mode.value" @change="chooseMode(mode.value)" />{{ mode.label }}</label>
    </fieldset>
    <template v-if="modelValue.mode !== 'none' && session.authenticated">
      <p v-if="selectedLoading" class="body-6" role="status">{{ msg('正在加载通知配置') }}</p>
      <p v-if="selectionError" :id="`${id}-error`" class="error body-6" role="alert">{{ typeof selectionError === 'string' ? msg(selectionError) : selectionError() }}</p>
      <div class="picker-row body-6"><span>{{ modelValue.mode === 'default' ? msg('默认策略') : msg('已选 {count} / 100 项', { count: modelValue.ids.length }) }}</span><button type="button" class="icon-button" :title="msg('刷新通知配置')" :aria-label="msg('刷新通知配置')" :disabled="disabled || selectedLoading" @click="readSelected(true)"><RefreshCw aria-hidden="true" /></button></div>
      <ul class="selected-channels">
        <li v-for="value in selectedIDs" :key="value" class="body-6"><span>{{ metadata[value]?.name ?? value }}<small v-if="metadata[value]">{{ notificationChannelLabel(metadata[value]!.channel) }}<template v-if="unavailable(metadata[value]!)"> · {{ unavailable(metadata[value]!) }}</template></small></span><button v-if="modelValue.mode === 'custom'" type="button" class="icon-button" :title="msg('移除通知渠道 {name}', { name: metadata[value]?.name ?? value })" :aria-label="msg('移除通知渠道 {name}', { name: metadata[value]?.name ?? value })" :disabled="disabled" @click="remove(value)"><X aria-hidden="true" /></button></li>
      </ul>
      <p v-if="modelValue.mode === 'default' && defaults && !selectedIDs.length" class="body-6">{{ msg('默认策略未选择渠道') }}</p>
      <PickerDialog v-if="modelValue.mode === 'custom'" ref="dialog" class="channel-choice" :label="msg('自定义渠道')" :summary="msg('已选 {count} / 100 项', { count: modelValue.ids.length })" :title="msg('选择通知渠道')" :disabled="disabled" wide @open="onOpen" @close="onClose">
        <fieldset class="picker-content" :disabled="disabled">
          <div class="field"><label :for="`${id}-search`">{{ msg('搜索通知渠道') }}</label><div class="picker-row"><input :id="`${id}-search`" v-model="q" type="search" @input.stop @keydown.enter.prevent="load()" /><button type="button" class="icon-button" :title="msg('搜索通知渠道')" :aria-label="msg('搜索通知渠道')" :disabled="browseLoading" @click="load()"><Search aria-hidden="true" /></button></div></div>
          <p v-if="browseLoading" class="body-6" role="status">{{ msg('正在加载通知渠道') }}</p>
          <p v-if="browseError" class="error body-6" role="alert">{{ msg(browseError) }}</p>
          <button v-if="browseError" type="button" class="button-sm" @click="load(page)"><RefreshCw aria-hidden="true" />{{ msg('重试') }}</button>
          <ul v-if="result" class="picker-list"><li v-for="channel in result.items" :key="channel.id"><label class="body-6"><input type="checkbox" :aria-label="msg('选择通知渠道 {name}', { name: channel.name })" :checked="modelValue.ids.includes(channel.id)" :disabled="Boolean(unavailable(channel)) || !modelValue.ids.includes(channel.id) && modelValue.ids.length >= 100" @change="select(channel, ($event.target as HTMLInputElement).checked)" /><span>{{ channel.name }}<small>{{ notificationChannelLabel(channel.channel) }}<template v-if="unavailable(channel)"> · {{ unavailable(channel) }}</template></small></span></label></li></ul>
          <p v-if="result && !result.total" class="body-6">{{ msg('没有符合条件的通知渠道') }}</p>
          <div v-if="result" class="picker-row body-6"><span>{{ msg('共 {count} 项，第 {page} / {pages} 页', { count: result.total, page, pages }) }}</span><button type="button" class="icon-button" :title="msg('上一页通知渠道')" :aria-label="msg('上一页通知渠道')" :disabled="browseLoading || page <= 1" @click="load(page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" :title="msg('下一页通知渠道')" :aria-label="msg('下一页通知渠道')" :disabled="browseLoading || page >= pages" @click="load(page + 1)"><ChevronRight aria-hidden="true" /></button></div>
        </fieldset>
      </PickerDialog>
    </template>
  </section>
</template>

<style scoped>
.notification-picker { min-width: 0; margin-bottom: 24px; }
.picker-heading, .picker-row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.picker-heading { justify-content: space-between; margin-bottom: 12px; }
.picker-heading h2, p { margin: 0 0 12px; }
.notification-modes { display: flex; flex-wrap: wrap; gap: 12px 24px; margin: 0 0 12px; padding: 0; border: 0; }
.notification-modes legend { margin-bottom: 8px; }
.notification-modes label { display: flex; align-items: center; gap: 8px; min-height: 44px; }
.picker-row > span, .picker-row > input { flex: 1; min-width: 0; }
.picker-content { min-width: 0; border: 0; margin: 0; padding: 12px 0; }
.selected-channels, .picker-list { list-style: none; padding: 0; margin: 0; }
.selected-channels li, .picker-list label { display: flex; align-items: center; gap: 12px; min-height: 44px; padding: 8px 0; }
.selected-channels li > span, .picker-list label > span { flex: 1; min-width: 0; overflow-wrap: anywhere; }
small { display: block; font-size: 12px; line-height: 16px; color: #60646c; }

.picker-content { overflow-wrap: anywhere; }
.icon-button { flex: 0 0 44px; width: 44px; height: 44px; }
.error { color: #a0263b; overflow-wrap: anywhere; }
</style>
