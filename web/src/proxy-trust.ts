import { api } from './api'
import { isObject } from './models'

export interface ProxyTrust {
  configured_cidrs: string[]
  configured_count: number
  trusted_requests: number
  untrusted_requests: number
  last_observed_at?: string
  last_trusted: boolean
  last_peer_in_cidr: boolean
  last_forwarded_scheme_count: number
}

const isCount = (value: unknown): value is number => Number.isSafeInteger(value) && Number(value) >= 0
const isDate = (value: unknown): value is string => typeof value === 'string' && Number.isFinite(Date.parse(value))

// Lenient reader: only fields the settings panel displays are required.
export function isProxyTrust(value: unknown): value is ProxyTrust {
  return isObject(value)
    && Array.isArray(value.configured_cidrs) && value.configured_cidrs.every(item => typeof item === 'string')
    && value.configured_cidrs.length <= 1000
    && isCount(value.configured_count) && value.configured_count === value.configured_cidrs.length
    && isCount(value.trusted_requests) && isCount(value.untrusted_requests)
    && (value.last_observed_at === undefined || isDate(value.last_observed_at))
    && typeof value.last_trusted === 'boolean' && typeof value.last_peer_in_cidr === 'boolean'
    && isCount(value.last_forwarded_scheme_count)
}

export function readProxyTrust(signal?: AbortSignal): Promise<ProxyTrust> {
  return api.request('proxy-trust', (value, status): value is ProxyTrust => status === 200 && isProxyTrust(value), { signal })
}
