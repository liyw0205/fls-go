import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import BotsView from '../../../web/src/views/BotsView.vue'
import { api, ApiError } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { isBotState, recoverBot, type BotState } from '../../../web/src/bots'
import { listReferences } from '../../../web/src/references'
import { operationFixture, jobFixture } from '../fixtures/operation-fixture'

afterEach(() => { localStorage.clear(); sessionStorage.clear(); vi.restoreAllMocks(); vi.unstubAllGlobals(); api.invalidateSession(); api.onUnauthorized = null })

it('configures, tests and revokes Telegram with secret isolation, strictly recovers unknown writes across remount and cancels old sessions', async () => {
  const instance = 'bots-ui', binding = `binding_${'a'.repeat(32)}`, code = 'f'.repeat(32)
  let state: BotState = { kind: 'telegram', available: true, configured: false, enabled: false, revision: 1, token_set: false, api_base: 'https://api.telegram.org', allowed_users: [], allowed_chats: [], bindings: [], runtime_state: 'disabled', code: '' }
  const other = (kind: 'qq' | 'onebot-v11'): BotState => ({ ...state, kind, available: false, configured: false, enabled: false, revision: 0, token_set: false, api_base: '', allowed_users: [], allowed_chats: [], bindings: [], runtime_state: 'unavailable', code: '' })
  let writes = 0, unknown = false, recoverMode = 'foreign', lastRequest = '', lostResult = state, secretJob = false
  let delayed: ((value: Response) => void) | null = null, oldSignal: AbortSignal | null = null, delayRead = false
  const ok = (data: unknown, status = 200, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) }, { status })
  const receipt = (request_id: string, kind: string, result: unknown, resource_type = 'bot', resource_id = 'telegram') => operationFixture({ request_id, kind, result, resource_type, resource_id })
  const job = jobFixture({ kind: 'bots.telegram.test', resource_type: 'bot_test', resource_id: 'telegram', status: 'queued' })
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (options.method === 'PUT' || options.method === 'POST' || options.method === 'DELETE') {
      const body = JSON.parse(options.body as string), request = new Headers(options.headers).get('X-Request-ID')!
      writes++; expect(listReferences(instance, 'admin').find(r => r.request_id === request)).toBeDefined()
      if (url === '/api/v1/bots/telegram') {
        expect(body.revision).toBe(state.revision)
        if (body.bot_token.mode === 'replace') expect(body.bot_token.value).toBe('123:abcdefghijklmnopqrst')
        state = { ...state, enabled: body.enabled, configured: true, revision: state.revision + 1, token_set: true, allowed_users: body.allowed_users, allowed_chats: body.allowed_chats, runtime_state: body.enabled ? 'stopped' : 'disabled' }
        if (unknown) { lastRequest = request; lostResult = { ...state }; throw new Error('lost response') }
        return ok(receipt(request, 'bots.configure', { bot: state }), 200, request)
      }
      if (url.endsWith('/test')) return ok({ operation: { ...receipt(request, 'bots.telegram.test', { job_id: job.id }, 'bot_test', job.id), state: 'accepted' }, job }, 202, request)
      if (url.endsWith('/bindings')) {
        expect(body).toEqual({ revision: state.revision, user_id: '7', chat_id: '10' })
        state = { ...state, bindings: [{ id: binding, user_id: '7', chat_id: '10', created_at: '2026-12-13T00:00:00Z' }] }
        return ok({ operation: receipt(request, 'bots.binding.create', { challenge_id: binding, user_id: '7', chat_id: '10', expires_at: '2026-12-13T23:59:59Z' }), code }, 200, request)
      }
      if (url.endsWith(`/bindings/${binding}`)) { state = { ...state, bindings: [] }; return ok(receipt(request, 'bots.binding.delete', { deleted: true }, 'bot_binding', binding), 200, request) }
      throw new Error('unexpected write')
    }
    if (url === '/api/v1/onboarding') return ok({ revision: 1, notification: { status: 'skipped', configuration_available: true }, bots: { status: 'skipped', configuration_available: false }, next_step: '', complete: true })
    if (url === '/api/v1/bots') {
      if (delayRead) { oldSignal = options.signal as AbortSignal; return await new Promise<Response>(resolve => { delayed = resolve }) }
      return ok([state, other('qq'), other('onebot-v11')])
    }
    if (url.startsWith('/api/v1/operations/by-request/')) {
      const request = url.split('/').at(-1)!
      if (request === lastRequest) {
        if (recoverMode === 'foreign') return ok(receipt(request, 'notifications.defaults', { bot: state }))
        if (recoverMode === 'secret') return ok(receipt(request, 'bots.configure', { bot: { ...lostResult, bot_token: 'private' } }))
        return ok(receipt(request, 'bots.configure', { bot: lostResult }))
      }
      const ref = listReferences(instance, 'admin').find(r => r.request_id === request)
      if (ref?.target === 'bots.telegram.test') return ok(receipt(request, 'bots.telegram.test', { job_id: job.id, status: 'succeeded', result: { kind: 'telegram', revision: state.revision, self_id: '123', tested: true } }, 'bot_test', job.id))
      return Response.json({ ok: false, error: { code: 'not_found', message: 'missing' } }, { status: 404 })
    }
    if (url === `/api/v1/jobs/${job.id}`) return ok({ ...job, status: 'succeeded', result: { kind: 'telegram', revision: state.revision, self_id: '123', tested: true, ...(secretJob ? { bot_token: 'private' } : {}) } })
    return Response.json({ ok: false, error: { code: 'not_found', message: 'missing' } }, { status: 404 })
  }))
  const mount = async () => {
    const pinia = createPinia(), session = useSessionStore(pinia)
    session.initialized = true; session.instanceId = instance; session.status = 'ready'
    session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
    session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now()+3600000).toISOString() }; api.csrf = session.session.csrf_token
    const router = createPanelRouter(pinia, createMemoryHistory()); await router.push('/bots')
    const root = document.createElement('div'); document.body.append(root)
    const app = createApp(BotsView).use(pinia).use(router); app.mount(root)
    return { root, session, close: () => { app.unmount(); root.remove() } }
  }
  let view = await mount()
  const button = (label: string, container: ParentNode = view.root) => [...container.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes(label))!
  const change = async (selector: string, value: string, event = 'input') => { const element = view.root.querySelector<HTMLInputElement>(selector)!; element.value = value; element.dispatchEvent(new Event(event, { bubbles: true })); await nextTick() }
  const save = () => view.root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  try {
    await vi.waitFor(() => expect(button('保存配置')?.matches(':disabled')).toBe(false))
    expect(isBotState({ ...state, bot_token: 'secret' })).toBe(false); expect(view.root.textContent).toContain('OneBot v11')
    await change('#bot-token-mode', 'replace', 'change'); await change('#bot-token', '123:abcdefghijklmnopqrst'); await change('#bot-users', '7'); await change('#bot-chats', '10')
    const enabled = view.root.querySelector<HTMLInputElement>('#bot-enabled')!; enabled.checked = true; enabled.dispatchEvent(new Event('change', { bubbles: true })); await nextTick(); save(); save()
    await vi.waitFor(() => expect(state.revision).toBe(2)); await vi.waitFor(() => expect(button('检测身份').matches(':disabled')).toBe(false)); expect(writes).toBe(1)
    expect(view.root.querySelector('#bot-token')).toBeNull(); expect(localStorage.getItem(localStorage.key(0)!)).not.toContain('abcdefghijklmnopqrst')
    button('检测身份').click(); await vi.waitFor(() => expect(view.root.textContent).toContain('排队中'))
    button('核对原请求').click(); await vi.waitFor(() => expect(view.root.textContent).toContain('身份已确认'))
    await vi.waitFor(() => expect(button('核对原请求').disabled).toBe(false))
    secretJob = true
    await expect(recoverBot(listReferences(instance, 'admin').find(ref => ref.target === 'bots.telegram.test')!)).rejects.toBeInstanceOf(ApiError)
    secretJob = false
    button('生成绑定码').click(); await vi.waitFor(() => expect(view.root.querySelector('.binding-code')?.textContent).toContain(`/bind ${code}`))
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain(code)
    await vi.waitFor(() => expect(view.root.querySelector<HTMLButtonElement>('[aria-label="撤销绑定 7"]')?.disabled).toBe(false))
    view.root.querySelector<HTMLButtonElement>('[aria-label="撤销绑定 7"]')!.click(); await nextTick(); button('确认撤销', document.querySelector('[role="alertdialog"]')!).click()
    await vi.waitFor(() => expect(state.bindings).toHaveLength(0)); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false))
    unknown = true; await change('#bot-users', '7'); save()
    await vi.waitFor(() => expect(view.root.textContent).toContain('原机器人操作待核对')); await vi.waitFor(() => expect(state.revision).toBe(3))
    view.close(); view = await mount(); await vi.waitFor(() => expect(view.root.querySelector('#bot-users')).not.toBeNull())
    expect(button('保存配置').matches(':disabled')).toBe(true); expect(writes).toBe(5)
    await vi.waitFor(() => expect(button('核对原请求').disabled).toBe(false))
    recoverMode = 'secret'; button('核对原请求').click(); await vi.waitFor(() => expect(view.root.textContent).toContain('无法读取服务响应'))
    await vi.waitFor(() => expect(button('核对原请求').disabled).toBe(false)); expect(view.root.textContent).toContain('无法读取服务响应')
    expect(button('保存配置').matches(':disabled')).toBe(true); expect(listReferences(instance, 'admin').at(-1)?.status).toBe('unknown')
    recoverMode = 'valid'; button('核对原请求').click(); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false))
    expect(listReferences(instance, 'admin').at(-1)?.status).toBe('succeeded'); expect(writes).toBe(5)
    const storage = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new DOMException('quota', 'QuotaExceededError') })
    save(); await vi.waitFor(() => expect(view.root.textContent).toContain('无法保存原请求')); expect(writes).toBe(5); storage.mockRestore()
    button('重读原请求记录').click(); await nextTick()
    delayRead = true; view.root.querySelector<HTMLButtonElement>('[aria-label="刷新机器人"]')!.click(); await vi.waitFor(() => expect(delayed).not.toBeNull())
    view.session.clear(); await nextTick(); expect((oldSignal as unknown as AbortSignal).aborted).toBe(true)
    ;(delayed as unknown as (value: Response) => void)(ok([state, other('qq'), other('onebot-v11')]))
    await nextTick(); expect(view.root.querySelector('#bot-token')).toBeNull(); expect(view.root.querySelector('#bot-users')).toBeNull()
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toMatch(/abcdefghijklmnopqrst|csrf_token|allowed_users|expires_at/)
  } finally { view.close() }
})
