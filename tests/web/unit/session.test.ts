import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { useSessionStore } from '../../../web/src/session'

const expires = '2099-01-01T00:00:00Z'
const session = { subject: 'admin', verification: 'not_configured', csrf_token: 'a'.repeat(64), expires_at: expires }
const challenge = { challenge_id: 'b'.repeat(64), method: 'totp', expires_at: expires }
const setup = (extra: { required?: boolean; credentials_version?: 1 | 2; migration_required?: boolean } = {}) => ({
  required: extra.required ?? false,
  bootstrap_ready: false,
  credentials_version: extra.credentials_version ?? 2,
  migration_required: extra.migration_required ?? false,
  flow_version: 2,
})
const username = 'Admin.User'
const password = '合成浏览器密码😀abc'
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })
beforeEach(() => {
  setActivePinia(createPinia())
  localStorage.clear()
  sessionStorage.clear()
  api.invalidateSession()
})
afterEach(() => {
  useSessionStore().clear()
  api.onUnauthorized = null
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

it('initializes in health/setup/session order and treats an absent session as anonymous', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok({ status: 'ok', instance_id: 'i'.repeat(32) }))
    .mockResolvedValueOnce(ok(setup()))
    .mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'unauthenticated', message: 'private' } }, { status: 401 }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await Promise.all([store.initialize(), store.initialize()])
  expect(fetcher.mock.calls.map(call => call[0])).toEqual(['/api/v1/health', '/api/v1/auth/setup', '/api/v1/auth/session'])
  expect(store).toMatchObject({ initialized: true, instanceId: 'i'.repeat(32), status: 'anonymous', error: null, session: null })
  expect(store.authenticated).toBe(false)
})

it('stops before session lookup for a new instance and sends only username and password to setup', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok({ status: 'ok', instance_id: 'i'.repeat(32) }))
    .mockResolvedValueOnce(ok(setup({ required: true })))
    .mockResolvedValueOnce(ok({ initialized: true }, 201))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.initialize()
  expect(fetcher).toHaveBeenCalledTimes(2)
  await expect(store.setupAdmin({ username, password })).resolves.toBe('initialized')
  expect(JSON.parse(fetcher.mock.calls[2]![1].body)).toEqual({ username, password })
  expect(store.setup).toEqual(setup())
  expect(store.authenticated).toBe(false)
  expect(JSON.stringify(store.$state)).not.toContain(password)
  expect(localStorage.length + sessionStorage.length).toBe(0)
})

it('stops before session lookup for a legacy token account without faking migration', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok({ status: 'ok', instance_id: 'i'.repeat(32) }))
    .mockResolvedValueOnce(ok(setup({ credentials_version: 1, migration_required: true })))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.initialize()
  expect(fetcher).toHaveBeenCalledTimes(2)
  expect(store.setup).toMatchObject({ required: false, credentials_version: 1, migration_required: true })
  expect(store.authenticated).toBe(false)
})

it('uses cookie mode and remember while retaining no uncontracted response secrets', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ session: { ...session, extra_secret: 'private' }, other_secret: 'private' }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login(username, password, true)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ username, password, remember: true, mode: 'cookie' })
  expect(store.session).toEqual(session)
  expect(api.csrf).toBe(session.csrf_token)
  expect(store.authenticated).toBe(true)
  expect(JSON.stringify(store.$state)).not.toContain(password)
  expect(JSON.stringify(store.$state)).not.toContain('private')
  expect(localStorage.length + sessionStorage.length).toBe(0)
})

it.each([
  [7, '中文密码abc', false],
  [8, '中文密码abcd', true],
  [32, '😀'.repeat(32), true],
  [33, '😀'.repeat(33), false],
  [8, 'abcd😀😀ef', true],
  [8, 'abcd\n1234', false],
  [8, 'abcd\u007f123', false],
  [8, 'abcd\u0085123', false],
] as const)('enforces the shared Unicode password contract (%s characters)', async (length, value, valid) => {
  const fetcher = vi.fn().mockResolvedValue(ok({ session }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  if (!valid) {
    await expect(store.login(username, value, false)).rejects.toMatchObject({ kind: 'invalid_request' })
    expect(fetcher).not.toHaveBeenCalled()
    return
  }
  await store.login(username, value, false)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body).password).toBe(value)
  expect(Array.from(value)).toHaveLength(length)
})

it('never trims or truncates a valid password', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ session }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  const spaced = ' 合成 密码 😀 '
  await store.login(username, spaced, false)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body).password).toBe(spaced)
})

it('keeps a 202 challenge unprivileged and verifies using the original in-memory ID', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ verification_required: true, challenge }, 202)).mockResolvedValueOnce(ok({ session: { ...session, verification: 'verified' } }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login(username, password, false)
  expect(store.status).toBe('challenge')
  expect(store.authenticated).toBe(false)
  expect(api.csrf).toBe(null)
  await store.verify('123456')
  expect(JSON.parse(fetcher.mock.calls[1]![1].body)).toEqual({ challenge_id: challenge.challenge_id, code: '123456' })
  expect(store.authenticated).toBe(true)
  expect(store.challenge).toBe(null)
  expect(JSON.stringify(store.$state)).not.toContain('123456')
})

it.each([202, 201])('never accepts a session with an unexpected login HTTP status %i', async status => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ session }, status)))
  const store = useSessionStore()
  await expect(store.login(username, password, false)).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.authenticated).toBe(false)
})

it('shows migration on a 409 and rereads setup without accepting a session', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'credentials_migration_required', message: 'private migration detail' } }, { status: 409 }))
    .mockResolvedValueOnce(ok(setup({ credentials_version: 1, migration_required: true })))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await expect(store.login(username, password, false)).rejects.toMatchObject({ kind: 'conflict' })
  expect(fetcher.mock.calls.map(call => call[0])).toEqual(['/api/v1/auth/login', '/api/v1/auth/setup'])
  expect(store.setup?.migration_required).toBe(true)
  expect(store.error).toContain('本机完成账户迁移')
  expect(store.authenticated).toBe(false)
})

it('rejects a session lookup with a challenge status and a setup response with the wrong HTTP status', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok({ status: 'ok', instance_id: 'i'.repeat(32) }))
    .mockResolvedValueOnce(ok(setup()))
    .mockResolvedValueOnce(ok(session, 202))
    .mockResolvedValueOnce(ok({ initialized: true }, 200))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await expect(store.initialize()).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.authenticated).toBe(false)
  await expect(store.setupAdmin({ username, password })).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.authenticated).toBe(false)
})

it('reads setup after a lost creation response and never automatically resubmits creation', async () => {
  const fetcher = vi.fn()
    .mockRejectedValueOnce(new TypeError('private transport'))
    .mockResolvedValueOnce(ok(setup()))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await expect(store.setupAdmin({ username, password })).resolves.toBe('confirmed')
  expect(fetcher.mock.calls.map(call => call[0])).toEqual(['/api/v1/auth/setup', '/api/v1/auth/setup'])
  expect(fetcher.mock.calls.map(call => call[1].method)).toEqual(['POST', 'GET'])
  expect(store.error).toContain('系统没有确认成功')
  expect(store.authenticated).toBe(false)
})

it('keeps an uncertain creation state when setup still says required and does not retry', async () => {
  const fetcher = vi.fn()
    .mockRejectedValueOnce(new TypeError('private transport'))
    .mockResolvedValueOnce(ok(setup({ required: true })))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await expect(store.setupAdmin({ username, password })).rejects.toMatchObject({ kind: 'read_error' })
  expect(fetcher.mock.calls.map(call => call[1].method)).toEqual(['POST', 'GET'])
  expect(store.status).toBe('error')
  expect(store.error).toContain('不要重复创建')
  expect(store.setup?.required).toBe(true)
})

it('resolves already_initialized by reading state and reports a duplicate creation without resubmitting', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'already_initialized', message: 'private' } }, { status: 409 }))
    .mockResolvedValueOnce(ok(setup()))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await expect(store.setupAdmin({ username, password })).resolves.toBe('confirmed')
  expect(fetcher).toHaveBeenCalledTimes(2)
  expect(store.error).toBe('账户已创建，请直接登录。')
})

it('does not submit a second setup request while the first is pending', async () => {
  let finish!: (value: Response) => void
  const fetcher = vi.fn().mockImplementation(() => new Promise<Response>(resolve => { finish = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  const creating = store.setupAdmin({ username, password })
  await expect(store.setupAdmin({ username, password })).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).toHaveBeenCalledOnce()
  finish(ok({ initialized: true }, 201))
  await expect(creating).resolves.toBe('initialized')
})

it('requires an explicit state refresh after abandoning a pending setup request', async () => {
  let complete!: (response: Response) => void
  const fetcher = vi.fn().mockImplementationOnce(() => new Promise<Response>(resolve => { complete = resolve }))
    .mockResolvedValueOnce(ok(setup({ required: true })))
    .mockResolvedValueOnce(ok({ initialized: true }, 201))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  const creating = store.setupAdmin({ username, password })
  store.clear()
  complete(ok({ initialized: true }, 201))
  await expect(creating).rejects.toMatchObject({ kind: 'cancelled' })
  expect(store.setupUncertain).toBe(true)
  await expect(store.setupAdmin({ username, password })).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).toHaveBeenCalledTimes(1)
  await store.refreshSetup()
  expect(store.setupUncertain).toBe(false)
  await expect(store.setupAdmin({ username, password })).resolves.toBe('initialized')
  expect(fetcher).toHaveBeenCalledTimes(3)
})

it('clears a cookie from a late login response after the initiating view was abandoned', async () => {
  let finish!: (value: Response) => void
  const fetcher = vi.fn()
    .mockImplementationOnce(() => new Promise<Response>(resolve => { finish = resolve }))
    .mockResolvedValueOnce(ok({ revoked: true }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  const logging = store.login(username, password, false)
  store.clear()
  finish(ok({ session }))
  await expect(logging).rejects.toMatchObject({ kind: 'cancelled' })
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))
  expect(fetcher.mock.calls[1]![0]).toBe('/api/v1/auth/logout')
  expect(new Headers(fetcher.mock.calls[1]![1].headers).get('X-CSRF-Token')).toBe(session.csrf_token)
  expect(store.session).toBe(null)
  expect(store.challenge).toBe(null)
  expect(api.csrf).toBe(null)
})

it('logs out with a CSRF snapshot while clearing all memory before the response', async () => {
  let finish!: (value: Response) => void
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ session })).mockImplementationOnce(() => new Promise<Response>(resolve => { finish = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login(username, password, false)
  const loggingOut = store.logout()
  expect(store.authenticated).toBe(false)
  expect(store.session).toBe(null)
  expect(api.csrf).toBe(null)
  expect(new Headers(fetcher.mock.calls[1]![1].headers).get('X-CSRF-Token')).toBe(session.csrf_token)
  finish(ok({ revoked: true }))
  await loggingOut
  expect(store.status).toBe('anonymous')
})

it('reports an uncertain server logout without reviving the local session', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ session })).mockRejectedValueOnce(new TypeError('private transport'))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login(username, password, false)
  await expect(store.logout()).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.error).toContain('还不确定是否已退出登录')
  expect(store.session).toBe(null)
  expect(store.error).not.toContain('private')
})

it('refuses TOTP, unknown notification sends and cooldown resends without a network call', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ verification_required: true, challenge }, 202))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login(username, password, false)
  await expect(store.resend()).rejects.toMatchObject({ kind: 'conflict' })
  store.challenge = { ...challenge, method: 'notification', delivery_status: 'unknown' }
  await expect(store.resend()).rejects.toMatchObject({ kind: 'conflict' })
  store.challenge = { ...challenge, method: 'notification', delivery_status: 'sent', resend_at: expires }
  await expect(store.resend()).rejects.toMatchObject({ kind: 'conflict' })
  expect(fetcher).toHaveBeenCalledOnce()
})

it('marks a lost notification resend response unknown instead of sending it again', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ verification_required: true, challenge: { ...challenge, method: 'notification', delivery_status: 'sent' } }, 202)).mockRejectedValueOnce(new TypeError('private'))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login(username, password, false)
  await expect(store.resend()).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.challenge?.delivery_status).toBe('unknown')
  await expect(store.resend()).rejects.toMatchObject({ kind: 'conflict' })
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('does not resend after the server reports an uncertain notification delivery', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok({ verification_required: true, challenge: { ...challenge, method: 'notification', delivery_status: 'sent' } }, 202))
    .mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'notification_unknown', message: 'private delivery detail' } }, { status: 503, headers: { 'Retry-After': '5' } }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login(username, password, false)
  await expect(store.resend()).rejects.toMatchObject({ kind: 'busy' })
  expect(store.challenge?.delivery_status).toBe('unknown')
  await expect(store.resend()).rejects.toMatchObject({ kind: 'conflict' })
  expect(fetcher).toHaveBeenCalledTimes(2)
  expect(store.error).not.toContain('private delivery detail')
})

it('clears an expired verification challenge without sending a code', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ verification_required: true, challenge: { ...challenge, expires_at: '2000-01-01T00:00:00Z' } }, 202))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login(username, password, false)
  await expect(store.verify('123456')).rejects.toMatchObject({ kind: 'unauthenticated' })
  expect(store.challenge).toBe(null)
  expect(fetcher).toHaveBeenCalledOnce()
})

it('expires a remembered session in memory even while the page remains open', async () => {
  vi.useFakeTimers()
  const now = new Date('2026-12-10T00:00:00Z')
  vi.setSystemTime(now)
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ session: { ...session, expires_at: new Date(now.getTime() + 1000).toISOString() } })))
  const store = useSessionStore()
  await store.login(username, password, true)
  expect(store.authenticated).toBe(true)
  await vi.advanceTimersByTimeAsync(1000)
  expect(store.authenticated).toBe(false)
  expect(api.csrf).toBe(null)
})
