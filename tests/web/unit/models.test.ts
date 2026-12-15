import { expect, it } from 'vitest'
import { isChallenge, isJob, isLogin, isOperation, isSession, isSetup } from '../../../web/src/models'

const date = '2099-01-01T00:00:00Z'
const session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: date }
const challenge = { challenge_id: 'b'.repeat(64), method: 'totp', expires_at: date }
const operation = { id: `op_${'a'.repeat(32)}`, request_id: 'b'.repeat(32), kind: 'tasks.bulk', resource_type: 'task', resource_id: null, intent_hash: 'c'.repeat(64), state: 'unknown', code: '', message: '', result: {}, version: 'd'.repeat(64), created_at: date, updated_at: date, events: [{ seq: 1, phase: 'prepare', state: 'prepared', code: '', message: '', created_at: date }] }
const job = { id: `job_${'e'.repeat(32)}`, kind: 'tasks.bulk', operation_id: operation.id, status: 'unknown', resource_type: 'task', resource_id: null, progress: null, result: {}, code: '', message: '', cancel_requested: false, version: 'f'.repeat(64), created_at: date, updated_at: date }

it('validates the actual Go setup, session and challenge contracts', () => {
  expect(isSetup({ required: true, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 })).toBe(true)
  expect(isSession(session)).toBe(true)
  expect(isChallenge(challenge)).toBe(true)
  expect(isSession({ ...session, verification: 'totp' })).toBe(false)
  expect(isSession({ ...session, csrf_token: 'bad' })).toBe(false)
  expect(isChallenge({ ...challenge, method: 'email' })).toBe(false)
  expect(isChallenge({ ...challenge, delivery_status: 'delivered' })).toBe(false)
  expect(isChallenge({ ...challenge, expires_at: 'not-a-date' })).toBe(false)
})

it('does not accept bearer secrets or ambiguous session/challenge responses', () => {
  expect(isLogin({ session })).toBe(true)
  expect(isLogin({ verification_required: true, challenge })).toBe(true)
  expect(isLogin({ session, session_token: 'private' })).toBe(false)
  expect(isLogin({ session, verification_required: true, challenge })).toBe(false)
  expect(isLogin({ verification_required: false, challenge })).toBe(false)
})

it('requires receipt identity, version, timestamps and ordered bounded events', () => {
  expect(isOperation(operation)).toBe(true)
  expect(isOperation({ ...operation, resource_type: 'environment', resource_id: 'K'.repeat(200) })).toBe(true)
  expect(isOperation({ ...operation, resource_type: 'environment', resource_id: 'K'.repeat(201) })).toBe(false)
  expect(isOperation({ ...operation, resource_id: 'K'.repeat(129) })).toBe(false)
  expect(isOperation({ ...operation, id: 'op_fake' })).toBe(false)
  expect(isOperation({ ...operation, request_id: 'not-original' })).toBe(false)
  expect(isOperation({ ...operation, version: 'old' })).toBe(false)
  expect(isOperation({ ...operation, state: 'complete' })).toBe(false)
  expect(isOperation({ ...operation, events: [{ ...operation.events[0], seq: 2 }] })).toBe(false)
  expect(isOperation({ ...operation, message: 'line\nsecret' })).toBe(false)
})

it('validates job snapshots rather than asserting TypeScript types', () => {
  expect(isJob(job)).toBe(true)
  expect(isJob({ ...job, resource_type: 'environment', resource_id: 'K'.repeat(200) })).toBe(true)
  expect(isJob({ ...job, resource_id: 'K'.repeat(129) })).toBe(false)
  expect(isJob({ ...job, status: 'queued' })).toBe(true)
  expect(isJob({ ...job, operation_id: 'op_invalid' })).toBe(false)
  expect(isJob({ ...job, cancel_requested: 'false' })).toBe(false)
  expect(isJob({ ...job, status: 'accepted' })).toBe(false)
})
