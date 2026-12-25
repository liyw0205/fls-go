import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../../web/src/api'
import { createPanelRouter } from '../../../../web/src/router'
import { listReferences, saveReference } from '../../../../web/src/references'
import { useOnboardingStore } from '../../../../web/src/onboarding'
import { useSessionStore } from '../../../../web/src/session'
import { taskFixture } from '../../fixtures/task-fixture'
import TaskBulkControls from '../../../../web/src/components/TaskBulkControls.vue'

const instance = 'test-instance'
const task = taskFixture()
const apps: App[] = []
const ok = (data: unknown, status = 200, requestId?: string) => Response.json({ ok: true, data, ...(requestId ? { request_id: requestId } : {}) }, { status })

function preview(expiresAt = '2099-01-01T00:00:00Z') {
  return {
    kind: 'tasks.bulk',
    items: [{ id: task.id, name: task.name, revision: task.revision, can_apply: true }],
    effects: { action: 'disable', total: 1 }, intent_hash: 'a'.repeat(64),
    confirmation_token: `${'b'.repeat(32)}.${'c'.repeat(64)}`, expires_at: expiresAt,
  }
}

async function mount(action: 'disable' | 'enable' = 'disable') {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = instance
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  session.status = 'ready'
  api.csrf = session.session.csrf_token
  const onboarding = useOnboardingStore(pinia)
  onboarding.state = { revision: 3, complete: true, next_step: '', notification: { status: 'skipped', configuration_available: false }, bots: { status: 'skipped', configuration_available: false } }
  onboarding.phase = 'ready'
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push('/tasks')
  const root = document.createElement('div')
  root.id = 'app'
  document.body.append(root)
  const app = createApp(TaskBulkControls, { tasks: [task], action })
  app.use(pinia).use(router).mount(root)
  apps.push(app)
  return { app, root, session }
}

const clickText = (root: ParentNode, label: string) => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(button => button.textContent?.includes(label))?.click()
const clickExact = (root: ParentNode, label: string) => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(button => button.textContent?.trim() === label)?.click()
const previewCalls = (fetcher: ReturnType<typeof vi.fn>) => fetcher.mock.calls.filter(([url]) => url === '/api/v1/operations/preview')
const bulkCalls = (fetcher: ReturnType<typeof vi.fn>) => fetcher.mock.calls.filter(([url]) => url === '/api/v1/tasks/bulk')

beforeEach(() => { localStorage.clear(); api.csrf = null })
afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  document.body.replaceChildren()
  localStorage.clear()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('uses the row-selected action and invalidates its preview when the action changes', async () => {
  const value = preview()
  const fetcher = vi.fn().mockResolvedValue(ok({ ...value, effects: { ...value.effects, action: 'enable' } }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount('enable')
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('启用预览'))
  expect(JSON.parse((previewCalls(fetcher)[0]![1] as RequestInit).body as string).options.action).toBe('enable')
  const select = view.root.querySelector('select')!
  select.value = 'delete'
  select.dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  expect(view.root.textContent).not.toContain('启用预览')
  expect(view.root.querySelector('.task-bulk-preview')).toBeNull()
  expect(bulkCalls(fetcher)).toHaveLength(0)
})

it('does not send a business write when its recovery reference cannot be saved', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok(preview()))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('停用预览'))
  clickText(view.root, '确认停用')
  await nextTick()
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('quota') })
  clickExact(document, '确认停用')
  await nextTick()
  expect(bulkCalls(fetcher)).toHaveLength(0)
  expect(view.root.textContent).toContain('无法保存操作记录')
})

it('keeps an unknown submission locked and never creates a replacement request', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok(preview())).mockRejectedValueOnce(new TypeError('connection lost'))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('停用预览'))
  clickText(view.root, '确认停用')
  await nextTick()
  clickExact(document, '确认停用')
  await vi.waitFor(() => expect(view.root.textContent).toContain('上次批量操作结果尚未确认'))
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(previewCalls(fetcher)).toHaveLength(2))
  expect(bulkCalls(fetcher)).toHaveLength(1)
  expect(listReferences(instance, 'admin')).toHaveLength(1)
})

it('restores the no-retry lock from the saved reference after the controls remount', async () => {
  saveReference(instance, 'admin', { request_id: 'd'.repeat(32), idempotency_key: 'e'.repeat(32), target: 'tasks.bulk', status: 'unknown' })
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const first = await mount()
  first.app.unmount()
  apps.splice(apps.indexOf(first.app), 1)
  first.root.remove()
  const second = await mount()
  const previewButton = Array.from(second.root.querySelectorAll<HTMLButtonElement>('button')).find(button => button.textContent?.trim() === '预览')!
  expect(previewButton.disabled).toBe(false)
  expect(second.root.textContent).toContain('结果尚未确认')
  clickText(second.root, '预览')
  await vi.waitFor(() => expect(previewCalls(fetcher)).toHaveLength(1))
  expect(bulkCalls(fetcher)).toHaveLength(0)
})

it('does not retain the previous subject reference when the next scope storage is unreadable', async () => {
  const requestId = 'd'.repeat(32)
  saveReference(instance, 'admin', { request_id: requestId, idempotency_key: 'e'.repeat(32), target: 'tasks.bulk', status: 'unknown' })
  vi.stubGlobal('fetch', vi.fn())
  const view = await mount()
  expect(view.root.textContent).toContain('结果尚未确认')
  expect(view.root.textContent).not.toContain(requestId)
  vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('blocked') })
  view.session.session = { ...view.session.session!, subject: 'another-admin' }
  await nextTick()
  expect(view.root.textContent).not.toContain(requestId)
  expect(view.root.querySelector('a')).toBeNull()
  expect(Array.from(view.root.querySelectorAll<HTMLButtonElement>('button')).find(button => button.textContent?.trim() === '预览')?.disabled).toBe(false)
})

it('disables an open confirmation as its preview expires without sending a write', async () => {
  vi.useFakeTimers()
  const base = new Date('2026-12-12T00:00:00Z').getTime()
  vi.setSystemTime(base)
  const fetcher = vi.fn().mockResolvedValue(ok(preview(new Date(base + 2000).toISOString())))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('停用预览'))
  clickText(view.root, '确认停用')
  await nextTick()
  const confirmButton = Array.from(document.querySelectorAll<HTMLButtonElement>('[role="alertdialog"] button')).find(button => button.textContent?.trim() === '确认停用')!
  await vi.advanceTimersByTimeAsync(2100)
  await nextTick()
  expect(confirmButton.disabled).toBe(true)
  confirmButton.click()
  expect(bulkCalls(fetcher)).toHaveLength(0)
  clickExact(document, '返回')
  await nextTick()
  expect(view.root.hasAttribute('inert')).toBe(false)
})

it('accepts only one write when confirmation is clicked twice', async () => {
  let finish!: (response: Response) => void
  const fetcher = vi.fn().mockImplementation((url: string) => url === '/api/v1/operations/preview'
    ? Promise.resolve(ok(preview())) : new Promise<Response>(resolve => { finish = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('停用预览'))
  clickText(view.root, '确认停用')
  await nextTick()
  clickExact(document, '确认停用')
  clickExact(document, '确认停用')
  await nextTick()
  expect(bulkCalls(fetcher)).toHaveLength(1)
  const reference = listReferences(instance, 'admin')[0]!
  expect(reference.status).toBe('unknown')
  finish(ok({}, 202, reference.request_id))
  await nextTick()
  expect(bulkCalls(fetcher)).toHaveLength(1)
})

it('updates preview expiry reactively and restores inert state when the session changes', async () => {
  vi.useFakeTimers()
  const base = new Date('2026-12-12T00:00:00Z').getTime()
  vi.setSystemTime(base)
  const fetcher = vi.fn().mockResolvedValueOnce(ok(preview(new Date(base + 1000).toISOString()))).mockResolvedValue(ok(preview()))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('停用预览'))
  await vi.advanceTimersByTimeAsync(1100)
  await nextTick()
  expect(view.root.textContent).toContain('预览已过期')
  expect(Array.from(view.root.querySelectorAll('button')).find(button => button.textContent?.includes('确认停用'))?.disabled).toBe(true)
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('2099'))
  clickText(view.root, '确认停用')
  await nextTick()
  expect(view.root.hasAttribute('inert')).toBe(true)
  view.session.session = null
  await nextTick()
  expect(view.root.hasAttribute('inert')).toBe(false)
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
})

it('restores the application focus boundary when unmounted with confirmation open', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(preview())))
  const view = await mount()
  clickText(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('停用预览'))
  clickText(view.root, '确认停用')
  await nextTick()
  expect(view.root.hasAttribute('inert')).toBe(true)
  view.app.unmount()
  apps.splice(apps.indexOf(view.app), 1)
  expect(view.root.hasAttribute('inert')).toBe(false)
})
