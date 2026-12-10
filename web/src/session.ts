import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import { api, ApiError } from './api'
import { isLogin, isObject, isSession, isSetup, type Challenge, type LoginResult, type Session, type Setup } from './models'

export type SessionStatus = 'idle' | 'loading' | 'ready' | 'anonymous' | 'challenge' | 'error'
const isInstance = (value: unknown, status: number): value is { status: 'ok'; instance_id: string } => status === 200 && isObject(value) && value.status === 'ok' && typeof value.instance_id === 'string' && /^[A-Za-z0-9_-]{1,128}$/.test(value.instance_id)
const isSetupResponse = (value: unknown, status: number): value is Setup => status === 200 && isSetup(value)
const isSessionResponse = (value: unknown, status: number): value is Session => status === 200 && isSession(value)
const isInitialized = (value: unknown, status: number): value is { initialized: true } => status === 201 && isObject(value) && value.initialized === true
const isRevoked = (value: unknown, status: number): value is { revoked: true } => status === 200 && isObject(value) && value.revoked === true
const isLoginResponse = (value: unknown, status: number): value is LoginResult => isLogin(value) && (status === 200 && 'session' in value || status === 202 && 'challenge' in value)
const safeError = (error: unknown) => error instanceof ApiError ? error.message : '无法完成认证操作，请稍后检查服务。'

export const useSessionStore = defineStore('session', () => {
  const session = ref<Session | null>(null)
  const setup = ref<Setup | null>(null)
  const challenge = ref<Challenge | null>(null)
  const status = ref<SessionStatus>('idle')
  const error = ref<string | null>(null)
  const instanceId = ref<string | null>(null)
  const initialized = ref(false)
  const authenticated = computed(() => session.value !== null && Date.parse(session.value.expires_at) > Date.now())
  let generation = 0
  let initializing: Promise<void> | null = null
  let loggingOut: Promise<void> | null = null
  let expiry: ReturnType<typeof setTimeout> | undefined

  function clear(): void {
    generation++
    api.invalidateSession()
    clearTimeout(expiry)
    session.value = null
    challenge.value = null
    error.value = null
    status.value = 'anonymous'
  }

  api.onUnauthorized = () => {
    clear()
    error.value = new ApiError('unauthenticated').message
  }

  function begin(): number {
    generation++
    api.invalidateSession()
    clearTimeout(expiry)
    session.value = null
    error.value = null
    status.value = 'loading'
    return generation
  }

  function current(epoch: number): void {
    if (epoch !== generation) throw new ApiError('cancelled')
  }

  function applyLogin(epoch: number, result: LoginResult): void {
    current(epoch)
    if ('session' in result) {
      if (Date.parse(result.session.expires_at) <= Date.now()) throw new ApiError('unauthenticated')
      // Copy only contracted fields; unexpected response secrets are not retained.
      session.value = { subject: result.session.subject, verification: result.session.verification, csrf_token: result.session.csrf_token, expires_at: result.session.expires_at }
      api.csrf = session.value.csrf_token
      challenge.value = null
      status.value = 'ready'
      function scheduleExpiry(): void {
        if (epoch !== generation || !session.value) return
        const remaining = Date.parse(session.value.expires_at) - Date.now()
        if (remaining <= 0) {
          clear()
          error.value = new ApiError('unauthenticated').message
        } else expiry = setTimeout(scheduleExpiry, Math.min(remaining, 2147483647))
      }
      scheduleExpiry()
    } else {
      const value = result.challenge
      challenge.value = { challenge_id: value.challenge_id, method: value.method, expires_at: value.expires_at, ...(value.delivery_status ? { delivery_status: value.delivery_status } : {}), ...(value.resend_at ? { resend_at: value.resend_at } : {}) }
      status.value = 'challenge'
    }
  }

  async function settleLogin(epoch: number, result: LoginResult): Promise<void> {
    if (epoch === generation) {
      applyLogin(epoch, result)
      return
    }
    if ('session' in result) {
      try {
        await api.request('auth/logout', isRevoked, { method: 'POST', csrf: result.session.csrf_token, body: {} })
      } catch {
        // Never revive a session after its initiating view or generation was abandoned.
      }
    }
    throw new ApiError('cancelled')
  }

  function failed(epoch: number, cause: unknown): never {
    if (epoch === generation) {
      error.value = safeError(cause)
      status.value = challenge.value ? 'challenge' : 'error'
    }
    throw cause instanceof ApiError ? cause : new ApiError('read_error')
  }

  function initialize(): Promise<void> {
    if (initializing) return initializing
    const epoch = begin()
    challenge.value = null
    initializing = (async () => {
      try {
        const health = await api.request('health', isInstance)
        current(epoch)
        instanceId.value = health.instance_id
        const value = await api.request('auth/setup', isSetupResponse)
        current(epoch)
        setup.value = { required: value.required, bootstrap_ready: value.bootstrap_ready }
        initialized.value = true
        if (value.required) { status.value = 'anonymous'; return }
        try {
          const value = await api.request('auth/session', isSessionResponse)
          applyLogin(epoch, { session: value })
        } catch (cause) {
          if (cause instanceof ApiError && cause.kind === 'unauthenticated') {
            if (status.value === 'anonymous' && session.value === null && challenge.value === null && error.value === new ApiError('unauthenticated').message) error.value = null
            return
          }
          throw cause
        }
      } catch (cause) { failed(epoch, cause) }
    })().finally(() => { initializing = null })
    return initializing
  }

  async function login(adminToken: string, remember = false): Promise<void> {
    const epoch = begin()
    challenge.value = null
    try {
      const result = await api.request('auth/login', isLoginResponse, { method: 'POST', body: { admin_token: adminToken, remember, mode: 'cookie' } })
      await settleLogin(epoch, result)
    } catch (cause) { failed(epoch, cause) }
  }

  async function setupAdmin(bootstrapToken: string, adminToken: string): Promise<void> {
    const epoch = begin()
    challenge.value = null
    try {
      await api.request('auth/setup', isInitialized, { method: 'POST', body: { bootstrap_token: bootstrapToken, admin_token: adminToken } })
      current(epoch)
      setup.value = { required: false, bootstrap_ready: false }
      status.value = 'anonymous'
    } catch (cause) { failed(epoch, cause) }
  }

  function activeChallenge(): Challenge {
    if (!challenge.value || Date.parse(challenge.value.expires_at) <= Date.now()) {
      clear()
      error.value = '验证挑战已失效，请重新登录。'
      throw new ApiError('unauthenticated')
    }
    return { ...challenge.value }
  }

  async function verify(code: string): Promise<void> {
    const value = activeChallenge()
    const epoch = begin()
    try {
      const result = await api.request('auth/verify', isLoginResponse, { method: 'POST', body: { challenge_id: value.challenge_id, code } })
      await settleLogin(epoch, result)
    } catch (cause) { failed(epoch, cause) }
  }

  async function resend(): Promise<void> {
    const value = activeChallenge()
    if (value.method !== 'notification' || value.delivery_status === 'unknown' || value.delivery_status === 'sending' || value.resend_at && Date.parse(value.resend_at) > Date.now()) {
      error.value = value.delivery_status === 'unknown' ? '验证码投递结果未知，请勿重新发送。' : '当前不能重新发送验证码。'
      throw new ApiError('conflict')
    }
    const epoch = begin()
    try {
      const result = await api.request('auth/resend-code', isLoginResponse, { method: 'POST', body: { challenge_id: value.challenge_id } })
      applyLogin(epoch, result)
    } catch (cause) {
      if (epoch === generation && cause instanceof ApiError && cause.retryAfter) challenge.value = { ...value, resend_at: new Date(Date.now() + cause.retryAfter * 1000).toISOString() }
      // Lost send responses are not retried; the challenge stays explicitly uncertain.
      if (epoch === generation && cause instanceof ApiError && (cause.kind === 'read_error' || cause.status === 503)) challenge.value = { ...value, delivery_status: 'unknown' }
      failed(epoch, cause)
    }
  }

  function logout(): Promise<void> {
    if (loggingOut) return loggingOut
    const csrf = api.csrf
    const hadSession = session.value !== null
    clear()
    const epoch = generation
    if (!hadSession || !csrf) return Promise.resolve()
    loggingOut = (async () => {
      try { await api.request('auth/logout', isRevoked, { method: 'POST', csrf, body: {} }) }
      catch (cause) {
        if (cause instanceof ApiError && cause.kind === 'unauthenticated') {
          if (status.value === 'anonymous' && error.value === new ApiError('unauthenticated').message) error.value = null
          return
        }
        if (epoch === generation) error.value = '本地会话已清除，但未确认服务端注销，请重新检查。'
        throw cause instanceof ApiError ? cause : new ApiError('read_error')
      }
    })().finally(() => { loggingOut = null })
    return loggingOut
  }

  return { session, setup, challenge, status, error, instanceId, initialized, authenticated, initialize, login, setupAdmin, verify, resend, logout, clear }
})
