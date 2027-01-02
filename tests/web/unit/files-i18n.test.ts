import { afterEach, expect, it } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { setLocale } from '../../../web/src/i18n'
import RunHistoryFilters from '../../../web/src/components/RunHistoryFilters.vue'
import LogDialog from '../../../web/src/components/LogDialog.vue'

let app: App
afterEach(() => {
  app.unmount()
  setLocale('zh-CN')
})

it('switches run filters and existing validation messages while preserving the search and status value', async () => {
  const root = document.createElement('div')
  app = createApp(RunHistoryFilters, { modelValue: {
    q: '运行中', taskId: '', status: 'running', source: 'manual', slotReleased: '', page: 1, pageSize: 20,
  } })
  app.mount(root)
  const task = root.querySelector<HTMLInputElement>('#run-history-task-id')!
  task.value = 'invalid'
  task.dispatchEvent(new Event('input'))
  root.querySelector('form')!.dispatchEvent(new Event('submit', { cancelable: true }))
  await nextTick()
  expect(root.querySelector('[role="alert"]')?.textContent).toContain('筛选条件无效')
  setLocale('en-US')
  await nextTick()
  expect(root.querySelector('[role="alert"]')?.textContent).toBe('Invalid filters. Check your search or task ID.')
  expect(root.querySelector<HTMLInputElement>('#run-history-q')?.value).toBe('运行中')
  const status = root.querySelector<HTMLSelectElement>('#run-history-status')!
  expect(status.value).toBe('running')
  expect(status.selectedOptions[0]?.text).toBe('Running')
  expect(root.querySelector('#run-history-source option:checked')?.textContent).toBe('Manual')
})

it('switches accessible labels and the existing empty log error without translating the task title', async () => {
  const root = document.createElement('div')
  app = createApp(LogDialog, { logId: '', title: '重试' })
  app.mount(root)
  expect(root.querySelector('[aria-label="关闭日志"]')).not.toBeNull()
  setLocale('en-US')
  await nextTick()
  expect(root.querySelector('h2')?.textContent).toBe('重试')
  expect(root.querySelector('[aria-label="Close log"]')?.getAttribute('title')).toBe('Close log')
  expect(root.querySelector('[role="alert"]')?.textContent).toBe('This run has no log yet.')
  setLocale('zh-CN')
  await nextTick()
  expect(root.querySelector('[role="alert"]')?.textContent).toBe('本次运行尚未生成日志。')
})
