<script setup lang="ts">
import { msg } from '../i18n'
import { computed, ref } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { ArrowLeft, Pencil } from '@lucide/vue'
import FileEditor from '../components/FileEditor.vue'
import { isTaskID } from '../models'

const route = useRoute()
const id = computed(() => isTaskID(route.params.id) ? route.params.id : '')
const editor = ref<InstanceType<typeof FileEditor> | null>(null)
defineExpose({ refresh: () => editor.value?.refresh() })
</script>

<template>
  <section aria-labelledby="task-config-title"><RouterLink to="/tasks" class="back-link button-sm"><ArrowLeft :size="18" aria-hidden="true" />{{ msg('返回任务') }}</RouterLink><div class="section-heading"><h1 id="task-config-title" class="heading-6">{{ msg('任务配置') }}</h1><RouterLink v-if="id" :to="`/tasks/${id}/edit`" class="button-sm"><Pencil :size="18" aria-hidden="true" />{{ msg('编辑任务') }}</RouterLink></div><FileEditor v-if="id" ref="editor" :task-id="id" /></section>
</template>

<style scoped>
a { color: #056451; overflow-wrap: anywhere; }
.back-link, .section-heading a { display: inline-flex; align-items: center; gap: 8px; min-height: 44px; }
</style>
