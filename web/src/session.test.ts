import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api } from './api'
import { useSessionStore } from './session'

const expires = '2099-01-01T00:00:00Z'
const session = { subject: 'admin', verification: 'not_configured', csrf_token: 'a'.repeat(64), expires_at: expires }
const challenge = { challenge_id: 'b'.repeat(64), method: 'totp', expires_at: expires }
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
    .mockResolvedValueOnce(ok({ required: false, bootstrap_ready: false }))
    .mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'unauthenticated', message: 'private' } }, { status: 401 }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await Promise.all([store.initialize(), store.initialize()])
  expect(fetcher.mock.calls.map(call => call[0])).toEqual(['/api/v1/health', '/api/v1/auth/setup', '/api/v1/auth/session'])
  expect(store).toMatchObject({ initialized: true, instanceId: 'i'.repeat(32), status: 'anonymous', error: null, session: null })
  expect(store.authenticated).toBe(false)
})

it('does not read a session when setup is required and sends only the setup contract', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok({ status: 'ok', instance_id: 'i'.repeat(32) }))
    .mockResolvedValueOnce(ok({ required: true, bootstrap_ready: true }))
    .mockResolvedValueOnce(ok({ initialized: true }, 201))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.initialize()
  expect(fetcher).toHaveBeenCalledTimes(2)
  await store.setupAdmin('synthetic-bootstrap', 'synthetic-admin')
  expect(JSON.parse(fetcher.mock.calls[2]![1].body)).toEqual({ bootstrap_token: 'synthetic-bootstrap', admin_token: 'synthetic-admin' })
  expect(store.setup?.required).toBe(false)
  expect(store.authenticated).toBe(false)
  expect(localStorage.length + sessionStorage.length).toBe(0)
})

it('uses cookie mode and remember while retaining no uncontracted response secrets', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ session: { ...session, extra_secret: 'private' }, other_secret: 'private' }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login('synthetic-admin', true)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ admin_token: 'synthetic-admin', remember: true, mode: 'cookie' })
  expect(store.session).toEqual(session)
  expect(api.csrf).toBe(session.csrf_token)
  expect(store.authenticated).toBe(true)
  expect(JSON.stringify(store.$state)).not.toContain('synthetic-admin')
  expect(JSON.stringify(store.$state)).not.toContain('private')
  expect(localStorage.length + sessionStorage.length).toBe(0)
})

it('keeps a 202 challenge unprivileged and verifies using the original in-memory ID', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ verification_required: true, challenge }, 202)).mockResolvedValueOnce(ok({ session: { ...session, verification: 'verified' } }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login('synthetic-admin', false)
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
  await expect(store.login('synthetic-admin', false)).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.authenticated).toBe(false)
})

it('rejects a session lookup with a challenge status and a setup response with the wrong HTTP status', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok({ status: 'ok', instance_id: 'i'.repeat(32) }))
    .mockResolvedValueOnce(ok({ required: false, bootstrap_ready: false }))
    .mockResolvedValueOnce(ok(session, 202))
    .mockResolvedValueOnce(ok({ initialized: true }, 200))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await expect(store.initialize()).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.authenticated).toBe(false)
  await expect(store.setupAdmin('synthetic-bootstrap', 'synthetic-admin')).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.authenticated).toBe(false)
})

it('clears a cookie from a late login response after the initiating view was abandoned', async () => {
  let finish!: (value: Response) => void
  const fetcher = vi.fn()
    .mockImplementationOnce(() => new Promise<Response>(resolve => { finish = resolve }))
    .mockResolvedValueOnce(ok({ revoked: true }))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  const logging = store.login('synthetic-admin', false)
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
  await store.login('synthetic-admin', false)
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
  await store.login('synthetic-admin', false)
  await expect(store.logout()).rejects.toMatchObject({ kind: 'read_error' })
  expect(store.error).toContain('未确认服务端注销')
  expect(store.session).toBe(null)
  expect(store.error).not.toContain('private')
})

it('refuses TOTP, unknown notification sends and cooldown resends without a network call', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ verification_required: true, challenge }, 202))
  vi.stubGlobal('fetch', fetcher)
  const store = useSessionStore()
  await store.login('synthetic-admin', false)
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
  await store.login('synthetic-admin', false)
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
  await store.login('synthetic-admin', false)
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
  await store.login('synthetic-admin', false)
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
  await store.login('synthetic-admin', true)
  expect(store.authenticated).toBe(true)
  await vi.advanceTimersByTimeAsync(1000)
  expect(store.authenticated).toBe(false)
  expect(api.csrf).toBe(null)
})
