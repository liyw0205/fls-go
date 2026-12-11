import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import { api, ApiError, newRequestRef, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export type OnboardingStepName = 'notification' | 'bots'
export type OnboardingStepStatus = 'pending' | 'skipped' | 'not_required'

export interface OnboardingStep {
  status: OnboardingStepStatus
  configuration_available: false
}

export interface OnboardingState {
  revision: number
  notification: OnboardingStep
  bots: OnboardingStep
  next_step: '' | OnboardingStepName
  complete: boolean
}

export type OnboardingPhase = 'idle' | 'loading' | 'ready' | 'error' | 'blocked'

const stepStatuses: readonly string[] = ['pending', 'skipped', 'not_required']

export function isOnboardingStep(value: unknown): value is OnboardingStep {
  return isObject(value) && Object.keys(value).length === 2
    && Object.hasOwn(value, 'status') && Object.hasOwn(value, 'configuration_available')
    && stepStatuses.includes(String(value.status)) && value.configuration_available === false
}

// The server derives next_step/complete from the two step rows; the client never guesses.
export function derivedNextStep(value: Pick<OnboardingState, 'notification' | 'bots'>): '' | OnboardingStepName {
  if (value.notification.status === 'pending') return 'notification'
  if (value.bots.status === 'pending') return 'bots'
  return ''
}

export function isOnboardingState(value: unknown): value is OnboardingState {
  if (!isObject(value) || Object.keys(value).length !== 5) return false
  if (!Number.isSafeInteger(value.revision) || Number(value.revision) < 1) return false
  if (!isOnboardingStep(value.notification) || !isOnboardingStep(value.bots)) return false
  if (typeof value.complete !== 'boolean') return false
  const next = derivedNextStep({ notification: value.notification, bots: value.bots })
  return value.next_step === next && value.complete === (next === '')
}

const isStateResponse = (value: unknown, status: number): value is OnboardingState =>
  status === 200 && isOnboardingState(value)

// A receipt only counts when it is the original request, succeeded, and the targeted step is no longer pending.
export function onboardingFromOperation(value: unknown, status: number, reference: RequestRef, step: OnboardingStepName): OnboardingState | null {
  if (status !== 200 || !isOperation(value) || value.state !== 'succeeded') return null
  if (value.request_id !== reference.request_id || value.kind !== 'onboarding.skip') return null
  if (value.resource_type !== 'onboarding' || value.resource_id !== 'panel') return null
  if (!isObject(value.result) || Object.keys(value.result).length !== 1 || !isOnboardingState(value.result.onboarding)) return null
  const state = value.result.onboarding
  if (state[step].status === 'pending') return null
  return state
}

export async function readOnboarding(signal?: AbortSignal): Promise<OnboardingState> {
  return api.request('onboarding', isStateResponse, { signal })
}

export async function skipOnboardingStep(step: OnboardingStepName, revision: number, reference: RequestRef, signal?: AbortSignal): Promise<OnboardingState> {
  if (!Number.isSafeInteger(revision) || revision < 1) throw new ApiError('invalid_request')
  const value = await api.request('onboarding', (value, status): value is Operation =>
    onboardingFromOperation(value, status, reference, step) !== null, {
    method: 'PUT',
    body: { step, action: 'skip', revision },
    reference,
    signal,
  })
  const state = onboardingFromOperation(value, 200, reference, step)
  if (!state) throw new ApiError('unknown', undefined, reference)
  return state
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
  if (!(cause instanceof ApiError)) return '无法读取首次配置状态，请稍后重试。'
  if (cause.status === 404) return '当前服务版本没有首次配置接口，可以直接进入面板。'
  if (cause.status === 503) return '首次配置状态暂时无法读取，请稍后重新读取。'
  return cause.message
}

export const useOnboardingStore = defineStore('onboarding', () => {
  const state = ref<OnboardingState | null>(null)
  const phase = ref<OnboardingPhase>('idle')
  const error = ref('')
  const notice = ref('')
  const pendingStep = ref<OnboardingStepName | null>(null)
  const uncertain = ref<RequestRef | null>(null)
  let generation = 0

  const complete = computed(() => state.value?.complete === true)
  const nextStep = computed<OnboardingStepName | null>(() => state.value && state.value.next_step !== '' ? state.value.next_step : null)
  const busy = computed(() => pendingStep.value !== null)

  function reset(): void {
    generation++
    state.value = null
    phase.value = 'idle'
    error.value = ''
    notice.value = ''
    pendingStep.value = null
    uncertain.value = null
  }

  function adopt(next: OnboardingState): void {
    if (!state.value || next.revision >= state.value.revision) state.value = next
    phase.value = 'ready'
    error.value = ''
    pendingStep.value = null
    uncertain.value = null
  }

  async function load(): Promise<boolean> {
    const epoch = ++generation
    phase.value = 'loading'
    error.value = ''
    notice.value = ''
    pendingStep.value = null
    try {
      const next = await readOnboarding()
      if (epoch !== generation) return false
      // A stale response may never roll a skipped step back to pending.
      if (state.value && next.revision < state.value.revision) {
        phase.value = 'ready'
        return true
      }
      state.value = next
      phase.value = 'ready'
      uncertain.value = null
      return true
    } catch (cause) {
      if (epoch !== generation) return false
      if (cause instanceof ApiError && cause.kind === 'cancelled') return false
      phase.value = 'error'
      error.value = readFailure(cause)
      return false
    }
  }

  // Lost response: query the original receipt first, then read state. Never repeat the write automatically.
  async function recover(step: OnboardingStepName, reference: RequestRef, epoch: number): Promise<OnboardingState | null> {
    try {
      const receipt = await lookupOperation(reference.request_id)
      if (epoch !== generation) return null
      if (receipt) {
        const applied = onboardingFromOperation(receipt, 200, reference, step)
        if (applied) {
          adopt(applied)
          notice.value = '原请求已确认，跳过已生效。'
          return applied
        }
        const latest = await readOnboarding()
        if (epoch !== generation) return null
        if (!state.value || latest.revision >= state.value.revision) state.value = latest
        phase.value = 'ready'
        uncertain.value = null
        error.value = ''
        notice.value = '原请求未生效，已重新读取当前配置状态。'
        return null
      }
      const latest = await readOnboarding()
      if (epoch !== generation) return null
      if (!state.value || latest.revision >= state.value.revision) state.value = latest
      phase.value = 'ready'
      uncertain.value = null
      notice.value = '原请求没有记录，未写入跳过状态，可以重新跳过。'
      return null
    } catch {
      if (epoch !== generation) return null
      phase.value = 'blocked'
      error.value = '无法确认原请求结果，请重新读取状态，勿直接重复跳过。'
      return null
    }
  }

  async function skip(step: OnboardingStepName): Promise<OnboardingState | null> {
    const current = state.value
    if (!current || phase.value !== 'ready' || pendingStep.value || uncertain.value) return null
    if (current.next_step !== step || current[step].status !== 'pending') return null
    const reference = newRequestRef()
    const epoch = ++generation
    pendingStep.value = step
    error.value = ''
    notice.value = ''
    try {
      const next = await skipOnboardingStep(step, current.revision, reference)
      if (epoch !== generation) return null
      adopt(next)
      return next
    } catch (cause) {
      if (epoch !== generation) return null
      pendingStep.value = null
      if (cause instanceof ApiError && cause.kind === 'unknown') {
        uncertain.value = reference
        phase.value = 'blocked'
        error.value = '跳过结果未确认。请查询原请求，勿重复提交。'
        return await recover(step, reference, epoch)
      }
      if (cause instanceof ApiError && (cause.code === 'stale_version' || cause.code === 'maintenance_required' || cause.kind === 'busy')) {
        phase.value = 'blocked'
        error.value = cause.code === 'stale_version'
          ? '首次配置状态已变化，请重新读取后再操作。'
          : '服务暂时无法写入首次配置状态，请稍后重新读取。'
        return null
      }
      if (cause instanceof ApiError && cause.kind === 'invalid_request') {
        phase.value = 'blocked'
        error.value = '当前步骤已不是待处理状态，请重新读取后再操作。'
        return null
      }
      phase.value = 'error'
      error.value = cause instanceof ApiError ? cause.message : '跳过未完成，请重新读取状态后再试。'
      return null
    }
  }

  return { state, phase, error, notice, pendingStep, uncertain, complete, nextStep, busy, reset, load, skip }
})
