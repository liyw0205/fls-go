import { api, type RequestRef } from './api'
import { isObject } from './models'

export interface LLMSettings {
  revision: number
  base_url: string
  model: string
  key_set: boolean
  configured: boolean
  persona?: string
}

export interface LLMInput {
  revision: number
  base_url: string
  model: string
  api_key: { mode: 'keep' | 'replace' | 'clear'; value?: string }
  persona?: string
}

const integer = (value: unknown, min = 0) => Number.isSafeInteger(value) && Number(value) >= min
const clean = (value: unknown, max: number) => typeof value === 'string' && value.length <= max && !/[\u0000-\u001f\u007f]/.test(value)

export function isLLMSettings(value: unknown): value is LLMSettings {
  return isObject(value) && (Object.keys(value).length === 5 || Object.keys(value).length === 6 && typeof value.persona === 'string')
    && integer(value.revision, 1) && clean(value.base_url, 2048) && clean(value.model, 300)
    && typeof value.key_set === 'boolean' && typeof value.configured === 'boolean'
}

export function readLLM(signal?: AbortSignal): Promise<LLMSettings> {
  return api.request('bot-llm', (value, status): value is LLMSettings => status === 200 && isLLMSettings(value), { signal })
}

export function writeLLM(input: LLMInput, reference: RequestRef, signal?: AbortSignal): Promise<LLMSettings> {
  return api.request('bot-llm', (value, status): value is LLMSettings => {
    if (status !== 200 || !isLLMSettings(value)) return false
    if (value.revision !== input.revision + 1) return false
    return true
  }, { method: 'PUT', body: input, reference, signal })
}

export function fetchLLMModels(baseURL: string, apiKey: string, reference: RequestRef, signal?: AbortSignal): Promise<string[]> {
  return api.request('bot-llm/models', (value, status): value is { models: string[] } => status === 200 && isObject(value) && Object.keys(value).length === 1
    && Array.isArray(value.models) && value.models.length <= 1000 && value.models.every(item => typeof item === 'string' && item.length > 0 && item.length <= 300),
  { method: 'POST', body: { base_url: baseURL, api_key: apiKey }, reference, signal, timeout: 30000 }).then(result => result.models)
}
