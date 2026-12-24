import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import {
  derivedNextStep,
  isOnboardingState,
  isBotConfiguration,
  onboardingFromOperation,
  useOnboardingStore,
  type OnboardingState,
} from '../../../web/src/onboarding'
import { api, type RequestRef } from '../../../web/src/api'
import { useSessionStore } from '../../../web/src/session'
import { listReferences } from '../../../web/src/references'

const requestId = 'a1'.repeat(16)
const reference: RequestRef = { request_id: requestId, idempotency_key: 'b2'.repeat(16) }
const now = '2026-01-02T03:04:05Z'

function state(overrides: Partial<OnboardingState> = {}): OnboardingState {
  const base: OnboardingState = {
    revision: 1,
    notification: { status: 'pending', configuration_available: true },
    bots: { status: 'pending', configuration_available: false },
    next_step: 'notification',
    complete: false,
  }
  return { ...base, ...overrides }
}

function receipt(target: OnboardingState, over: Record<string, unknown> = {}) {
  return {
    id: `op_${'c3'.repeat(16)}`,
    request_id: requestId,
    kind: 'onboarding.skip',
    resource_type: 'onboarding',
    resource_id: 'panel',
    intent_hash: 'd4'.repeat(32),
    state: 'succeeded',
    code: '',
    message: '',
    result: { onboarding: target },
    version: 'e5'.repeat(32),
    created_at: now,
    updated_at: now,
    events: [{ seq: 1, phase: 'skip', state: 'succeeded', code: '', message: '', created_at: now }],
    ...over,
  }
}

type Reply = { status?: number; body: unknown; headers?: Record<string, string> }

function reply({ status = 200, body, headers = {} }: Reply) {
  return Promise.resolve(new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json', ...headers },
  }))
}

function server(initial: OnboardingState) {
  let current = initial
  const calls: string[] = []
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = (init?.method ?? 'GET').toUpperCase()
    calls.push(`${method} ${url}`)
    const body = init?.body ? JSON.parse(String(init.body)) : null
    if (url.endsWith('/api/v1/onboarding') && method === 'GET') return reply({ body: { ok: true, data: current } })
    if (url.endsWith('/api/v1/onboarding') && method === 'PUT') {
      if (!body || body.revision !== current.revision) return reply({ status: 409, body: { ok: false, error: { code: 'stale_version', message: 'stale' } } })
      const next: OnboardingState = {
        ...current,
        revision: current.revision + 1,
        [body.step]: { status: 'skipped', configuration_available: false },
      } as OnboardingState
      next.next_step = derivedNextStep(next)
      next.complete = next.next_step === ''
      current = next
      const provided = new Headers(init?.headers).get('x-request-id') ?? requestId
      return reply({ body: { ok: true, request_id: provided, data: receipt(next, { request_id: provided }) }, headers: { 'x-request-id': provided } })
    }
    if (url.includes('/api/v1/operations/by-request/')) {
      const id = url.split('/').pop()!
      return reply({ body: { ok: true, data: receipt(current, { request_id: id }) } })
    }
    return reply({ status: 404, body: { ok: false, error: { code: 'not_found', message: 'missing' } } })
  })
  return { fetch, calls, snapshot: () => current }
}

describe('onboarding contract', () => {
  it('accepts the persisted state and rejects extra fields or drifted derivations', () => {
    expect(isOnboardingState(state())).toBe(true)
    expect(isOnboardingState(state({ revision: 0 }))).toBe(false)
    expect(isOnboardingState({ ...state(), extra: true })).toBe(false)
    expect(isOnboardingState({ ...state(), notification: { status: 'configured', configuration_available: true } })).toBe(false)
    expect(isOnboardingState({ ...state(), bots: { status: 'pending', configuration_available: true } })).toBe(true)
    const configuration = { kind: 'onebot-v11', bot_revision: 2, binding_id: `binding_${'a'.repeat(32)}`, test_id: `job_${'b'.repeat(32)}`, test_version: 'c'.repeat(64) }
    const configured = state({ notification: { status: 'skipped', configuration_available: true }, bots: { status: 'configured', configuration_available: true, configuration: { ...configuration, kind: 'onebot-v11' } }, next_step: '', complete: true })
    expect(isBotConfiguration(configuration)).toBe(true); expect(isOnboardingState(configured)).toBe(true)
    for (const invalid of [{ ...configuration, secret: 'private' }, { ...configuration, kind: 'invalid' }, { ...configuration, bot_revision: 0 }, { ...configuration, test_version: 'wrong' }, { channel_id: 'first', channel_revision: 1, delivery_id: configuration.test_id, delivery_version: configuration.test_version }]) {
      expect(isBotConfiguration(invalid)).toBe(false)
      expect(isOnboardingState({ ...configured, bots: { ...configured.bots, configuration: invalid } })).toBe(false)
    }
    expect(isOnboardingState(state({ next_step: 'bots' }))).toBe(false)
    expect(isOnboardingState(state({ complete: true }))).toBe(false)
    const done = state({
      revision: 3,
      notification: { status: 'not_required', configuration_available: false },
      bots: { status: 'skipped', configuration_available: false },
      next_step: '',
      complete: true,
    })
    expect(isOnboardingState(done)).toBe(true)
  })

  it('accepts only the original succeeded receipt and never a step that is still pending', () => {
    const advanced = state({ revision: 2, notification: { status: 'skipped', configuration_available: false }, next_step: 'bots' })
    expect(onboardingFromOperation(receipt(advanced), 200, reference, 'notification')).toEqual(advanced)
    expect(onboardingFromOperation(receipt(advanced), 200, reference, 'bots')).toBeNull()
    expect(onboardingFromOperation(receipt(state()), 200, reference, 'notification')).toBeNull()
    expect(onboardingFromOperation(receipt(advanced, { state: 'failed' }), 200, reference, 'notification')).toBeNull()
    expect(onboardingFromOperation(receipt(advanced, { request_id: 'ff'.repeat(16) }), 200, reference, 'notification')).toBeNull()
    expect(onboardingFromOperation(receipt(advanced), 503, reference, 'notification')).toBeNull()
  })
})

describe('onboarding store', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.unstubAllGlobals()
    localStorage.clear(); api.invalidateSession()
    const session = useSessionStore()
    session.instanceId = 'onboarding-instance'; session.initialized = true
    session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now()+3600000).toISOString() }
    api.csrf = session.session.csrf_token
  })
  afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); localStorage.clear(); api.invalidateSession() })

  it('walks notification then bots and ends complete', async () => {
    const fake = server(state())
    vi.stubGlobal('fetch', fake.fetch)
    const store = useOnboardingStore()

    expect(await store.load()).toBe(true)
    expect(store.nextStep).toBe('notification')

    const afterFirst = await store.skip('notification')
    expect(afterFirst?.next_step).toBe('bots')
    expect(store.nextStep).toBe('bots')

    const afterSecond = await store.skip('bots')
    expect(afterSecond?.complete).toBe(true)
    expect(store.complete).toBe(true)
    expect(store.nextStep).toBeNull()
    expect(fake.calls.filter(call => call.startsWith('PUT')).length).toBe(2)
  })

  it('treats a second click while a skip is in flight as a no-op', async () => {
    const fake = server(state())
    vi.stubGlobal('fetch', fake.fetch)
    const store = useOnboardingStore()
    await store.load()

    const first = store.skip('notification')
    expect(await store.skip('notification')).toBeNull()
    await first
    expect(fake.calls.filter(call => call.startsWith('PUT')).length).toBe(1)
    expect(store.state?.revision).toBe(2)
  })

  it('resolves a lost response from the original receipt without writing again', async () => {
    const fake = server(state())
    const upstream = fake.fetch
    const applied = state({ revision: 2, notification: { status: 'skipped', configuration_available: false }, next_step: 'bots' })
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if ((init?.method ?? 'GET') === 'PUT') {
        fake.calls.push('PUT lost')
        throw new TypeError('network down')
      }
      if (String(input).includes('/operations/by-request/')) {
        fake.calls.push('GET receipt')
        const id = String(input).split('/').pop()!
        return reply({ body: { ok: true, data: receipt(applied, { request_id: id }) } })
      }
      return upstream(input, init)
    }))
    const store = useOnboardingStore()
    await store.load()

    const next = await store.skip('notification')
    expect(next?.next_step).toBe('bots')
    expect(store.phase).toBe('ready')
    expect(store.nextStep).toBe('bots')
    expect(fake.calls.filter(call => call.startsWith('PUT')).length).toBe(1)
    expect(fake.calls.filter(call => call.startsWith('GET receipt')).length).toBe(1)
  })

  it('keeps missing originals blocked after reading current state without retrying', async () => {
    const fake = server(state())
    let reads = 0
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if ((init?.method ?? 'GET') === 'PUT') {
        fake.calls.push('PUT lost')
        throw new TypeError('network down')
      }
      if (url.includes('/operations/by-request/')) {
        fake.calls.push('GET receipt')
        return reply({ status: 404, body: { ok: false, error: { code: 'not_found', message: 'missing' } } })
      }
      reads++
      return reply({ body: { ok: true, data: state({ revision: reads }) } })
    }))
    const store = useOnboardingStore()
    await store.load()

    expect(await store.skip('notification')).toBeNull()
    expect(store.phase).toBe('blocked')
    expect(store.nextStep).toBe('notification')
    expect(fake.calls.filter(call => call.startsWith('PUT')).length).toBe(1)
    expect(fake.calls.filter(call => call.startsWith('GET receipt')).length).toBe(1)
    expect(reads).toBe(1)
    expect(store.uncertain?.status).toBe('not_found')
    expect(await store.skip('notification')).toBeNull()
  })

  it('blocks on a stale revision and keeps the skipped step visible', async () => {
    const fake = server(state({ revision: 5 }))
    vi.stubGlobal('fetch', fake.fetch)
    const store = useOnboardingStore()
    await store.load()
    store.state = state({ revision: 1 })

    expect(await store.skip('notification')).toBeNull()
    expect(store.phase).toBe('blocked')
    expect(store.nextStep).toBe('notification')
    expect(store.error).toContain('请刷新后重试')
    expect(fake.calls.filter(call => call.startsWith('PUT')).length).toBe(1)
  })

  it('ignores a stale read that would roll a skipped step back', async () => {
    const store = useOnboardingStore()
    vi.stubGlobal('fetch', vi.fn(async () => reply({ body: { ok: true, data: state({ revision: 4, notification: { status: 'skipped', configuration_available: false }, next_step: 'bots' }) } })))
    await store.load()
    vi.stubGlobal('fetch', vi.fn(async () => reply({ body: { ok: true, data: state({ revision: 2 }) } })))
    await store.load()
    expect(store.state?.revision).toBe(4)
    expect(store.nextStep).toBe('bots')
  })

  it.each(['notification', 'bots'] as const)('confirms exact %s evidence, preserves unknown originals across remount, rejects state guesses and cancels stale sessions', async step => {
    const notification = { channel_id: 'notify_first', channel_revision: 3, delivery_id: `job_${'a'.repeat(32)}`, delivery_version: 'b'.repeat(64) }
    const bots = { kind: 'onebot-v11' as const, bot_revision: 3, binding_id: `binding_${'c'.repeat(32)}`, test_id: `job_${'d'.repeat(32)}`, test_version: 'e'.repeat(64) }
    const configuration = step === 'notification' ? notification : bots
    const initial = step === 'notification' ? state() : state({ revision: 2, notification: { status: 'skipped', configuration_available: true }, bots: { status: 'pending', configuration_available: true }, next_step: 'bots' })
    const configured: OnboardingState = { ...initial, revision: initial.revision + 1,
      notification: step === 'notification' ? { status: 'configured', configuration_available: true, configuration: notification } : initial.notification,
      bots: step === 'bots' ? { status: 'configured', configuration_available: true, configuration: bots } : initial.bots,
      next_step: step === 'notification' ? 'bots' : '', complete: step === 'bots' }
    const completed: OnboardingState = step === 'bots' ? configured : { ...configured, revision: configured.revision + 1, bots: { status: 'skipped', configuration_available: false }, next_step: '', complete: true }
    const confirm = (store: ReturnType<typeof useOnboardingStore>) => step === 'notification' ? store.configureNotification(notification) : store.configureBots(bots)
    let mode = 'lost', writes = 0, original = '', heldSignal: AbortSignal | undefined
    vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit) => {
      if (init.method === 'PUT') {
        writes++; original = new Headers(init.headers).get('X-Request-ID')!
        expect(listReferences('onboarding-instance', useSessionStore().session!.subject).find(r => r.request_id === original)?.status).toBe('pending')
        expect(JSON.parse(init.body as string)).toEqual({ step, action: 'configure', revision: initial.revision, configuration })
        if (mode === 'hold') { heldSignal = init.signal as AbortSignal; return new Promise<Response>(() => {}) }
        throw new Error('lost response')
      }
      if (url.includes('/operations/by-request/')) {
        if (mode === 'confirmed') return reply({ body: { ok: true, data: receipt(configured, { request_id: original, kind: 'onboarding.configure' }) } })
        if (mode === 'wrong') return reply({ body: { ok: true, data: receipt(completed, { request_id: original }) } })
        return reply({ status: 404, body: { ok: false, error: { code: 'not_found', message: 'missing' } } })
      }
      return reply({ body: { ok: true, data: mode === 'lost' || mode === 'hold' ? initial : completed } })
    }))
    let store = useOnboardingStore(); await store.load()
    const denied = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('denied') })
    expect(await confirm(store)).toBeNull(); expect(writes).toBe(0); denied.mockRestore()
    await store.load(); expect(await confirm(store)).toBeNull()
    expect(store.phase).toBe('blocked'); expect(writes).toBe(1)
    const nextPinia = createPinia(); setActivePinia(nextPinia)
    const session = useSessionStore()
    session.instanceId = 'onboarding-instance'; session.initialized = true
    session.session = { subject: 'admin', verification: 'verified', csrf_token: '2'.repeat(64), expires_at: new Date(Date.now()+3600000).toISOString() }
    api.csrf = session.session.csrf_token
    store = useOnboardingStore(); mode = 'wrong'
    expect(await store.load()).toBe(false); expect(store.state?.complete).toBe(true); expect(store.complete).toBe(false)
    expect(await confirm(store)).toBeNull(); expect(writes).toBe(1)
    mode = 'confirmed'; expect(await store.load()).toBe(true); expect(store.complete).toBe(true)
    expect(listReferences('onboarding-instance', 'admin').find(r => r.request_id === original)?.status).toBe('succeeded')
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain('channel_revision')
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toMatch(/bot_revision|binding_id|test_version/)
    session.session = { ...session.session!, subject: 'other' }; mode = 'hold'; await store.load()
    const held = confirm(store)
    await vi.waitFor(() => expect(heldSignal).toBeDefined())
    session.session = { ...session.session!, csrf_token: '3'.repeat(64) }
    expect(await held).toBeNull(); expect(heldSignal!.aborted).toBe(true); expect(store.state).toBeNull()
    expect(listReferences('onboarding-instance', 'other').at(-1)?.status).toBe('pending')
  })
})
