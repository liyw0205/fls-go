import { webcrypto } from 'node:crypto'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import FileEditor from '../../../web/src/components/FileEditor.vue'
import ScriptsView from '../../../web/src/views/ScriptsView.vue'
import { api } from '../../../web/src/api'
import { listReferences, saveReference } from '../../../web/src/references'
import { useSessionStore } from '../../../web/src/session'
import { fileContentSHA256 } from '../../../web/src/scripts'
import { createOperation, createPreviewFixture, fileFixture, fileOperation, fileTaskId, previewFixture, treeFixture } from '../fixtures/file-fixture'
import { operationFixture, operationId, requestId } from '../fixtures/operation-fixture'

const apps: App[] = []
const button = (label: string, root: ParentNode = document) => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(item => item.textContent?.trim() === label)!
const ok = (data: unknown) => Response.json({ ok: true, data })
const original = { request_id: requestId, idempotency_key: '7'.repeat(32), target: 'scripts.update', status: 'unknown' as const }
async function mount(props: { path?: string; taskId?: string; createDirectory?: string } = { path: fileFixture().path }, scripts = false) {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.instanceId = 'files-instance'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  api.csrf = session.session.csrf_token
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/scripts', component: ScriptsView }, { path: '/operations', name: 'operations', component: { template: '<div />' } },
    { path: '/tasks/:id/edit', name: 'task-edit', component: { template: '<div />' } }] })
  await router.push('/scripts?path=example')
  const root = document.createElement('div')
  document.body.append(root)
  const app = scripts ? createApp(ScriptsView) : createApp(FileEditor, props)
  app.use(pinia).use(router).mount(root)
  apps.push(app)
  return { root, session, router, app }
}
function edit(root: ParentNode, content = 'new\n') {
  const textarea = root.querySelector('textarea')!
  textarea.value = content
  textarea.dispatchEvent(new Event('input', { bubbles: true }))
}
async function prepare(root: ParentNode) {
  edit(root)
  await nextTick()
  button('预览文件变更', root).click()
  await vi.waitFor(() => expect(button('确认文件变更', root)?.disabled).toBe(false))
  button('确认文件变更', root).click()
  await nextTick()
}
function fetcherForWrite(state: 'succeeded' | 'failed' | 'unknown', cleanup = false) {
  return vi.fn().mockImplementation(async (path: string, options: RequestInit) => {
    if (options.method === 'PUT') {
      const id = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences('files-instance', 'admin').some(ref => ref.request_id === id && ref.status === 'unknown')).toBe(true)
      return Response.json({ ok: state !== 'unknown', data: fileOperation(state, { request_id: id }), request_id: id,
        ...(state === 'unknown' ? { error: { code: 'file_update_unknown', message: 'private' } } : { cleanup_pending: cleanup }) }, { status: state === 'unknown' ? 202 : 200 })
    }
    if (path.endsWith('/preview')) return ok(await previewFixture({ file: fileFixture(), content: 'new\n' }))
    return ok(fileFixture())
  })
}
beforeEach(() => { localStorage.clear(); vi.stubGlobal('crypto', webcrypto); api.csrf = null })
afterEach(() => { apps.splice(0).forEach(app => app.unmount()); document.body.replaceChildren(); vi.useRealTimers(); vi.restoreAllMocks(); vi.unstubAllGlobals() })

it('creates in the current directory, recovers a lost response across remount without resending, then opens a confirmed empty file', async () => {
  let originalId = ''
  let posts = 0
  const fetcher = vi.fn().mockImplementation(async (path: string, options: RequestInit) => {
    if (path.endsWith('/preview')) {
      const input = JSON.parse(options.body as string)
      expect(input.kind).toBe('scripts.create')
      expect(input.options.path).toBe(posts ? 'example/empty.py' : 'example/new.py')
      expect(input.options.size).toBe(posts ? 0 : 4)
      return ok(await createPreviewFixture({ path: input.options.path, content: posts ? '' : 'new\n' }))
    }
    if (path === '/api/v1/scripts/file' && options.method === 'POST') {
      posts++
      const id = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences('files-instance', 'admin').some(item => item.request_id === id && item.status === 'unknown')).toBe(true)
      if (posts === 1) { originalId = id; throw new Error('lost response') }
      expect(JSON.parse(options.body as string).content).toBe('')
      return Response.json({ ok: true, request_id: id, cleanup_pending: false, data: createOperation('succeeded', { request_id: id,
        result: { path: 'example/empty.py', kind: 'file', outcome: 'applied', version: '5'.repeat(64) } }) })
    }
    if (path.endsWith('/reconcile')) {
      const id = (options.headers as Headers).get('X-Request-ID')!
      return Response.json({ ok: true, request_id: id, cleanup_pending: false, data: operationFixture({ id: `op_${'6'.repeat(32)}`, request_id: id,
        kind: 'operations.reconcile', resource_type: 'operation', resource_id: operationId,
        result: { operation: createOperation('succeeded', { request_id: originalId }), cleanup_pending: false } }) })
    }
    if (path.includes('/operations/')) return ok(createOperation('unknown', { request_id: originalId }))
    return ok(path.includes('/tree') ? treeFixture() : fileFixture({ path: 'example/empty.py', name: 'empty.py', size: 0, content: '' }))
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount({}, true)
  await vi.waitFor(() => expect(view.root.querySelector('.script-list')).not.toBeNull())
  button('新建').click()
  await nextTick()
  await vi.waitFor(() => expect(document.querySelector('[aria-label="新建文本文件"]')).not.toBeNull())
  document.querySelector<HTMLButtonElement>('[aria-label="新建文本文件"]')!.click()
  await nextTick()
  const name = document.querySelector<HTMLInputElement>('#new-file-name')!
  name.value = 'new.py'; name.dispatchEvent(new Event('input', { bubbles: true }))
  edit(document)
  await nextTick()
  button('预览文件创建').click()
  await vi.waitFor(() => expect(button('确认文件创建')?.disabled).toBe(false))
  button('确认文件创建').click()
  await nextTick()
  const confirm = button('确认创建文件')
  expect(document.querySelector('[role="alertdialog"]')?.textContent).toContain('example/new.py')
  confirm.click(); confirm.click()
  await vi.waitFor(() => expect(document.body.textContent).toContain('请先查看操作记录，不要重复提交'))
  expect(posts).toBe(1)
  expect(document.querySelector<HTMLTextAreaElement>('textarea')?.disabled).toBe(true)
  expect(localStorage.getItem('fls-go.references.v1:files-instance:admin')).not.toContain('new.py')
  expect(localStorage.getItem('fls-go.references.v1:files-instance:admin')).not.toContain('new\\n')
  view.app.unmount(); apps.splice(apps.indexOf(view.app), 1)
  const restored = await mount({}, true)
  await vi.waitFor(() => expect(restored.root.querySelector('.script-list')).not.toBeNull())
  button('新建').click()
  await nextTick()
  await vi.waitFor(() => expect(document.querySelector<HTMLButtonElement>('[aria-label="新建文本文件"]')?.disabled).toBe(true))
  document.querySelector<HTMLButtonElement>('[title="查看文件操作记录"]')!.click()
  await vi.waitFor(() => expect(button('查看上次操作结果')?.disabled).toBe(false))
  expect(posts).toBe(1)
  button('查看上次操作结果').click()
  await vi.waitFor(() => expect(listReferences('files-instance', 'admin').find(item => item.request_id === originalId)?.status).toBe('succeeded'))
  expect(posts).toBe(1)
  document.querySelector<HTMLButtonElement>('[aria-label="新建文本文件"]')!.click()
  await nextTick()
  const emptyName = document.querySelector<HTMLInputElement>('#new-file-name')!
  emptyName.value = 'empty.py'; emptyName.dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  button('预览文件创建').click()
  await vi.waitFor(() => expect(button('确认文件创建')?.disabled).toBe(false))
  button('确认文件创建').click()
  await nextTick()
  button('确认创建文件').click()
  await vi.waitFor(() => expect(restored.router.currentRoute.value.query.file).toBe('example/empty.py'))
  await vi.waitFor(() => expect(document.querySelector<HTMLTextAreaElement>('textarea')?.value).toBe(''))
  expect(posts).toBe(2)
})

it('creates a directory only after confirmation and recovers a lost response through explicit verification', async () => {
  let originalId = ''
  let posts = 0
  let original: ReturnType<typeof operationFixture>
  const fetcher = vi.fn().mockImplementation(async (path: string, options: RequestInit) => {
    if (path === '/api/v1/operations/preview') {
      expect(JSON.parse(options.body as string)).toEqual({ kind: 'scripts.directory.create', options: { path: 'example/new-folder' } })
      return ok({ kind: 'scripts.directory.create', items: [], effects: { path: 'example/new-folder', kind: 'directory', evidence_checked: false },
        intent_hash: '2'.repeat(64), confirmation_token: `${'3'.repeat(32)}.${'4'.repeat(64)}`, expires_at: new Date(Date.now() + 120000).toISOString() })
    }
    if (path === '/api/v1/scripts/directory' && options.method === 'POST') {
      posts++
      originalId = (options.headers as Headers).get('X-Request-ID')!
      original = operationFixture({ ...original, request_id: originalId })
      expect(listReferences('files-instance', 'admin').some(ref => ref.request_id === originalId && ref.status === 'unknown')).toBe(true)
      expect(JSON.parse(options.body as string)).toMatchObject({ path: 'example/new-folder', confirmation_token: expect.any(String) })
      throw new Error('lost response')
    }
    if (path === `/api/v1/operations/by-request/${originalId}`) return ok(original)
    if (path === `/api/v1/operations/${original.id}/reconcile`) {
      const auditId = (options.headers as Headers).get('X-Request-ID')!
      const applied = operationFixture({ ...original, state: 'succeeded', result: { path: 'example/new-folder', kind: 'directory', outcome: 'applied' } })
      const audit = operationFixture({ id: `op_${'6'.repeat(32)}`, request_id: auditId, kind: 'operations.reconcile', resource_type: 'operation', resource_id: original.id,
        result: { operation: applied, cleanup_pending: false } })
      return Response.json({ ok: true, request_id: auditId, cleanup_pending: false, data: audit })
    }
    if (path.startsWith('/api/v1/scripts/tree')) return ok(treeFixture())
    throw new Error(`Unexpected request ${path}`)
  })
  original = operationFixture({ kind: 'scripts.directory.create', resource_type: 'directory', resource_id: null, state: 'unknown', result: {} })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount({}, true)
  await vi.waitFor(() => expect(view.root.querySelector('.script-list')).not.toBeNull())
  button('新建').click()
  await nextTick()
  button('新建文件夹', document).click()
  await nextTick()
  await vi.waitFor(() => expect(document.querySelector('[aria-label="新建目录"]')).not.toBeNull())
  document.querySelector<HTMLButtonElement>('[aria-label="新建目录"]')!.click()
  await nextTick()
  const name = document.querySelector<HTMLInputElement>('#new-directory-name')!
  name.value = 'new-folder'; name.dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  button('预览目录创建').click()
  await vi.waitFor(() => expect(button('确认目录创建')?.disabled).toBe(false))
  button('确认目录创建').click()
  await nextTick()
  expect(document.querySelector('[role="alertdialog"]')?.textContent).toContain('example/new-folder')
  button('确认创建目录').click()
  await vi.waitFor(() => expect(document.querySelector('.dialog-card')?.textContent).toContain('无法确认目录是否创建成功'))
  expect(posts).toBe(1)
  expect(localStorage.getItem('fls-go.references.v1:files-instance:admin')).not.toContain('new-folder')
  view.app.unmount(); apps.splice(apps.indexOf(view.app), 1)

  const restored = await mount({}, true)
  await vi.waitFor(() => expect(restored.root.querySelector('.script-list')).not.toBeNull())
  button('新建').click()
  await nextTick()
  button('新建文件夹', document).click()
  await nextTick()
  await vi.waitFor(() => expect(document.querySelector('[title="查看目录创建结果"]')).not.toBeNull())
  document.querySelector<HTMLButtonElement>('[title="查看目录创建结果"]')!.click()
  await vi.waitFor(() => expect(button('查看上次操作结果')?.disabled).toBe(false))
  button('查看上次操作结果').click()
  await vi.waitFor(() => expect(listReferences('files-instance', 'admin').find(ref => ref.request_id === originalId)?.status).toBe('succeeded'))
  expect(posts).toBe(1)
})

it('recovers a successful rename, then explicitly previews and updates only the selected task config path', async () => {
  let renameRequestID = ''
  let renamePosts = 0
  let referencePosts = 0
  const referencesVersion = 'c'.repeat(64)
  const impacts = { items: [{ task_id: fileTaskId, task_name: 'Config task', revision: 1, fields: ['config_path'],
    suggested_config_path: 'renamed/config.json', manual: false, matched: false, active: false }], active_runs: [], opaque_tasks: 0,
    scope: 'config_path_and_literal_task_lines', version: referencesVersion }
  const renamed = operationFixture({ kind: 'scripts.change', resource_type: 'file_tree', resource_id: null, state: 'succeeded',
    result: { action: 'rename', path: 'jobs', destination: 'renamed', references_version: referencesVersion, outcome: 'applied', version: 'a'.repeat(64) } })
  const fetcher = vi.fn().mockImplementation(async (path: string, options: RequestInit) => {
    if (path.startsWith('/api/v1/scripts/tree')) return ok(treeFixture())
    if (path.startsWith('/api/v1/scripts/change-preview')) return ok({ action: 'rename', destination: 'renamed', destination_version: 'd'.repeat(64),
      snapshot: { path: 'jobs', kind: 'directory', version: 'a'.repeat(64), files: 1, directories: 1, bytes: 12 }, references: impacts, version: 'e'.repeat(64) })
    if (path === '/api/v1/operations/preview') {
      const input = JSON.parse(options.body as string)
      if (input.kind === 'scripts.change') return ok({ kind: 'scripts.change', items: [], effects: { action: 'rename', path: 'jobs', destination: 'renamed',
        snapshot_version: 'a'.repeat(64), destination_version: 'd'.repeat(64), references_version: referencesVersion, manual_reviewed: false, evidence_checked: false },
        intent_hash: '2'.repeat(64), confirmation_token: `${'3'.repeat(32)}.${'4'.repeat(64)}`, expires_at: new Date(Date.now() + 120000).toISOString() })
      expect(input).toMatchObject({ kind: 'tasks.file-references.update', options: { change_operation_id: renamed.id, source_path: 'jobs', destination_path: 'renamed',
        references_version: referencesVersion, items: [{ task_id: fileTaskId, revision: 1, current_path: 'jobs/config.json', config_path: 'renamed/config.json' }] } })
      return ok({ kind: 'tasks.file-references.update', items: [{ id: fileTaskId, name: 'Config task', revision: 1, can_apply: true }],
        effects: { source_path: 'jobs', destination_path: 'renamed', updated: 1, commands_rewritten: false }, intent_hash: '4'.repeat(64),
        confirmation_token: `${'5'.repeat(32)}.${'6'.repeat(64)}`, expires_at: new Date(Date.now() + 120000).toISOString() })
    }
    if (path === '/api/v1/scripts/change' && options.method === 'POST') {
      renamePosts++
      renameRequestID = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences('files-instance', 'admin').some(ref => ref.request_id === renameRequestID && ref.status === 'unknown')).toBe(true)
      throw new Error('lost rename response')
    }
    if (path === `/api/v1/operations/by-request/${renameRequestID}`) return ok({ ...renamed, request_id: renameRequestID })
    if (path === '/api/v1/tasks/file-references/preview?source_path=jobs&destination_path=renamed') return ok(impacts)
    if (path === '/api/v1/tasks/file-references' && options.method === 'POST') {
      referencePosts++
      const requestID = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences('files-instance', 'admin').some(ref => ref.request_id === requestID && ref.status === 'unknown')).toBe(true)
      expect(JSON.parse(options.body as string)).toMatchObject({ change_operation_id: renamed.id, references_version: referencesVersion,
        items: [{ task_id: fileTaskId, current_path: 'jobs/config.json', config_path: 'renamed/config.json' }], confirmation_token: expect.any(String) })
      return Response.json({ ok: true, request_id: requestID, data: operationFixture({ request_id: requestID, kind: 'tasks.file-references.update',
        resource_type: 'task_set', resource_id: null, state: 'succeeded', result: { source_path: 'jobs', destination_path: 'renamed', updated: 1, change_operation_id: renamed.id } }) })
    }
    throw new Error(`Unexpected request ${path}`)
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount({}, true)
  await vi.waitFor(() => expect(view.root.querySelector('.script-list')).not.toBeNull())
  view.root.querySelector<HTMLButtonElement>('[aria-label^="更多脚本操作 "]')!.click()
    await nextTick()
    Array.from(document.querySelectorAll<HTMLButtonElement>('.row-menu-popover button')).find(b => b.textContent?.trim() === '重命名')!.click()
  await nextTick()
  await vi.waitFor(() => expect(document.querySelector('[aria-label="脚本重命名与删除"]')).not.toBeNull())
  const changeEditor = document.querySelector('[aria-label="脚本重命名与删除"]')!
  const inputs = changeEditor.querySelectorAll<HTMLInputElement>('.change-form input')
  inputs[0]!.value = 'jobs'; inputs[0]!.dispatchEvent(new Event('input', { bubbles: true }))
  inputs[1]!.value = 'renamed'; inputs[1]!.dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  button('预览变更', changeEditor).click()
  await vi.waitFor(() => expect(button('确认变更', changeEditor)?.disabled).toBe(false))
  button('确认变更', changeEditor).click()
  await vi.waitFor(() => expect(document.querySelector('[role="alertdialog"]')).not.toBeNull())
  button('执行变更').click()
  await vi.waitFor(() => expect(changeEditor.textContent).toContain('上次变更结果尚未确认'))
  expect(renamePosts).toBe(1)
  changeEditor.querySelector<HTMLButtonElement>('[aria-label^="查看变更操作"]')!.click()
  await vi.waitFor(() => expect(changeEditor.querySelector('[aria-label="任务配置路径变更"]')).not.toBeNull())
  expect(renamePosts).toBe(1)
  const referencePanel = changeEditor.querySelector('[aria-label="任务配置路径变更"]')!
  referencePanel.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click()
  await nextTick()
  button('预览配置变更', referencePanel).click()
  await vi.waitFor(() => expect(button('确认配置变更', referencePanel)?.disabled).toBe(false))
  button('确认配置变更', referencePanel).click()
  await vi.waitFor(() => expect(referencePosts).toBe(1))
  await vi.waitFor(() => expect(referencePanel.textContent).toContain('配置路径变更：已成功'))
  expect(localStorage.getItem('fls-go.references.v1:files-instance:admin')).not.toContain('renamed/config.json')
  expect(renamePosts).toBe(1)
})

it('reads editable text and precise version download without submitting a write', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok(fileFixture()))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')?.value).toBe('{}\n'))
  expect(view.root.querySelector('a[download]')?.getAttribute('href')).toContain(fileFixture().version)
  expect(view.root.textContent).toContain('1 项任务')
  expect(fetcher).toHaveBeenCalledOnce()
  expect(button('预览文件变更').disabled).toBe(true)
})
it('shows binary or oversized content as read-only without a textarea', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(fileFixture({ editable: false, content: null, size: 3000000 }))))
  const view = await mount()
  await vi.waitFor(() => expect(view.root.textContent).toContain('只读文件'))
  expect(view.root.querySelector('textarea')).toBeNull()
  expect(button('预览文件变更')).toBeUndefined()
})
it.each(['succeeded', 'failed', 'unknown'] as const)('requires confirmation and preserves %s without reissuing', async state => {
  const fetcher = fetcherForWrite(state)
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  expect(fetcher.mock.calls.some(call => call[1].method === 'PUT')).toBe(false)
  expect(document.querySelector('[role="alertdialog"]')?.textContent).not.toContain(await fileContentSHA256('new\n'))
  button('确认保存文件').click()
  await vi.waitFor(() => expect(view.root.querySelector('[data-state]')?.getAttribute('data-state')).toBe(state))
  expect(fetcher.mock.calls.filter(call => call[1].method === 'PUT')).toHaveLength(1)
  const refs = listReferences('files-instance', 'admin')
  expect(refs).toHaveLength(1)
  expect(refs[0]!.status).toBe(state)
  expect(localStorage.getItem('fls-go.references.v1:files-instance:admin')).not.toContain('new')
  expect(view.root.querySelector('textarea')?.disabled).toBe(true)
  expect(view.root.textContent).not.toContain('private')
})
it('retains cleanup-pending success as a locked original reference through remount', async () => {
  const fetcher = fetcherForWrite('succeeded', true)
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  button('确认保存文件').click()
  await vi.waitFor(() => expect(view.root.textContent).toContain('清理尚未完成'))
  expect(listReferences('files-instance', 'admin')[0]!.status).toBe('unknown')
  view.app.unmount()
  apps.splice(apps.indexOf(view.app), 1)
  const reloaded = await mount()
  await vi.waitFor(() => expect(reloaded.root.querySelector('textarea')?.disabled).toBe(true))
  expect(reloaded.root.textContent).toContain('上次文件操作结果尚未确认')
})
it('retains a lost response and queries the original before specified verify, never another write', async () => {
  saveReference('files-instance', 'admin', original)
  const fetcher = vi.fn().mockImplementation(async (path: string, options: RequestInit) => {
    if (options.method === 'POST') {
      const id = (options.headers as Headers).get('X-Request-ID')!
      expect(path).toBe(`/api/v1/operations/${operationId}/reconcile`)
      expect(JSON.parse(options.body as string)).toEqual({ expected_version: 'e'.repeat(64), action: 'verify' })
      expect(listReferences('files-instance', 'admin')).toHaveLength(2)
      return Response.json({ ok: true, request_id: id, cleanup_pending: false, data: operationFixture({ id: `op_${'6'.repeat(32)}`, request_id: id,
        kind: 'operations.reconcile', resource_type: 'operation', resource_id: operationId, result: { operation: fileOperation(), cleanup_pending: false } }) })
    }
    return ok(path.includes('/operations/') ? fileOperation() : fileFixture())
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')?.disabled).toBe(true))
  view.root.querySelector<HTMLButtonElement>('[title="查看文件操作记录"]')!.click()
  await vi.waitFor(() => expect(button('查看上次操作结果')?.disabled).toBe(false))
  expect(listReferences('files-instance', 'admin')[0]!.status).toBe('unknown')
  button('查看上次操作结果').click()
  await vi.waitFor(() => expect(listReferences('files-instance', 'admin')[0]!.status).toBe('succeeded'))
  expect(fetcher.mock.calls.filter(call => call[1].method === 'PUT')).toHaveLength(0)
  expect(fetcher.mock.calls.filter(call => call[1].method === 'POST')).toHaveLength(1)
  expect(view.root.querySelector('textarea')?.disabled).toBe(true)
  view.root.querySelector<HTMLButtonElement>('[aria-label="重新加载文件"]')!.click()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')?.disabled).toBe(false))
})
it('does not unlock the original when a verified audit is failed or cleanup remains pending', async () => {
  saveReference('files-instance', 'admin', original)
  saveReference('files-instance', 'admin', { request_id: '6'.repeat(32), idempotency_key: '5'.repeat(32), target: 'scripts.verify', status: 'unknown' })
  const audit = operationFixture({ id: `op_${'6'.repeat(32)}`, request_id: '6'.repeat(32), kind: 'operations.reconcile', resource_type: 'operation', resource_id: operationId,
    result: { operation: fileOperation(), cleanup_pending: true } })
  vi.stubGlobal('fetch', vi.fn().mockImplementation(async (path: string) => ok(path.includes('/operations/') ? audit : fileFixture())))
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  view.root.querySelector<HTMLButtonElement>('[aria-label="查看文件操作记录 66666666666666666666666666666666"]')!.click()
  await vi.waitFor(() => expect(view.root.textContent).toContain('清理尚未完成'))
  expect(listReferences('files-instance', 'admin').find(ref => ref.request_id === requestId)!.status).toBe('unknown')
  expect(view.root.querySelector('textarea')?.disabled).toBe(true)
  expect(button('查看上次操作结果').disabled).toBe(false)
})
it('blocks dispatch when saving a reference fails', async () => {
  const fetcher = fetcherForWrite('succeeded')
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('private') })
  button('确认保存文件').click()
  await vi.waitFor(() => expect(view.root.textContent).toContain('无法保存操作记录'))
  expect(fetcher.mock.calls.filter(call => call[1].method === 'PUT')).toHaveLength(0)
})

it('ignores repeated confirmation clicks after the first saved request', async () => {
  const fetcher = fetcherForWrite('succeeded')
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  const confirm = button('确认保存文件')
  confirm.click()
  confirm.click()
  await vi.waitFor(() => expect(view.root.querySelector('[data-state]')).not.toBeNull())
  expect(fetcher.mock.calls.filter(call => call[1].method === 'PUT')).toHaveLength(1)
  expect(listReferences('files-instance', 'admin')).toHaveLength(1)
})

it('locks a lost write response and leaves the memory draft intact', async () => {
  const fetcher = fetcherForWrite('succeeded')
  const behavior = fetcher.getMockImplementation()!
  fetcher.mockImplementation(async (path: string, options: RequestInit) => {
    if (options.method === 'PUT') throw new Error('private lost response')
    return behavior(path, options)
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  button('确认保存文件').click()
  await vi.waitFor(() => expect(document.body.textContent).toContain('请先查看操作记录，不要重复提交'))
  expect(view.root.querySelector('textarea')?.value).toBe('new\n')
  expect(view.root.querySelector('textarea')?.disabled).toBe(true)
  expect(listReferences('files-instance', 'admin')[0]!.status).toBe('unknown')
  expect(fetcher.mock.calls.filter(call => call[1].method === 'PUT')).toHaveLength(1)
})

it('expires confirmation without dispatch or losing the draft', async () => {
  vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
  const fetcher = fetcherForWrite('succeeded')
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  vi.advanceTimersByTime(121000)
  await nextTick()
  expect(button('确认保存文件').disabled).toBe(true)
  expect(view.root.querySelector('textarea')?.value).toBe('new\n')
  expect(localStorage.length).toBe(0)
  expect(fetcher.mock.calls.filter(call => call[1].method === 'PUT')).toHaveLength(0)
})

it('preserves original unknown after a failed verification audit', async () => {
  saveReference('files-instance', 'admin', original)
  const fetcher = vi.fn().mockImplementation(async (path: string, options: RequestInit) => {
    if (options.method === 'POST') {
      const id = (options.headers as Headers).get('X-Request-ID')!
      return Response.json({ ok: true, request_id: id, cleanup_pending: false, data: operationFixture({ id: `op_${'6'.repeat(32)}`, request_id: id, state: 'failed', code: 'file_update_unknown',
        kind: 'operations.reconcile', resource_type: 'operation', resource_id: operationId, result: { operation: fileOperation('unknown'), cleanup_pending: false } }) })
    }
    return ok(path.includes('/operations/') ? fileOperation('unknown') : fileFixture())
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  view.root.querySelector<HTMLButtonElement>('[title="查看文件操作记录"]')!.click()
  await vi.waitFor(() => expect(button('查看上次操作结果')?.disabled).toBe(false))
  button('查看上次操作结果').click()
  await vi.waitFor(() => expect(view.root.querySelector('[data-state]')?.getAttribute('data-state')).toBe('failed'))
  expect(listReferences('files-instance', 'admin')[0]!.status).toBe('unknown')
  expect(listReferences('files-instance', 'admin')[1]!.status).toBe('failed')
  expect(view.root.querySelector('textarea')?.disabled).toBe(true)
})

it('marks a structured pre-claim task revision rejection but requires explicit rereading', async () => {
  const fetcher = fetcherForWrite('succeeded')
  const behavior = fetcher.getMockImplementation()!
  fetcher.mockImplementation(async (path: string, options: RequestInit) => options.method === 'PUT'
    ? Response.json({ ok: false, error: { code: 'stale_revision', message: 'private' } }, { status: 409 }) : behavior(path, options))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  button('确认保存文件').click()
  await vi.waitFor(() => expect(listReferences('files-instance', 'admin')[0]!.status).toBe('rejected'))
  expect(view.root.querySelector('textarea')?.value).toBe('new\n')
  expect(view.root.querySelector('textarea')?.disabled).toBe(true)
})
it('invalidates preview on edit and keeps the draft through stale rereads and task rebinding', async () => {
  const first = fileFixture({ task_id: fileTaskId, task_revision: 7 })
  const second = fileFixture({ task_id: fileTaskId, task_revision: 8, path: 'other.json', name: 'other.json' })
  let reads = 0
  const fetcher = vi.fn().mockImplementation(async (path: string) => path.endsWith('/preview') ? ok(await previewFixture({ file: first, content: 'new\n' })) : ++reads === 1 ? ok(first)
    : reads === 2 ? Response.json({ ok: false, error: { code: 'stale_revision', message: 'private' } }, { status: 409 }) : ok(second))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount({ taskId: fileTaskId })
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  button('返回').click()
  edit(view.root, 'draft retained')
  await nextTick()
  expect(button('确认文件变更')).toBeUndefined()
  view.root.querySelector<HTMLButtonElement>('[aria-label="重新加载文件"]')!.click()
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')).not.toBeNull())
  expect(view.root.querySelector('textarea')).toBeNull()
  view.root.querySelector<HTMLButtonElement>('[aria-label="重新加载文件"]')!.click()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')?.value).toBe('draft retained'))
  expect(view.root.textContent).toContain('other.json')
  expect(fetcher.mock.calls.every(call => call[0] === `/api/v1/tasks/${fileTaskId}/config-file` || call[0] === '/api/v1/operations/preview')).toBe(true)
})
it.each(['session', 'instance'] as const)('clears sensitive draft and refuses stale preview after a %s change', async change => {
  let finish!: (value: Response) => void
  const fetcher = vi.fn().mockImplementation((path: string) => path.endsWith('/preview') ? new Promise<Response>(resolve => { finish = resolve }) : Promise.resolve(ok(fileFixture())))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  edit(view.root, 'new\n')
  await nextTick()
  button('预览文件变更').click()
  await vi.waitFor(() => expect(finish).toBeDefined())
  if (change === 'session') view.session.session = null
  else view.session.instanceId = 'other-instance'
  finish(ok(await previewFixture({ file: fileFixture(), content: 'new\n' })))
  await nextTick()
  await vi.waitFor(() => expect(view.root.textContent).not.toContain('文件变更预览'))
  expect(view.root.querySelector('textarea')?.value).not.toBe('new\n')
  expect(localStorage.length).toBe(0)
})

it('does not attach a late write response to the replacement session or rewrite its saved original', async () => {
  let finish!: (value: Response) => void
  let writtenId = ''
  const fetcher = fetcherForWrite('succeeded')
  const behavior = fetcher.getMockImplementation()!
  fetcher.mockImplementation(async (path: string, options: RequestInit) => {
    if (options.method === 'PUT') {
      writtenId = (options.headers as Headers).get('X-Request-ID')!
      return new Promise<Response>(resolve => { finish = resolve })
    }
    return behavior(path, options)
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  await vi.waitFor(() => expect(view.root.querySelector('textarea')).not.toBeNull())
  await prepare(view.root)
  button('确认保存文件').click()
  await vi.waitFor(() => expect(finish).toBeDefined())
  view.session.instanceId = 'replacement-instance'
  finish(Response.json({ ok: true, cleanup_pending: false, request_id: writtenId, data: fileOperation('succeeded', { request_id: writtenId }) }))
  await vi.waitFor(() => expect(view.root.querySelector('textarea')?.value).toBe('{}\n'))
  expect(view.root.querySelector('[data-state]')).toBeNull()
  expect(listReferences('files-instance', 'admin')[0]!.status).toBe('unknown')
  expect(listReferences('replacement-instance', 'admin')).toHaveLength(0)
  expect(fetcher.mock.calls.filter(call => call[1].method === 'PUT')).toHaveLength(1)
})
it('renders real tree pages and rejects invalid paths before requesting them', async () => {
  const fetcher = vi.fn().mockImplementation(async (path: string) => {
    const url = new URL(path, 'http://test')
    const page = Number(url.searchParams.get('page'))
    const items = page === 2 ? [fileFixture()] : Array.from({ length: 20 }, (_, i) => fileFixture({ path: `example/${i}.txt`, name: `${i}.txt` }))
    return ok(treeFixture({ items, page, total: 21 }))
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount({}, true)
  await vi.waitFor(() => expect(view.root.querySelectorAll('.script-list li')).toHaveLength(20))
  view.root.querySelector<HTMLButtonElement>('[aria-label="下一页"]')!.click()
  await vi.waitFor(() => expect(view.root.querySelectorAll('.script-list li')).toHaveLength(1))
  expect(view.root.textContent).toContain('config.json')
  const calls = fetcher.mock.calls.length
  await view.router.replace('/scripts?path=../unsafe')
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')).not.toBeNull())
  expect(fetcher).toHaveBeenCalledTimes(calls)
})
