import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../web/src/api'
import { listEnvironment, writeEnvironment } from '../../../web/src/environment'
import { createPanelRouter, safeReturnPath } from '../../../web/src/router'
import { listReferences } from '../../../web/src/references'
import { useSessionStore } from '../../../web/src/session'
import EnvironmentView from '../../../web/src/views/EnvironmentView.vue'
import { operationFixture, timestamp } from '../fixtures/operation-fixture'

afterEach(() => { localStorage.clear(); vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession() })
const key = 'K'.repeat(200)
const variable = { key, value_set: true as const, revision: 1, updated_at: timestamp, group_id: null }
const ok = (data: unknown, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) })

async function mount(waitFor = '暂无全局环境变量') {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true; session.instanceId = 'environment-instance'
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div'); document.body.append(root)
  const app = createApp(EnvironmentView).use(pinia).use(router); app.mount(root)
  const button = (text: string) => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(item => item.textContent?.includes(text))!
  const input = (id: string, value: string) => { const item = (root.querySelector(id) || document.body.querySelector(id)) as HTMLInputElement | HTMLTextAreaElement; item.value = value; item.dispatchEvent(new Event('input', { bubbles: true })) }
  const submit = () => (root.querySelector('form') || document.body.querySelector('form'))!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await vi.waitFor(() => expect(root.textContent).toContain(waitFor))
  return { root, session, button, input, submit, close: () => { app.unmount(); root.remove(); session.clear() } }
}

it('rejects secret-bearing lists and receipts bound to another key or revision', async () => {
  expect(safeReturnPath('/environment')).toBe('/environment')
  expect(safeReturnPath('/environment?value=discard')).toBe('/environment')
  const reference = { request_id: '1'.repeat(32), idempotency_key: '2'.repeat(32) }
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ items: [{ ...variable, value: 'leaked' }] }))
    .mockResolvedValueOnce(ok(operationFixture({ request_id: reference.request_id, kind: 'environment.create', resource_type: 'environment', resource_id: key, result: { variable } }), reference.request_id))
    .mockResolvedValueOnce(ok(operationFixture({ request_id: reference.request_id, kind: 'environment.update', resource_type: 'environment', resource_id: key, result: { variable } }), reference.request_id)))
  await expect(listEnvironment()).rejects.toMatchObject({ kind: 'read_error' })
  await expect(writeEnvironment('create', key, 0, '', reference)).resolves.toMatchObject({ resource_id: key })
  await expect(writeEnvironment('update', key, 1, '', reference)).rejects.toMatchObject({ kind: 'unknown' })
})

it('stores only the original request, clears submitted secrets, and blocks an unknown write across remounts', async () => {
  let saved = false
  let writes = 0
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (options.method === 'PUT') {
      writes++
      const id = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences('environment-instance', 'admin').find(ref => ref.request_id === id)?.target).toBe(`environment.${saved ? 'update' : 'create'}`)
      expect(JSON.parse(options.body as string)).toEqual({ revision: saved ? 1 : 0, value: saved ? 'replace-secret' : 'create-secret' })
      if (saved) throw new Error('lost response')
      saved = true
      return ok(operationFixture({ request_id: id, kind: 'environment.create', resource_type: 'environment', resource_id: key, result: { variable } }), id)
    }
    if (url === '/api/v1/environment-groups') return ok({ items: [] })
    if (url === '/api/v1/environment') return ok({ items: saved ? [variable] : [] })
    return null
  }))
  const panel = await mount()
  try {
    panel.button('新建变量').click(); await nextTick()
    panel.input('#environment-key', key); panel.input('#environment-value', 'create-secret'); panel.submit(); panel.submit()
    await vi.waitFor(() => expect(panel.root.textContent).toContain('变量已保存'))
    expect(writes).toBe(1)
    expect(JSON.stringify({ ...localStorage })).not.toContain('create-secret')
    panel.root.querySelector<HTMLButtonElement>(`[aria-label="替换 ${key} 的值"]`)!.click(); await nextTick()
    expect(document.querySelector<HTMLTextAreaElement>('#environment-value')?.value ?? '').toBe('')
    panel.input('#environment-value', 'replace-secret'); panel.submit()
    await vi.waitFor(() => expect(panel.root.textContent).toContain('请先查看操作记录，不要重复提交'))
    expect(document.querySelector<HTMLTextAreaElement>('#environment-value')?.value ?? '').toBe('')
    expect(JSON.stringify({ ...localStorage })).not.toContain('replace-secret')
    expect(panel.button('新建变量').disabled).toBe(true)
    panel.session.instanceId = 'another-instance'; await nextTick()
    await vi.waitFor(() => expect(panel.button('新建变量').disabled).toBe(false))
    panel.session.instanceId = 'environment-instance'; await nextTick()
    await vi.waitFor(() => expect(panel.button('新建变量').disabled).toBe(true))
    expect(writes).toBe(2)
  } finally { panel.close() }
})

it('does not send a write when the original request cannot be stored', async () => {
  let writes = 0
  vi.stubGlobal('fetch', vi.fn(async (_url: string, options: RequestInit) => { if (options.method === 'PUT') writes++; return ok({ items: [] }) }))
  const panel = await mount()
  try {
    panel.button('新建变量').click(); await nextTick()
    panel.input('#environment-key', 'KEY'); panel.input('#environment-value', 'draft-secret')
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('storage unavailable') })
    panel.submit(); await nextTick()
    expect(panel.root.textContent).toContain('无法保存操作记录')
    expect(writes).toBe(0)
    panel.session.instanceId = 'replacement'; await nextTick()
    expect(document.querySelector('#environment-value')).toBeNull()
  } finally { panel.close() }
})

it('manages groups, imports dotenv text and exports without plaintext receipts', async () => {
  expect(safeReturnPath('/environment?group_id=1')).toBe('/environment')
  const groupId = 'envgrp_' + 'a'.repeat(32)
  const group = { id: groupId, name: 'core', prefix: 'APP_', remark: '', revision: 1, created_at: timestamp, updated_at: timestamp }
  const refs = { request_id: '3'.repeat(32), idempotency_key: '4'.repeat(32) }
  const calls: { url: string; body?: unknown }[] = []
  vi.stubGlobal('fetch', vi.fn(async (requestUrl: string, options: RequestInit) => {
    calls.push({ url: requestUrl, body: options.body ? JSON.parse(options.body as string) : undefined })
    if (requestUrl === '/api/v1/environment-groups' && (!options.method || options.method === 'GET')) return ok({ items: [group] })
    if (requestUrl === '/api/v1/environment' && (!options.method || options.method === 'GET')) return ok({ items: [{ ...variable, group_id: groupId }] })
    if (requestUrl === '/api/v1/environment-groups' && options.method === 'POST') {
      return ok(operationFixture({ request_id: refs.request_id, kind: 'environment.group.create', resource_type: 'environment_group', resource_id: groupId, result: { group } }), refs.request_id)
    }
    if (requestUrl === '/api/v1/environment-import') {
      return ok(operationFixture({ request_id: refs.request_id, kind: 'environment.import', resource_type: 'environment', resource_id: 'import', result: { items: [{ key: 'APP_SECRET', state: 'created', revision: 1 }], created: 1, updated: 0, skipped: 0 } }), refs.request_id)
    }
    if (requestUrl === '/api/v1/environment-export' && options.method === 'POST') {
      return ok(operationFixture({ request_id: refs.request_id, kind: 'environment.export', resource_type: 'environment', resource_id: 'export', result: { keys: ['APP_SECRET'], count: 1, include_values: true, group_id: groupId } }), refs.request_id)
    }
    return null
  }))
  const { listEnvironmentGroups, writeEnvironmentGroup, importEnvironment, recordEnvironmentExport, environmentExportUrl } = await import('../../../web/src/environment')
  await expect(listEnvironment()).resolves.toMatchObject({ items: [{ group_id: groupId }] })
  await expect(listEnvironmentGroups()).resolves.toMatchObject({ items: [group] })
  await expect(writeEnvironmentGroup('create', '', 0, { name: 'core', prefix: 'APP_', remark: '' }, refs)).resolves.toMatchObject({ kind: 'environment.group.create' })
  await expect(importEnvironment({ text: 'APP_SECRET=hidden', conflict: 'skip', group_id: groupId }, refs)).resolves.toMatchObject({ created: 1 })
  await expect(recordEnvironmentExport({ group_id: groupId, include_values: true }, refs)).resolves.toMatchObject({ count: 1 })
  expect(environmentExportUrl({ group_id: groupId, include_values: false })).toBe('environment-export?group_id=' + groupId + '&include_values=false')
  expect(JSON.stringify(calls.filter(item => item.url === '/api/v1/environment-export'))).not.toContain('hidden')
  expect(calls.some(item => item.url === '/api/v1/environment-import' && (item.body as { group_id?: string }).group_id === groupId)).toBe(true)
})

it('sends the selected group when saving an existing variable', async () => {
  const groupId = 'envgrp_' + 'b'.repeat(32)
  const group = { id: groupId, name: 'core', prefix: '', remark: '', revision: 1, created_at: timestamp, updated_at: timestamp }
  let putBody: unknown = null
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/environment-groups') return ok({ items: [group] })
    if (url === '/api/v1/environment' && (!options.method || options.method === 'GET')) return ok({ items: [{ ...variable, group_id: null }] })
    if (url === `/api/v1/environment/${key}` && options.method === 'PUT') {
      putBody = JSON.parse(options.body as string)
      const id = (options.headers as Headers).get('X-Request-ID')!
      return ok(operationFixture({ request_id: id, kind: 'environment.update', resource_type: 'environment', resource_id: key, result: { variable: { ...variable, revision: 2, group_id: groupId } } }), id)
    }
    return null
  }))
  const panel = await mount('全部分组')
  try {
    panel.root.querySelector<HTMLButtonElement>(`[aria-label="替换 ${key} 的值"]`)!.click(); await nextTick()
    const select = document.querySelector<HTMLSelectElement>('#environment-group')!
    select.value = groupId; select.dispatchEvent(new Event('change', { bubbles: true }))
    panel.input('#environment-value', 'next-secret'); panel.submit()
    await vi.waitFor(() => expect(panel.root.textContent).toContain('变量已保存'))
    expect(putBody).toEqual({ revision: 1, value: 'next-secret', group_id: groupId })
  } finally { panel.close() }
})

it('imports dotenv text from the UI without caching the secret value', async () => {
  let importBody: unknown = null
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/environment-groups') return ok({ items: [] })
    if (url === '/api/v1/environment' && (!options.method || options.method === 'GET')) return ok({ items: [] })
    if (url === '/api/v1/environment-import' && options.method === 'POST') {
      importBody = JSON.parse(options.body as string)
      const id = (options.headers as Headers).get('X-Request-ID')!
      return ok(operationFixture({ request_id: id, kind: 'environment.import', resource_type: 'environment', resource_id: 'import', result: { items: [{ key: 'IMPORTED_KEY', state: 'created', revision: 1 }], created: 1, updated: 0, skipped: 0 } }), id)
    }
    return null
  }))
  const panel = await mount()
  try {
    panel.button('批量导入').click(); await nextTick()
    const textarea = document.querySelector<HTMLTextAreaElement>('#import-text')!
    textarea.value = 'IMPORTED_KEY=secret-in-text'; textarea.dispatchEvent(new Event('input', { bubbles: true }))
    const select = document.querySelector<HTMLSelectElement>('#import-conflict')!
    select.value = 'overwrite'; select.dispatchEvent(new Event('change', { bubbles: true }))
    document.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(panel.root.textContent).toContain('导入完成：新增 1，更新 0，跳过 0'))
    expect(importBody).toEqual({ text: 'IMPORTED_KEY=secret-in-text', conflict: 'overwrite' })
    expect(JSON.stringify({ ...localStorage })).not.toContain('secret-in-text')
  } finally { panel.close() }
})
