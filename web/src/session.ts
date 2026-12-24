import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import { api, ApiError } from './api'
import {
  isAccountCredentials, isLogin, isObject, isSession, isSetup, isSetupInitialized,
  type AccountCredentials, type Challenge, type LoginResult, type Session, type Setup,
} from './models'

export type SessionStatus = 'idle' | 'loading' | 'ready' | 'anonymous' | 'challenge' | 'error'
export type SetupOutcome = 'initialized' | 'confirmed' | 'not_confirmed'
const isInstance = (value: unknown, status: number): value is { status: 'ok'; instance_id: string } => status === 200 && isObject(value) && value.status === 'ok' && typeof value.instance_id === 'string' && /^[A-Za-z0-9_-]{1,128}$/.test(value.instance_id)
const isSetupResponse = (value: unknown, status: number): value is Setup => status === 200 && isSetup(value)
const isSessionResponse = (value: unknown, status: number): value is Session => status === 200 && isSession(value)
const isRevoked = (value: unknown, status: number): value is { revoked: true } => status === 200 && isObject(value) && value.revoked === true
const isLoginResponse = (value: unknown, status: number): value is LoginResult => isLogin(value) && (status === 200 && 'session' in value || status === 202 && 'challenge' in value)
const safeError = (error: unknown) => error instanceof ApiError
  ? error.code === 'login_locked' && error.retryAfter ? `登录失败次数过多，请在 ${error.retryAfter} 秒后重试。` : error.message
  : '无法完成登录验证，请稍后检查服务。'

export const useSessionStore = defineStore('session', () => {
  const session = ref<Session | null>(null)
  const setup = ref<Setup | null>(null)
  const challenge = ref<Challenge | null>(null)
  const status = ref<SessionStatus>('idle')
  const error = ref<string | null>(null)
  const instanceId = ref<string | null>(null)
  const initialized = ref(false)
  const setupUncertain = ref(false)
  const authenticated = computed(() => session.value !== null && Date.parse(session.value.expires_at) > Date.now())
  let generation = 0
  let activeLogins = 0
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
    // Ignore stray 401s from anonymous prefetch/other views while a login is in progress;
    // the login request itself owns the outcome of the session transition.
    if (activeLogins > 0) return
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
      session.value = { subject: result.session.subject, verification: result.session.verification, csrf_token: result.session.csrf_token, expires_at: result.session.expires_at, ...(result.session.must_change_password !== undefined ? { must_change_password: result.session.must_change_password } : {}) }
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

  function migrationRequired(cause: unknown): boolean {
    return cause instanceof ApiError && (cause.code === 'credentials_migration_required' || cause.code === 'credentials_version_unsupported')
  }

  async function readSetup(epoch?: number): Promise<Setup> {
    const value = await api.request('auth/setup', isSetupResponse)
    if (epoch !== undefined) current(epoch)
    setup.value = {
      required: value.required,
      bootstrap_ready: false,
      credentials_version: value.credentials_version,
      migration_required: value.migration_required,
      flow_version: 2,
    }
    return { ...setup.value }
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
        const value = await readSetup(epoch)
        initialized.value = true
        if (value.required || value.migration_required) { status.value = 'anonymous'; return }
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

  async function login(username: string, password: string, remember = false): Promise<void> {
    const credentials: AccountCredentials = { username, password }
    if (!isAccountCredentials(credentials)) throw new ApiError('invalid_request')
    activeLogins++
    const epoch = begin()
    challenge.value = null
    try {
      const result = await api.request('auth/login', isLoginResponse, { method: 'POST', body: { ...credentials, remember, mode: 'cookie' } })
      await settleLogin(epoch, result)
    } catch (cause) {
      if (epoch === generation && migrationRequired(cause)) {
        error.value = '当前服务还在使用旧版账户，请先在本机完成账户迁移再登录。'
        status.value = 'error'
        try { await readSetup(epoch) } catch { /* Keep the explicit migration state if the refresh is unavailable. */ }
        throw cause instanceof ApiError ? cause : new ApiError('read_error')
      }
      failed(epoch, cause)
    } finally {
      activeLogins = Math.max(0, activeLogins - 1)
    }
  }

  // Setup has no idempotency receipt. A lost response is resolved by reading state, never by resubmitting.
  async function setupAdmin(credentials: AccountCredentials): Promise<SetupOutcome> {
    if (!isAccountCredentials(credentials) || status.value === 'loading' || setupUncertain.value) throw new ApiError('invalid_request')
    const epoch = begin()
    challenge.value = null
    setupUncertain.value = true
    try {
      await api.request('auth/setup', isSetupInitialized, {
        method: 'POST',
        body: { username: credentials.username, password: credentials.password },
      })
      current(epoch)
      setup.value = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
      setupUncertain.value = false
      status.value = 'anonymous'
      return 'initialized'
    } catch (cause) {
      if (epoch !== generation) throw cause instanceof ApiError ? cause : new ApiError('read_error')
      setupUncertain.value = true
      if (cause instanceof ApiError && cause.code === 'already_initialized') {
        try {
          const latest = await readSetup(epoch)
          if (!latest.required && !latest.migration_required) {
            error.value = '账户已创建，请直接登录。'
            status.value = 'anonymous'
            setupUncertain.value = false
            return 'confirmed'
          }
        } catch { current(epoch) }
      }
      if (cause instanceof ApiError && cause.kind === 'forbidden' && cause.code === 'local_setup_required') {
        error.value = '只能在运行本服务的电脑上创建账户。请在这台电脑上打开管理页。'
        status.value = 'error'
        setupUncertain.value = false
        throw cause
      }
      if (cause instanceof ApiError && (cause.kind === 'read_error' || cause.kind === 'unknown' || cause.status === undefined)) {
        try {
          const latest = await readSetup(epoch)
          if (!latest.required && !latest.migration_required) {
            error.value = '账户可能已创建，但系统没有确认成功。请直接登录，不要重复创建。'
            status.value = 'anonymous'
            setupUncertain.value = false
            return 'confirmed'
          }
          error.value = '无法确认账户是否创建成功，服务仍显示未初始化。请先刷新状态，不要重复创建。'
        } catch {
          current(epoch)
          error.value = '无法确认账户是否创建成功，也无法加载初始化状态。请先刷新状态，不要重复创建。'
        }
        status.value = 'error'
        throw cause
      }
      if (cause instanceof ApiError && cause.status !== undefined && cause.status < 500) setupUncertain.value = false
      failed(epoch, cause)
    }
  }

  async function refreshSetup(): Promise<void> {
    if (status.value === 'loading') return
    const epoch = begin()
    challenge.value = null
    try {
      const value = await readSetup(epoch)
      setupUncertain.value = false
      initialized.value = true
      status.value = 'anonymous'
      if (!value.required && !value.migration_required) error.value = '账户状态已确认，请登录。'
    } catch (cause) { failed(epoch, cause) }
  }

  function activeChallenge(): Challenge {
    if (!challenge.value || Date.parse(challenge.value.expires_at) <= Date.now()) {
      clear()
      error.value = '本次身份验证已过期，请重新登录。'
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
      error.value = value.delivery_status === 'unknown' ? '无法确认验证码是否已发送，请不要重复发送。' : '当前不能重新发送验证码。'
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
        if (epoch === generation) error.value = '本地登录状态已清除，但还不确定是否已退出登录，请重新检查。'
        throw cause instanceof ApiError ? cause : new ApiError('read_error')
      }
    })().finally(() => { loggingOut = null })
    return loggingOut
  }

  return { session, setup, challenge, status, error, instanceId, initialized, setupUncertain, authenticated, initialize, login, setupAdmin, refreshSetup, verify, resend, logout, clear }
})
