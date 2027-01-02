import { computed, ref, watch } from 'vue'
import { defineStore } from 'pinia'
import { api, ApiError, newRequestRef, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'
import { listReferences, saveReference, updateReference, type StoredReference } from './references'
import { useSessionStore } from './session'
import type { AvailableBot } from './bots'

export type OnboardingStepName = 'notification' | 'bots'
export type OnboardingStepStatus = 'pending' | 'skipped' | 'not_required' | 'configured'
export interface NotificationConfiguration {
  channel_id: string
  channel_revision: number
  delivery_id: string
  delivery_version: string
}
export interface BotConfiguration {
  kind: AvailableBot
  bot_revision: number
  binding_id: string
  test_id: string
  test_version: string
}
type Configuration = NotificationConfiguration | BotConfiguration
export interface OnboardingStep<T = NotificationConfiguration> {
  status: OnboardingStepStatus
  configuration_available: boolean
  configuration?: T
}
export interface OnboardingState {
  revision: number
  notification: OnboardingStep
  bots: OnboardingStep<BotConfiguration>
  next_step: '' | OnboardingStepName
  complete: boolean
}
export type OnboardingPhase = 'idle' | 'loading' | 'ready' | 'error' | 'blocked'
type Action = 'skip' | 'configure'
const statuses = ['pending', 'skipped', 'not_required', 'configured']
const terminal = new Set(['succeeded', 'failed', 'cancelled', 'rejected'])

export function isNotificationConfiguration(value: unknown): value is NotificationConfiguration {
  return isObject(value) && Object.keys(value).length === 4
    && typeof value.channel_id === 'string' && /^[A-Za-z0-9_-]{1,200}$/.test(value.channel_id)
    && Number.isSafeInteger(value.channel_revision) && Number(value.channel_revision) > 0
    && typeof value.delivery_id === 'string' && /^job_[a-f0-9]{32}$/.test(value.delivery_id)
    && typeof value.delivery_version === 'string' && /^[a-f0-9]{64}$/.test(value.delivery_version)
}
export function isBotConfiguration(value: unknown): value is BotConfiguration {
  return isObject(value) && Object.keys(value).length === 5
    && ['telegram', 'qq', 'onebot-v11'].includes(String(value.kind))
    && Number.isSafeInteger(value.bot_revision) && Number(value.bot_revision) > 0
    && typeof value.binding_id === 'string' && /^binding_[a-f0-9]{32}$/.test(value.binding_id)
    && typeof value.test_id === 'string' && /^job_[a-f0-9]{32}$/.test(value.test_id)
    && typeof value.test_version === 'string' && /^[a-f0-9]{64}$/.test(value.test_version)
}
function validStep(value: unknown, configuration: (value: unknown) => boolean): boolean {
  return isObject(value) && Object.keys(value).length === (value.status === 'configured' ? 3 : 2)
    && statuses.includes(String(value.status)) && typeof value.configuration_available === 'boolean'
    && (value.status === 'configured' ? configuration(value.configuration) : value.configuration === undefined)
}
export function isOnboardingStep(value: unknown): value is OnboardingStep {
  return validStep(value, isNotificationConfiguration)
}
function isBotStep(value: unknown): value is OnboardingStep<BotConfiguration> {
  return validStep(value, isBotConfiguration)
}
function isConfiguration(step: OnboardingStepName, value: unknown): value is Configuration {
  return step === 'notification' ? isNotificationConfiguration(value) : isBotConfiguration(value)
}
export function derivedNextStep(value: Pick<OnboardingState, 'notification' | 'bots'>): '' | OnboardingStepName {
  if (value.notification.status === 'pending') return 'notification'
  if (value.bots.status === 'pending') return 'bots'
  return ''
}
export function isOnboardingState(value: unknown): value is OnboardingState {
  if (!isObject(value) || Object.keys(value).length !== 5) return false
  if (!Number.isSafeInteger(value.revision) || Number(value.revision) < 1) return false
  if (!isOnboardingStep(value.notification) || !isBotStep(value.bots)) return false
  const next = derivedNextStep({ notification: value.notification, bots: value.bots })
  return typeof value.complete === 'boolean' && value.next_step === next && value.complete === (next === '')
}
const isStateResponse = (value: unknown, status: number): value is OnboardingState => status === 200 && isOnboardingState(value)

export function onboardingFromOperation(value: unknown, status: number, reference: RequestRef, step: OnboardingStepName, action: Action = 'skip'): OnboardingState | null {
  if (status !== 200 || !isOperation(value) || value.state !== 'succeeded'
    || value.request_id !== reference.request_id || value.kind !== `onboarding.${action}`
    || value.resource_type !== 'onboarding' || value.resource_id !== 'panel') return null
  if (!isObject(value.result) || Object.keys(value.result).length !== 1 || !isOnboardingState(value.result.onboarding)) return null
  const state = value.result.onboarding
  if (state[step].status !== (action === 'skip' ? 'skipped' : 'configured')) return null
  return state
}
export async function readOnboarding(signal?: AbortSignal): Promise<OnboardingState> {
  return api.request('onboarding', isStateResponse, { signal })
}
export async function skipOnboardingStep(step: OnboardingStepName, revision: number, reference: RequestRef, signal?: AbortSignal): Promise<OnboardingState> {
  return writeStep(step, 'skip', revision, reference, signal)
}
async function writeStep(step: OnboardingStepName, action: Action, revision: number, reference: RequestRef, signal?: AbortSignal, configuration?: Configuration): Promise<OnboardingState> {
  if (!Number.isSafeInteger(revision) || revision < 1 || action === 'configure' && !isConfiguration(step, configuration)) throw new ApiError('invalid_request')
  const value = await api.request('onboarding', (value, status): value is Operation => {
    const next = onboardingFromOperation(value, status, reference, step, action)
    return next !== null && (!configuration || Object.entries(configuration).every(([key, field]) => Object.entries(next[step].configuration ?? {}).some(([actualKey, actual]) => key === actualKey && field === actual)))
  }, { method: 'PUT', body: { step, action, revision, ...(configuration ? { configuration } : {}) }, reference, signal })
  return onboardingFromOperation(value, 200, reference, step, action)!
}
export async function lookupOperation(requestId: string, signal?: AbortSignal): Promise<Operation | null> {
  if (!/^[0-9a-f]{32}$/.test(requestId)) throw new ApiError('invalid_request')
  try {
    return await api.request(`operations/by-request/${requestId}`, (value, status): value is Operation => status === 200 && isOperation(value), { signal })
  } catch (cause) {
    if (cause instanceof ApiError && cause.kind === 'not_found') return null
    throw cause
  }
}
function readFailure(cause: unknown): string {
  if (!(cause instanceof ApiError)) return '无法加载首次配置状态，请稍后重试。'
  if (cause.status === 404) return '当前服务不支持在网页上完成首次配置，可以直接进入面板。'
  if (cause.status === 503) return '暂时无法加载首次配置状态，请稍后重试。'
  return cause.message
}

export const useOnboardingStore = defineStore('onboarding', () => {
  const session = useSessionStore()
  const state = ref<OnboardingState | null>(null)
  const phase = ref<OnboardingPhase>('idle')
  const missingApi = ref(false)
  const error = ref(''), notice = ref('')
  const pendingStep = ref<OnboardingStepName | null>(null)
  const uncertain = ref<StoredReference | null>(null)
  let generation = 0, controller: AbortController | null = null
  const scope = () => session.instanceId && session.session && session.authenticated ? { instance: session.instanceId, session: session.session } : null
  type Scope = NonNullable<ReturnType<typeof scope>>
  const same = (s: Scope, epoch: number) => epoch === generation && session.instanceId === s.instance && session.session === s.session && session.authenticated
  const complete = computed(() => state.value?.complete === true && phase.value === 'ready' && !uncertain.value)
  const nextStep = computed<OnboardingStepName | null>(() => state.value?.next_step || null)
  const busy = computed(() => pendingStep.value !== null)

  function reset(): void {
    generation++; controller?.abort(); controller = null
    state.value = null; phase.value = 'idle'; missingApi.value = false; error.value = ''; notice.value = ''; pendingStep.value = null; uncertain.value = null
  }
  watch([() => session.instanceId, () => session.session], reset, { flush: 'sync' })
  function sync(s: Scope): void {
    uncertain.value = listReferences(s.instance, s.session.subject).filter(ref => ref.target?.startsWith('onboarding.') && !terminal.has(ref.status ?? 'unknown')).at(-1) ?? null
  }
  function adopt(next: OnboardingState): void {
    if (!state.value || next.revision >= state.value.revision) state.value = next
  }
  function record(s: Scope, reference: StoredReference, patch: Partial<StoredReference>): void {
    updateReference(s.instance, s.session.subject, reference.request_id, patch)
    sync(s)
  }
  async function recover(s: Scope, epoch: number, reference: StoredReference, signal: AbortSignal): Promise<OnboardingState | null> {
    const match = /^onboarding\.(skip|configure)\.(notification|bots)$/.exec(reference.target ?? '')
    if (!match) throw new ApiError('unknown')
    const action = match[1] as Action, step = match[2] as OnboardingStepName
    const receipt = await lookupOperation(reference.request_id, signal)
    if (!same(s, epoch)) return null
    const applied = onboardingFromOperation(receipt, 200, reference, step, action)
    if (applied) {
      record(s, reference, { status: 'succeeded', operation_id: receipt!.id })
      adopt(applied); notice.value = '上次操作已完成，首次配置已保存。'
      return applied
    }
    if (receipt && receipt.request_id === reference.request_id && receipt.kind === `onboarding.${action}`
      && receipt.resource_type === 'onboarding' && receipt.resource_id === 'panel' && ['failed', 'cancelled', 'rejected'].includes(receipt.state)) {
      record(s, reference, { status: receipt.state, operation_id: receipt.id })
      notice.value = '上次操作已结束，但没有完成，请确认后重试。'
    } else {
      record(s, reference, { status: receipt ? 'unknown' : 'not_found' })
    }
    return null
  }
  async function load(): Promise<boolean> {
    if (busy.value) return false
    const s = scope(); if (!s) { reset(); return false }
    controller?.abort(); controller = new AbortController()
    const signal = controller.signal, epoch = ++generation
    phase.value = 'loading'; missingApi.value = false; error.value = ''; notice.value = ''
    try {
      try { sync(s) }
      catch (cause) { phase.value = 'blocked'; error.value = cause instanceof Error ? cause.message : '无法加载操作记录。'; return false }
      if (uncertain.value) await recover(s, epoch, uncertain.value, signal)
      if (!same(s, epoch)) return false
      const next = await readOnboarding(signal)
      if (!same(s, epoch)) return false
      adopt(next); sync(s)
      phase.value = uncertain.value ? 'blocked' : 'ready'
      if (uncertain.value) error.value = '上次操作的结果仍未确认，请先查看操作记录，不要重复操作。'
      return !uncertain.value
    } catch (cause) {
      if (!same(s, epoch)) return false
      missingApi.value = cause instanceof ApiError && cause.status === 404
      phase.value = uncertain.value ? 'blocked' : 'error'; error.value = readFailure(cause)
      return false
    }
  }
  async function perform(step: OnboardingStepName, action: Action, configuration?: Configuration): Promise<OnboardingState | null> {
    const s = scope(), current = state.value
    if (!s || !current || phase.value !== 'ready' || busy.value) return null
    try { sync(s) } catch (cause) { phase.value = 'blocked'; error.value = readFailure(cause); return null }
    if (uncertain.value || current.next_step !== step || current[step].status !== 'pending') return null
    if (action === 'configure' && (!current[step].configuration_available || !isConfiguration(step, configuration))) return null
    const reference: StoredReference = { ...newRequestRef(), target: `onboarding.${action}.${step}`, status: 'pending' }
    try { saveReference(s.instance, s.session.subject, reference) }
    catch (cause) { phase.value = 'blocked'; error.value = cause instanceof Error ? cause.message : '无法保存操作记录。'; return null }
    controller?.abort(); controller = new AbortController()
    const signal = controller.signal, epoch = ++generation
    pendingStep.value = step; uncertain.value = reference; error.value = ''; notice.value = ''
    try {
      const next = await writeStep(step, action, current.revision, reference, signal, configuration)
      if (!same(s, epoch)) return null
      record(s, reference, { status: 'succeeded' }); adopt(next)
      phase.value = uncertain.value ? 'blocked' : 'ready'
      return next
    } catch (cause) {
      if (!same(s, epoch)) return null
      if (cause instanceof ApiError && ['invalid_request', 'forbidden', 'not_found', 'conflict'].includes(cause.kind)) {
        try { record(s, reference, { status: 'rejected' }) }
        catch (storageCause) { phase.value = 'blocked'; error.value = readFailure(storageCause); return null }
        phase.value = 'blocked'
        error.value = '配置、通知渠道、机器人绑定或检测信息已变化或无效，请刷新后重试。'
        return null
      }
      phase.value = 'blocked'; error.value = '结果尚未确认，请先查看操作记录，不要重复操作。'
      try {
        const applied = await recover(s, epoch, reference, signal)
        if (!same(s, epoch)) return null
        phase.value = uncertain.value ? 'blocked' : 'ready'
        if (!uncertain.value) error.value = ''
        return applied
      } catch { return null }
    } finally { if (same(s, epoch)) pendingStep.value = null }
  }
  const skip = (step: OnboardingStepName) => perform(step, 'skip')
  const configureNotification = (configuration: NotificationConfiguration) => perform('notification', 'configure', configuration)
  const configureBots = (configuration: BotConfiguration) => perform('bots', 'configure', configuration)
  return { state, phase, missingApi, error, notice, pendingStep, uncertain, complete, nextStep, busy, reset, load, skip, configureNotification, configureBots }
})
