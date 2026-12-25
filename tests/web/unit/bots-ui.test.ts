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
import type { BotConfiguration } from '../../../web/src/onboarding'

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
  const confirmations: BotConfiguration[] = []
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
    const app = createApp(BotsView, { onboarding: true, configurationAvailable: true, onConfigure: (configuration: BotConfiguration) => confirmations.push(configuration) }).use(pinia).use(router); app.mount(root)
    return { root, session, close: () => { app.unmount(); root.remove() } }
  }
  let view = await mount()
  const button = (label: string, container: ParentNode = view.root) => [...container.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes(label))!
  const change = async (selector: string, value: string, event = 'input') => { const element = view.root.querySelector<HTMLInputElement>(selector)!; element.value = value; element.dispatchEvent(new Event(event, { bubbles: true })); await nextTick() }
  const save = () => view.root.querySelector('#bot-users')!.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  const openBindings = async () => { button('身份绑定').click(); await nextTick() }
  const closeBindings = async () => { document.querySelector<HTMLButtonElement>('[aria-label="关闭身份绑定"]')?.click(); await nextTick() }
  try {
    await vi.waitFor(() => expect(button('保存配置')?.matches(':disabled')).toBe(false))
    expect(isBotState({ ...state, bot_token: 'secret' })).toBe(false); expect(view.root.textContent).toContain('OneBot v11')
    await change('#bot-token', '123:abcdefghijklmnopqrst'); await change('#bot-users', '7'); await change('#bot-chats', '10')
    save(); save()
    await vi.waitFor(() => expect(state.revision).toBe(2)); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false)); expect(state.enabled).toBe(false); expect(writes).toBe(1)
    expect(view.root.querySelector<HTMLInputElement>('#bot-token')!.value).toBe(''); expect(localStorage.getItem(localStorage.key(0)!)).not.toContain('abcdefghijklmnopqrst')
    const toggle = () => view.root.querySelector<HTMLButtonElement>('.runtime-toggle')!
    await vi.waitFor(() => expect(toggle().disabled).toBe(false)); expect(toggle().textContent?.trim()).toBe('停用'); toggle().click()
    await vi.waitFor(() => expect(state.revision).toBe(3)); await vi.waitFor(() => expect(toggle().textContent?.trim()).toBe('启用')); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false)); expect(state.enabled).toBe(true)
    await vi.waitFor(() => expect(button('检测身份').matches(':disabled')).toBe(false)); expect(writes).toBe(2)
    button('检测身份').click(); await vi.waitFor(() => expect(view.root.textContent).toContain('排队中'))
    view.root.querySelector<HTMLButtonElement>('[aria-label="刷新检测"]')!.click(); await vi.waitFor(() => expect(view.root.textContent).toContain('身份已确认'))
    await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false))
    secretJob = true
    await expect(recoverBot(listReferences(instance, 'admin').find(ref => ref.target === 'bots.telegram.test')!)).rejects.toBeInstanceOf(ApiError)
    secretJob = false
    await openBindings()
    button('生成绑定码', document.body).click(); await vi.waitFor(() => expect(document.querySelector('.binding-code')?.textContent).toContain(`/bind ${code}`))
    await closeBindings()
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain(code)
    expect(button('确认配置并完成').disabled).toBe(true)
    await change('#bot-confirm-binding', binding, 'change')
    button('检测身份').click(); await vi.waitFor(() => expect(view.root.textContent).toContain('排队中'))
    expect(button('确认配置并完成').disabled).toBe(true)
    view.root.querySelector<HTMLButtonElement>('[aria-label="刷新检测"]')!.click(); await vi.waitFor(() => expect(button('确认配置并完成').disabled).toBe(false))
    button('确认配置并完成').click()
    expect(confirmations).toEqual([{ kind: 'telegram', bot_revision: 3, binding_id: binding, test_id: job.id, test_version: job.version }])
    await change('#bot-users', '7'); expect(button('确认配置并完成').disabled).toBe(true)
    view.root.querySelector<HTMLButtonElement>('[aria-label="刷新机器人"]')!.click()
    await nextTick()
    await vi.waitFor(() => expect(view.root.querySelector('.bots-page')?.getAttribute('aria-busy')).toBe('false'))
    await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false))
    save(); await nextTick()
    await vi.waitFor(() => expect(state.revision, view.root.textContent ?? '').toBe(4)); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false))
    expect(button('确认配置并完成').disabled).toBe(true)
    await openBindings()
    await vi.waitFor(() => expect(document.querySelector<HTMLButtonElement>('[aria-label="撤销绑定 7"]')?.disabled).toBe(false))
    document.querySelector<HTMLButtonElement>('[aria-label="撤销绑定 7"]')!.click(); await nextTick(); button('确认撤销', document.querySelector('[role="alertdialog"]')!).click()
    await vi.waitFor(() => expect(state.bindings).toHaveLength(0)); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false))
    await closeBindings()
    unknown = true; await change('#bot-users', '7'); save()
    await vi.waitFor(() => expect(view.root.textContent).toContain('上次机器人操作结果尚未确认')); await vi.waitFor(() => expect(state.revision).toBe(5))
    view.close(); view = await mount(); await vi.waitFor(() => expect(view.root.querySelector('#bot-users')).not.toBeNull())
    expect(button('保存配置').matches(':disabled')).toBe(true); expect(writes).toBe(8)
    await vi.waitFor(() => expect(button('刷新结果').disabled).toBe(false))
    recoverMode = 'secret'; button('刷新结果').click(); await vi.waitFor(() => expect(view.root.textContent).toContain('无法加载服务返回的信息'))
    await vi.waitFor(() => expect(button('刷新结果').disabled).toBe(false)); expect(view.root.textContent).toContain('无法加载服务返回的信息')
    expect(button('保存配置').matches(':disabled')).toBe(true); expect(listReferences(instance, 'admin').at(-1)?.status).toBe('unknown')
    recoverMode = 'valid'; button('刷新结果').click(); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false))
    expect(listReferences(instance, 'admin').at(-1)?.status).toBe('succeeded'); expect(writes).toBe(8)
    const storage = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new DOMException('quota', 'QuotaExceededError') })
    save(); await vi.waitFor(() => expect(view.root.textContent).toContain('无法保存操作记录')); expect(writes).toBe(8); storage.mockRestore()
    button('刷新操作记录').click(); await nextTick()
    delayRead = true; view.root.querySelector<HTMLButtonElement>('[aria-label="刷新机器人"]')!.click(); await vi.waitFor(() => expect(delayed).not.toBeNull())
    view.session.clear(); await nextTick(); expect((oldSignal as unknown as AbortSignal).aborted).toBe(true)
    ;(delayed as unknown as (value: Response) => void)(ok([state, other('qq'), other('onebot-v11')]))
    await nextTick(); expect(view.root.querySelector('#bot-token')).toBeNull(); expect(view.root.querySelector('#bot-users')).toBeNull()
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toMatch(/abcdefghijklmnopqrst|csrf_token|allowed_users|expires_at/)
  } finally { view.close() }
})

it.each(['qq', 'onebot-v11'] as const)('uses %s-specific credentials and scoped identities, guards unsaved switches and restores the original request without resubmitting', async adapter => {
  const instance = `${adapter}-ui`, binding = `binding_${'b'.repeat(32)}`, code = 'c'.repeat(32)
  const telegram: BotState = { kind: 'telegram', available: true, configured: false, enabled: false, revision: 1, token_set: false, api_base: 'https://api.telegram.org', allowed_users: [], allowed_chats: [], bindings: [], runtime_state: 'disabled', code: '' }
  const onebot: BotState = { ...telegram, kind: 'onebot-v11', api_base: '', self_id: '', allowed_sources: ['127.0.0.1/32'] }
  const qq: BotState = { ...telegram, kind: 'qq', api_base: 'https://api.bot.qq.com', app_id: '', sandbox: false }
  let state = adapter === 'qq' ? qq : onebot
  const label = adapter === 'qq' ? 'QQ 官方机器人' : 'OneBot v11', field = adapter === 'qq' ? '#bot-app-id' : '#bot-self-id', identity = adapter === 'qq' ? '123456' : '600'
  const secretKey = adapter === 'qq' ? 'client_secret' : 'access_token', secret = `${adapter}-private-secret`
  const userID = adapter === 'qq' ? 'c2c:alice' : '7', chatID = adapter === 'qq' ? 'c2c:alice' : 'private:7'
  const users = adapter === 'qq' ? 'c2c:alice group:member1' : '7 8', chats = adapter === 'qq' ? 'c2c:alice group:g1' : 'private:7 group:10'
  let writes = 0, lost = false, foreign = false, lastRequest = ''
  let original: unknown = null
  const response = (data: unknown, request_id?: string, status = 200) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) }, { status })
  const receipt = (request_id: string, result: unknown, kind = 'bots.configure', resource_type = 'bot', resource_id = adapter as string) => operationFixture({ request_id, kind, result, resource_type, resource_id })
  const job = jobFixture({ kind: `bots.${adapter}.test`, resource_type: 'bot_test', resource_id: adapter, status: 'queued' })
  let lastTest = '', testRevision = 0
  const confirmations: BotConfiguration[] = []
  const testResult = () => ({ kind: adapter, revision: testRevision, self_id: adapter === 'qq' ? 'qq_bot' : identity, tested: true })
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/onboarding') return response({ revision: 1, notification: { status: 'skipped', configuration_available: true }, bots: { status: 'skipped', configuration_available: false }, next_step: '', complete: true })
    if (url === '/api/v1/bots') return response([telegram, adapter === 'qq' ? state : qq, adapter === 'onebot-v11' ? state : onebot])
    const request = new Headers(options.headers).get('X-Request-ID')!
    if (options.method === 'PUT') {
      expect(url).toBe(`/api/v1/bots/${adapter}`); writes++
      expect(listReferences(instance, 'admin').some(ref => ref.request_id === request && ref.target === `bots.${adapter}.configure`)).toBe(true)
      const body = JSON.parse(options.body as string)
      expect(body.bot_token).toBeUndefined(); expect(body.api_base).toBeUndefined()
      if (body[secretKey].mode === 'replace') expect(body[secretKey].value).toBe(secret)
      if (adapter === 'onebot-v11') { expect(body.client_secret).toBeUndefined(); expect(body.allowed_sources).toEqual(['127.0.0.1/32']) }
      state = { ...state, revision: body.revision + 1, enabled: body.enabled, configured: true, token_set: true, ...(adapter === 'qq' ? { app_id: body.app_id, sandbox: body.sandbox, api_base: body.sandbox ? 'https://sandbox.api.sgroup.qq.com' : 'https://api.bot.qq.com' } : { self_id: body.self_id, allowed_sources: body.allowed_sources }), allowed_users: body.allowed_users.sort(), allowed_chats: body.allowed_chats.sort(), runtime_state: body.enabled ? 'stopped' : 'disabled' }
      if (lost) { lastRequest = request; original = receipt(request, { bot: state }); throw new Error('lost adapter response') }
      return response(receipt(request, { bot: state }), request)
    }
    if (url === `/api/v1/bots/${adapter}/test`) {
      writes++; lastTest = request; testRevision = JSON.parse(options.body as string).revision
      return response({ operation: { ...receipt(request, { job_id: job.id }, `bots.${adapter}.test`, 'bot_test', job.id), state: 'accepted' }, job }, request, 202)
    }
    if (url === `/api/v1/bots/${adapter}/bindings`) {
      expect(JSON.parse(options.body as string)).toEqual({ revision: state.revision, user_id: userID, chat_id: chatID })
      state = { ...state, bindings: [{ id: binding, user_id: userID, chat_id: chatID, created_at: '2026-12-14T00:00:00Z' }] }
      return response({ operation: receipt(request, { challenge_id: binding, user_id: userID, chat_id: chatID, expires_at: '2026-12-14T00:00:00Z' }, 'bots.binding.create'), code }, request)
    }
    if (url === `/api/v1/operations/by-request/${lastRequest}`) return response(foreign ? receipt(lastRequest, { bot: telegram }, 'bots.configure', 'bot', 'telegram') : original)
    if (url === `/api/v1/operations/by-request/${lastTest}`) return response(receipt(lastTest, { job_id: job.id, status: 'succeeded', result: testResult() }, `bots.${adapter}.test`, 'bot_test', job.id))
    if (url === `/api/v1/jobs/${job.id}`) return response({ ...job, status: 'succeeded', result: testResult() })
    return Response.json({ ok: false, error: { code: 'not_found', message: 'missing' } }, { status: 404 })
  }))
  const mount = async () => {
    const pinia = createPinia(), session = useSessionStore(pinia)
    session.initialized = true; session.instanceId = instance; session.status = 'ready'
    session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
    session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }; api.csrf = session.session.csrf_token
    const router = createPanelRouter(pinia, createMemoryHistory()); await router.push('/bots')
    const root = document.createElement('div'); document.body.append(root)
    const app = createApp(BotsView, { onboarding: true, configurationAvailable: true, onConfigure: (configuration: BotConfiguration) => confirmations.push(configuration) }).use(pinia).use(router); app.mount(root)
    return { root, close: () => { app.unmount(); root.remove() } }
  }
  let view = await mount()
  const button = (label: string, parent: ParentNode = view.root) => [...parent.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes(label))!
  const change = async (selector: string, value: string, event = 'input') => { const input = view.root.querySelector<HTMLInputElement>(selector)!; input.value = value; input.dispatchEvent(new Event(event, { bubbles: true })); await nextTick() }
  const save = () => view.root.querySelector('#bot-users')!.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  const changeDoc = async (selector: string, value: string, event = 'input') => { const input = document.querySelector<HTMLInputElement>(selector)!; input.value = value; input.dispatchEvent(new Event(event, { bubbles: true })); await nextTick() }
  const openBindings = async () => { button('身份绑定').click(); await nextTick() }
  const closeBindings = async () => { document.querySelector<HTMLButtonElement>('[aria-label="关闭身份绑定"]')?.click(); await nextTick() }
  try {
    await vi.waitFor(() => expect(button(label)?.disabled).toBe(false)); button(label).click(); await nextTick()
    expect(view.root.querySelector('#bot-api-base')).toBeNull(); expect(view.root.querySelector(field)).not.toBeNull()
    if (adapter === 'onebot-v11') { expect(view.root.querySelector<HTMLInputElement>('#bot-ws-endpoint')?.value).toMatch(/^wss?:\/\/.*\/ws$/); expect(view.root.querySelector('#bot-app-id')).toBeNull() }
    await change(field, identity); button('Telegram').click(); await nextTick()
    expect(document.querySelector('[role="alertdialog"]')?.textContent).toContain('放弃未保存配置')
    button('返回', document.querySelector('[role="alertdialog"]')!).click(); await nextTick(); expect(view.root.querySelector<HTMLInputElement>(field)?.value).toBe(identity)
    await change('#bot-token', secret); await change('#bot-users', users); await change('#bot-chats', chats)
    save(); save()
    await vi.waitFor(() => expect(state.revision).toBe(2)); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false)); expect(writes).toBe(1)
    const toggle = view.root.querySelector<HTMLButtonElement>(`[aria-label="启用 ${label}"]`)!; await vi.waitFor(() => expect(toggle.disabled).toBe(false)); toggle.click()
    await vi.waitFor(() => expect(state.revision).toBe(3)); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false)); expect(state.enabled).toBe(true); expect(writes).toBe(2)
    expect(isBotState(state)).toBe(true); expect(isBotState({ ...state, client_secret: 'secret' })).toBe(false)
    expect(isBotState({ ...state, bindings: [{ id: binding, user_id: userID, chat_id: adapter === 'qq' ? 'group:g1' : 'private:8', created_at: '2026-12-14T00:00:00Z' }] })).toBe(false)
    await openBindings()
    expect([...document.querySelector<HTMLSelectElement>('#bot-bind-chat')!.options].map(option => option.value)).toEqual(adapter === 'qq' ? ['c2c:alice'] : ['group:10', 'private:7'])
    await changeDoc('#bot-bind-chat', chatID, 'change')
    button('生成绑定码', document.body).click(); await vi.waitFor(() => expect(document.querySelector('.binding-code')?.textContent).toContain(code))
    await closeBindings()
    await vi.waitFor(() => expect(button('检测身份').matches(':disabled')).toBe(false))
    await change('#bot-confirm-binding', binding, 'change')
    expect(button('确认配置并完成').disabled).toBe(true)
    button('检测身份').click(); await vi.waitFor(() => expect(view.root.textContent).toContain('排队中'))
    view.root.querySelector<HTMLButtonElement>('[aria-label="刷新检测"]')!.click(); await vi.waitFor(() => expect(button('确认配置并完成').disabled).toBe(false))
    button('确认配置并完成').click()
    expect(confirmations).toEqual([{ kind: adapter, bot_revision: 3, binding_id: binding, test_id: job.id, test_version: job.version }])
    await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false)); lost = true; foreign = true; await change('#bot-users', users); save()
    await vi.waitFor(() => expect(state.revision).toBe(4)); await vi.waitFor(() => expect(view.root.textContent).toContain('上次机器人操作结果尚未确认'))
    view.close(); view = await mount(); await vi.waitFor(() => expect(view.root.querySelector(field)).not.toBeNull()); await vi.waitFor(() => expect(button('刷新结果').disabled).toBe(false))
    expect(button('保存配置').matches(':disabled')).toBe(true); expect(writes).toBe(4)
    foreign = false; button('刷新结果').click(); await vi.waitFor(() => expect(button('保存配置').matches(':disabled')).toBe(false)); expect(writes).toBe(4)
    expect(listReferences(instance, 'admin').at(-1)?.status).toBe('succeeded')
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toMatch(/private-secret|access_token|client_secret|allowed_users|c{32}/)
  } finally { view.close() }
})

it('accepts separate admin IDs and enabling with only an unknown-ID binding workflow', () => {
  const base: BotState = {
    kind: 'telegram', available: true, configured: true, enabled: true, revision: 2, token_set: true,
    api_base: 'https://api.telegram.org', allowed_users: [], allowed_chats: [], admin_users: ['7'], bindings: [], runtime_state: 'running', code: '',
  }
  expect(isBotState(base)).toBe(true)
  expect(isBotState({ ...base, admin_users: ['not-an-id'] })).toBe(false)
  expect(isBotState({ ...base, enabled: false, runtime_state: 'disabled' })).toBe(true)
  expect(isBotState({ ...base, configured: false })).toBe(false)
  expect(isBotState({ ...base, configured: false, enabled: false, runtime_state: 'disabled' })).toBe(false)
})

it('validates LLM settings without accepting key material', async () => {
  const { isLLMSettings } = await import('../../../web/src/bot-llm')
  const valid = { revision: 1, base_url: 'https://api.example.test/v1', model: 'test-model', key_set: false, configured: false }
  expect(isLLMSettings(valid)).toBe(true)
  expect(isLLMSettings({ ...valid, api_key: 'secret' })).toBe(false)
  expect(isLLMSettings({ ...valid, revision: 0 })).toBe(false)
  expect(isLLMSettings({ ...valid, base_url: 'bad\nurl' })).toBe(false)
})

it('round-trips LLM configuration and model choices without exposing the key', async () => {
  const { fetchLLMModels, readLLM, writeLLM } = await import('../../../web/src/bot-llm')
  const ok = (data: unknown) => Response.json({ ok: true, data })
  let request: { url?: string; body?: unknown } = {}
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    request = { url, body: options.body ? JSON.parse(options.body as string) : undefined }
    if (url === '/api/v1/bot-llm' && options.method === 'PUT') return ok({ revision: 2, base_url: 'https://api.example.test/v1', model: 'test-model', key_set: true, configured: true })
    if (url === '/api/v1/bot-llm') return ok({ revision: 1, base_url: '', model: '', key_set: false, configured: false })
    if (url === '/api/v1/bot-llm/models') return ok({ models: ['test-model', 'other-model'] })
    return Response.json({ ok: false, error: { code: 'not_found', message: 'missing' } }, { status: 404 })
  }))
  const settings = await readLLM()
  expect(settings.configured).toBe(false)
  const saved = await writeLLM({ revision: 1, base_url: 'https://api.example.test/v1', model: 'test-model', api_key: { mode: 'replace', value: 'local-secret' } }, { request_id: 'b'.repeat(32), idempotency_key: 'b'.repeat(32) })
  expect(saved).toEqual({ revision: 2, base_url: 'https://api.example.test/v1', model: 'test-model', key_set: true, configured: true })
  expect(request.body).toMatchObject({ revision: 1, base_url: 'https://api.example.test/v1', model: 'test-model', api_key: { mode: 'replace', value: 'local-secret' } })
  const models = await fetchLLMModels('https://api.example.test', 'local-secret', { request_id: 'c'.repeat(32), idempotency_key: 'c'.repeat(32) })
  expect(models).toEqual(['test-model', 'other-model'])
  expect(request.body).toEqual({ base_url: 'https://api.example.test', api_key: 'local-secret' })
})
