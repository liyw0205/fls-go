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
const variable = { key, value_set: true as const, revision: 1, updated_at: timestamp }
const ok = (data: unknown, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) })

async function mount() {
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
  await vi.waitFor(() => expect(root.textContent).toContain('暂无全局环境变量'))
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
  vi.stubGlobal('fetch', vi.fn(async (_url: string, options: RequestInit) => {
    if (options.method === 'PUT') {
      writes++
      const id = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences('environment-instance', 'admin').find(ref => ref.request_id === id)?.target).toBe(`environment.${saved ? 'update' : 'create'}`)
      expect(JSON.parse(options.body as string)).toEqual({ revision: saved ? 1 : 0, value: saved ? 'replace-secret' : 'create-secret' })
      if (saved) throw new Error('lost response')
      saved = true
      return ok(operationFixture({ request_id: id, kind: 'environment.create', resource_type: 'environment', resource_id: key, result: { variable } }), id)
    }
    return ok({ items: saved ? [variable] : [] })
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
