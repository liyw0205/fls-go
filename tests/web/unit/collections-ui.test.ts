import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, h, nextTick, reactive, type App, type Component } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { useOnboardingStore } from '../../../web/src/onboarding'
import { listReferences, saveReference } from '../../../web/src/references'
import type { CollectionChange } from '../../../web/src/collections'
import CollectionEditor from '../../../web/src/components/CollectionEditor.vue'
import CollectionPicker from '../../../web/src/components/CollectionPicker.vue'
import TaskBulkControls from '../../../web/src/components/TaskBulkControls.vue'
import TaskFilters from '../../../web/src/components/TaskFilters.vue'
import CollectionsView from '../../../web/src/views/CollectionsView.vue'
import { collectionFixture, collectionPreview, collectionReceipt } from '../fixtures/collection-fixture'
import { taskFixture } from '../fixtures/task-fixture'

const instance = 'collections-test'
const collection = collectionFixture()
const apps: App[] = []
const ok = (data: unknown, status = 200, requestId?: string) => Response.json({ ok: true, data, ...(requestId ? { request_id: requestId } : {}) }, { status })
const click = (root: ParentNode, label: string) => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(button => button.textContent?.trim() === label)?.click()
const input = (root: ParentNode, selector: string, value: string) => { const element = root.querySelector<HTMLInputElement>(selector)!; element.value = value; element.dispatchEvent(new Event('input', { bubbles: true })) }
const submit = (root: ParentNode) => root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))

async function mount(component: Component, initial: Record<string, unknown>, path = '/collections') {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = instance
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  session.status = 'ready'
  api.csrf = session.session.csrf_token
  const onboarding = useOnboardingStore(pinia)
  onboarding.phase = 'ready'
  onboarding.state = { revision: 3, complete: true, next_step: '', notification: { status: 'skipped', configuration_available: false }, bots: { status: 'skipped', configuration_available: false } }
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push(path)
  document.body.replaceChildren()
  const root = document.createElement('div')
  root.id = 'app'
  document.body.append(root)
  const props = reactive(initial)
  const app = createApp({ render: () => h(component, props) }).use(pinia).use(router)
  app.mount(root)
  apps.push(app)
  await nextTick()
  return { root, props, session, router, app }
}
beforeEach(() => { localStorage.clear(); api.csrf = null })
afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  document.body.replaceChildren()
  localStorage.clear()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('persists the reference before one confirmed create and emits only a validated receipt', async () => {
  const change: CollectionChange = { action: 'create', collection: null, input: { name: '新合集', remark: '' } }
  const saved = vi.fn()
  const fetcher = vi.fn().mockImplementation((url: string, options: RequestInit) => {
    if (url.endsWith('/preview')) return ok(collectionPreview(change))
    const reference = listReferences(instance, 'admin')[0]!
    expect(reference.status).toBe('unknown')
    expect((options.headers as Headers).get('X-Request-ID')).toBe(reference.request_id)
    return ok(collectionReceipt(reference, change), 201, reference.request_id)
  })
  vi.stubGlobal('fetch', fetcher)
  await mount(CollectionEditor, { mode: 'create', collection: null, onSaved: saved })
  input(document.body, 'input', '新合集')
  submit(document.body)
  await vi.waitFor(() => expect(document.body.textContent).toContain('合集变更预览'))
  click(document.body, '新建合集确认')
  await nextTick()
  click(document, '确认新建合集')
  click(document, '确认新建合集')
  await vi.waitFor(() => expect(saved).toHaveBeenCalledTimes(1))
  expect(fetcher.mock.calls.filter(([url]) => url === '/api/v1/collections')).toHaveLength(1)
  expect(listReferences(instance, 'admin')[0]?.status).toBe('succeeded')
})

it('invalidates an open edit confirmation when fields or collection revisions change', async () => {
  const change: CollectionChange = { action: 'update', collection, input: { name: collection.name, remark: collection.remark } }
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(collectionPreview(change))))
  const view = await mount(CollectionEditor, { mode: 'update', collection })
  submit(document.body)
  await vi.waitFor(() => expect(document.body.textContent).toContain('合集变更预览'))
  click(document.body, '编辑合集确认')
  await nextTick()
  expect(document.querySelector('[role="alertdialog"]')).not.toBeNull()
  input(document.body, '.collection-editor-modal input', '不同名称')
  await nextTick()
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
  expect(document.body.querySelector('[role="alertdialog"]')).toBeNull()
  expect(document.body.querySelector('.editor-preview')).toBeNull()
  view.props.collection = { ...collection, revision: 4 }
  await nextTick()
  expect(document.body.querySelector<HTMLInputElement>('.collection-editor-modal input')?.value).toBe('不同名称')
})

it('does not write when local storage cannot preserve recovery evidence', async () => {
  const change: CollectionChange = { action: 'delete', collection, input: { name: collection.name, remark: collection.remark } }
  const fetcher = vi.fn().mockResolvedValue(ok(collectionPreview(change)))
  vi.stubGlobal('fetch', fetcher)
  await mount(CollectionEditor, { mode: 'delete', collection })
  submit(document.body)
  await vi.waitFor(() => expect(document.body.textContent).toContain('合集变更预览'))
  click(document.body, '删除合集确认')
  await nextTick()
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('quota') })
  click(document, '确认删除合集')
  await nextTick()
  expect(fetcher).toHaveBeenCalledTimes(1)
  expect(document.body.textContent).toContain('无法保存操作记录')
})

it('locks a lost-response deletion through remount without replacing the original identity', async () => {
  const change: CollectionChange = { action: 'delete', collection, input: { name: collection.name, remark: collection.remark } }
  const fetcher = vi.fn().mockResolvedValueOnce(ok(collectionPreview(change))).mockRejectedValueOnce(new TypeError('lost response'))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(CollectionEditor, { mode: 'delete', collection })
  submit(document.body)
  await vi.waitFor(() => expect(document.body.textContent).toContain('合集变更预览'))
  click(document.body, '删除合集确认')
  await nextTick()
  click(document, '确认删除合集')
  await vi.waitFor(() => expect(document.body.textContent).toContain('结果尚未确认'))
  const reference = listReferences(instance, 'admin')[0]!
  view.app.unmount()
  apps.splice(apps.indexOf(view.app), 1)
  view.root.remove()
  await mount(CollectionEditor, { mode: 'create', collection: null })
  expect(document.body.querySelector('.collection-editor-modal')?.textContent || '').not.toContain(reference.request_id)
  await vi.waitFor(() => expect(document.body.textContent).toContain('结果尚未确认'))
  input(document.body, '.collection-editor-modal input', '改名后可预览但不重复写')
  submit(document.body.querySelector('.collection-editor-modal')!)
  await vi.waitFor(() => expect(fetcher.mock.calls.some(call => call[0] !== '/api/v1/operations/by-request/' + reference.request_id)).toBe(true))
  // Only read-only preview requests were issued; never a second write POST.
  const writes = fetcher.mock.calls.filter(call => String(call[0]) !== '/api/v1/operations/preview' && !String(call[0]).startsWith('/api/v1/operations/'))
  expect(writes).toHaveLength(1)
  for (const call of fetcher.mock.calls.slice(2).filter(call => String(call[0]).startsWith('/api/v1/operations/by-request/'))) {
    expect(call[0]).toBe('/api/v1/operations/by-request/' + reference.request_id)
    expect(call[1]).toEqual(expect.objectContaining({ method: 'GET' }))
  }
  expect(listReferences(instance, 'admin')).toHaveLength(1)
})

it('does not reuse an expired confirmation and clears the previous scope recovery state', async () => {
  const change: CollectionChange = { action: 'delete', collection, input: { name: collection.name, remark: collection.remark } }
  const fetcher = vi.fn().mockResolvedValue(ok({ ...collectionPreview(change), expires_at: '2020-01-01T00:00:00Z' }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(CollectionEditor, { mode: 'delete', collection })
  submit(document.body)
  await vi.waitFor(() => expect(document.body.textContent).toContain('预览已过期'))
  click(document.body, '删除合集确认')
  await nextTick()
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
  view.session.instanceId = 'other-instance'
  await nextTick()
  expect(document.body.querySelector('.editor-preview')).toBeNull()
  expect(fetcher).toHaveBeenCalledTimes(1)
})

it('keeps not-found recovery references unresolved for writes while allowing read-only preview', async () => {
  saveReference(instance, 'admin', { request_id: '8'.repeat(32), idempotency_key: '9'.repeat(32), target: 'collections.create', status: 'not_found' })
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await mount(CollectionEditor, { mode: 'create', collection: null })
  input(document.body, 'input', 'x')
  submit(document.body)
  await vi.waitFor(() => expect(fetcher.mock.calls.some(call => call[0] === '/api/v1/operations/preview')).toBe(true))
  const writes = fetcher.mock.calls.filter(call => String(call[0]) !== '/api/v1/operations/preview' && !String(call[0]).startsWith('/api/v1/operations/'))
  expect(writes).toHaveLength(0)
  expect(document.body.textContent).toContain('结果尚未确认')
})

it('paginates a collection selector instead of pretending the first page is complete', async () => {
  const selected = vi.fn()
  const fetcher = vi.fn().mockImplementation((url: string) => {
    const page = Number(new URL(url, 'http://panel.invalid').searchParams.get('page'))
    return ok({ items: [collectionFixture({ name: `Page ${page}` })], page, page_size: 20, total: 21 })
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(CollectionPicker, { modelValue: '', 'onUpdate:modelValue': selected })
  view.root.querySelector<HTMLButtonElement>('.picker-trigger')!.click()
  const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]')!
  await vi.waitFor(() => expect(dialog().textContent).toContain('Page 1'))
  dialog().querySelector<HTMLButtonElement>('[aria-label="下一页合集"]')!.click()
  await vi.waitFor(() => expect(dialog().textContent).toContain('Page 2'))
  expect(dialog().textContent).toContain('共 21 项，第 2 / 2 页')
  const radio = dialog().querySelector<HTMLInputElement>('input[type="radio"]')!
  radio.click()
  await nextTick()
  expect(selected).toHaveBeenCalledWith(collection.id)
  expect(fetcher.mock.calls.some(([url]) => url.includes('page=2'))).toBe(true)
})

it('invalidates a membership confirmation when its fixed target changes', async () => {
  const task = taskFixture()
  const fetcher = vi.fn().mockResolvedValue(ok({ kind: 'tasks.bulk', items: [{ id: task.id, name: task.name, revision: task.revision, can_apply: true }],
    effects: { action: 'move', total: 1, collection_id: collection.id, tasks_retained: true, runs_retained: true },
    intent_hash: 'a'.repeat(64), confirmation_token: `${'b'.repeat(32)}.${'c'.repeat(64)}`, expires_at: '2099-01-01T00:00:00Z' }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(TaskBulkControls, { tasks: [task], action: 'move', collection })
  click(view.root, '预览')
  await vi.waitFor(() => expect(view.root.textContent).toContain('移动到合集预览'))
  click(view.root, '确认移动到合集 1 项')
  await nextTick()
  expect(document.querySelector('[role="alertdialog"]')).not.toBeNull()
  view.props.collection = collectionFixture({ id: `collection_${'b'.repeat(32)}` })
  await nextTick()
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
  expect(view.root.textContent).not.toContain('移动到合集预览')
  expect(fetcher).toHaveBeenCalledTimes(1)
})

it('reads collection member lists with the exact filter and resets selection when adding', async () => {
  const task = taskFixture({ collection_id: collection.id })
  const fetcher = vi.fn().mockImplementation((url: string) => url.includes('/tasks?')
    ? ok({ items: [task], page: 1, page_size: 20, total: 1 }) : ok(collection))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(CollectionsView, {}, `/collections/${collection.id}`)
  await vi.waitFor(() => expect(view.root.querySelector('input[type="checkbox"]')).not.toBeNull())
  expect(fetcher.mock.calls.some(([url]) => url.includes(`collection_id=${collection.id}`))).toBe(true)
  view.root.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click()
  await nextTick()
  expect(view.root.querySelector('[aria-label="批量任务管理"]')).not.toBeNull()
  click(view.root, '添加任务')
  await vi.waitFor(() => expect(view.router.currentRoute.value.query.tab).toBe('add'))
  await nextTick()
  expect(view.root.querySelector('input[type="checkbox"]')?.hasAttribute('checked')).toBe(false)
  expect(view.root.querySelector('.task-bulk')).toBeNull()
})

it('shows a deleted collection as unavailable without presenting its stale member list', async () => {
  vi.stubGlobal('fetch', vi.fn().mockImplementation((url: string) => url.includes('/tasks?')
    ? ok({ items: [], page: 1, page_size: 20, total: 0 }) : Response.json({ ok: false, error: { code: 'not_found', message: 'Not found' } }, { status: 404 })))
  const view = await mount(CollectionsView, {}, `/collections/${collection.id}`)
  await vi.waitFor(() => expect(view.root.textContent).toContain('合集已删除或不存在'))
  expect(view.root.querySelector('.collection-member-list')).toBeNull()
})

it('combines enabled and collection filters and clears both explicitly', async () => {
  const updated = vi.fn()
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(collection)))
  const view = await mount(TaskFilters, { modelValue: { q: '同步', enabled: '', collectionId: collection.id, page: 2, pageSize: 20 }, 'onUpdate:modelValue': updated })
  const enabled = view.root.querySelector('select')!
  enabled.value = 'false'
  enabled.dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  expect(updated).toHaveBeenLastCalledWith({ q: '同步', enabled: 'false', collectionId: collection.id, page: 1, pageSize: 20 })
  click(view.root, '清除筛选')
  await nextTick()
  expect(updated).toHaveBeenLastCalledWith({ q: '', enabled: '', collectionId: '', page: 1, pageSize: 20 })
})

it('retains a collection edit draft when the page refresh reads newer metadata', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ items: [collection], page: 1, page_size: 20, total: 1 }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(CollectionsView, {})
  await vi.waitFor(() => expect(view.root.querySelector('.collection-list a')).not.toBeNull())
  view.root.querySelector<HTMLButtonElement>(`[aria-label="编辑合集 ${collection.name}"]`)!.click()
  await nextTick()
  input(document.body, '.collection-editor-modal input', '保留草稿')
  view.root.querySelector<HTMLButtonElement>('[aria-label="刷新合集"]')!.click()
  await vi.waitFor(() => expect(view.root.querySelector('.collection-list a')).not.toBeNull())
  expect(document.body.querySelector<HTMLInputElement>('.collection-editor-modal input')?.value).toBe('保留草稿')
})

it('keeps an edit draft on transaction conflict and requires an explicit version reread', async () => {
  const change: CollectionChange = { action: 'update', collection, input: { name: '本地草稿', remark: collection.remark } }
  const reload = vi.fn()
  const fetcher = vi.fn().mockResolvedValueOnce(ok(collectionPreview(change))).mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'stale_revision', message: 'Conflict' } }, { status: 409 }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(CollectionEditor, { mode: 'update', collection, onReload: reload })
  input(document.body, '.collection-editor-modal input', change.input.name)
  await vi.waitFor(() => expect(document.querySelector('[role="dialog"] form')).not.toBeNull())
  submit(document)
  await vi.waitFor(() => expect(document.body.textContent).toContain('合集变更预览'))
  click(document.body, '编辑合集确认')
  await nextTick()
  click(document, '确认编辑合集')
  await vi.waitFor(() => expect(document.body.textContent).toContain('合集已在别处更新，你的修改已保留'))
  expect(document.body.querySelector<HTMLInputElement>('.collection-editor-modal input')?.value).toBe(change.input.name)
  expect(listReferences(instance, 'admin')[0]?.status).toBe('rejected')
  click(document.body, '载入最新内容')
  expect(reload).toHaveBeenCalledTimes(1)
  view.props.collection = { ...collection, revision: 4 }
  await nextTick()
  expect(document.body.querySelector<HTMLInputElement>('.collection-editor-modal input')?.value).toBe(change.input.name)
  expect(view.root.textContent).not.toContain('合集已在别处更新，你的修改已保留')
})

it('disables a collection confirmation that expires while the dialog is open', async () => {
  vi.useFakeTimers()
  const base = new Date('2026-12-12T00:00:00Z').getTime()
  vi.setSystemTime(base)
  const change: CollectionChange = { action: 'delete', collection, input: { name: collection.name, remark: collection.remark } }
  const fetcher = vi.fn().mockResolvedValue(ok({ ...collectionPreview(change), expires_at: new Date(base + 2000).toISOString() }))
  vi.stubGlobal('fetch', fetcher)
  await mount(CollectionEditor, { mode: 'delete', collection })
  submit(document.body)
  await vi.waitFor(() => expect(document.body.textContent).toContain('合集变更预览'))
  click(document.body, '删除合集确认')
  await nextTick()
  await vi.advanceTimersByTimeAsync(2100)
  const confirm = Array.from(document.querySelectorAll<HTMLButtonElement>('[role="alertdialog"] button')).find(button => button.textContent?.trim() === '确认删除合集')!
  expect(confirm.disabled).toBe(true)
  confirm.click()
  expect(fetcher).toHaveBeenCalledTimes(1)
  click(document, '返回')
  await nextTick()
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
})
