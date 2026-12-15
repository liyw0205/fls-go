import { api } from './api'
import { isChallenge, isObject, type Challenge } from './models'

export interface AuthState {
  username: string
  credentials_version: 1 | 2
  revision: number
  totp_enabled: boolean
  notification_configured: boolean
  notification_enabled: boolean
}

export interface TOTPEnrollment {
  enrollment_id: string
  secret: string
  uri: string
  expires_at: string
}

export interface NotificationEnrollment {
  verification_required: true
  challenge: Challenge
}

export interface TelegramAuthConfig {
  api_base: string
  chat_id: string
  bot_token: string
}

const isDate = (value: unknown): value is string => typeof value === 'string' && Number.isFinite(Date.parse(value))
const isAuthState = (value: unknown): value is AuthState => isObject(value) && Object.keys(value).length === 6
  && typeof value.username === 'string' && value.username.length <= 32
  && (value.credentials_version === 1 || value.credentials_version === 2)
  && Number.isSafeInteger(value.revision) && Number(value.revision) >= 1
  && typeof value.totp_enabled === 'boolean' && typeof value.notification_configured === 'boolean'
  && typeof value.notification_enabled === 'boolean'
const isTOTPEnrollment = (value: unknown): value is TOTPEnrollment => isObject(value) && Object.keys(value).length === 4
  && typeof value.enrollment_id === 'string' && /^[0-9a-f]{64}$/.test(value.enrollment_id)
  && typeof value.secret === 'string' && /^[A-Z2-7]{32,64}$/.test(value.secret)
  && typeof value.uri === 'string' && value.uri.startsWith('otpauth://totp/') && value.uri.length <= 2048
  && isDate(value.expires_at)
const isNotificationEnrollment = (value: unknown): value is NotificationEnrollment => isObject(value)
  && Object.keys(value).length === 2 && value.verification_required === true
  && isChallenge(value.challenge) && value.challenge.method === 'notification'
const isRevoked = (value: unknown): value is { revoked: true } => isObject(value) && Object.keys(value).length === 1 && value.revoked === true

export function readAuthState(signal?: AbortSignal): Promise<AuthState> {
  return api.request('settings/auth', (value, status): value is AuthState => status === 200 && isAuthState(value), { signal })
}

export function rotatePassword(input: { current_password: string; new_password: string; revision: number; code?: string }): Promise<{ revoked: true }> {
  return api.request('settings/password', (value, status): value is { revoked: true } => status === 200 && isRevoked(value), { method: 'POST', body: input })
}

export function enrollTOTP(input: { current_password: string; revision: number }): Promise<TOTPEnrollment> {
  return api.request('settings/totp/enrollment', (value, status): value is TOTPEnrollment => status === 201 && isTOTPEnrollment(value), { method: 'POST', body: input })
}

export function confirmTOTP(input: { enrollment_id: string; code: string }): Promise<{ revoked: true }> {
  return api.request('settings/totp/confirm', (value, status): value is { revoked: true } => status === 200 && isRevoked(value), { method: 'POST', body: input })
}

export function disableTOTP(input: { current_password: string; revision: number; code: string }): Promise<{ revoked: true }> {
  return api.request('settings/totp/disable', (value, status): value is { revoked: true } => status === 200 && isRevoked(value), { method: 'POST', body: input })
}

export function configureNotification(input: { current_password: string; revision: number; code?: string; telegram: TelegramAuthConfig }): Promise<{ revoked: true }> {
  return api.request('settings/auth/notification', (value, status): value is { revoked: true } => status === 200 && isRevoked(value), { method: 'PUT', body: input })
}

export function enrollNotification(input: { current_password: string; revision: number }): Promise<NotificationEnrollment> {
  return api.request('settings/auth/notification/enrollment', (value, status): value is NotificationEnrollment => status === 202 && isNotificationEnrollment(value), { method: 'POST', body: input })
}

export function confirmNotification(input: { challenge_id: string; code: string }): Promise<{ revoked: true }> {
  return api.request('settings/auth/notification/confirm', (value, status): value is { revoked: true } => status === 200 && isRevoked(value), { method: 'POST', body: input })
}

export function disableNotification(input: { current_password: string; revision: number }): Promise<{ revoked: true }> {
  return api.request('settings/auth/notification/disable', (value, status): value is { revoked: true } => status === 200 && isRevoked(value), { method: 'POST', body: input })
}
