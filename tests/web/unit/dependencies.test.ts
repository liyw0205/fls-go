import { afterEach, expect, it, vi } from 'vitest'
import { getChrootEnv, listRuntimes, prepareChrootEnv, validPackageRequirement } from '../../../web/src/dependencies'
import { readPanelAccess } from '../../../web/src/panel-access'
import { linuxRuntimes, missingPython } from '../fixtures/runtime-fixture'
import { jobFixture, operationFixture } from '../fixtures/operation-fixture'

const ok = (data: unknown) => Response.json({ ok: true, data })
afterEach(() => vi.unstubAllGlobals())

it.each([
  'requests',
  'requests[socks]>=2,<3',
  'package_name==1.2.3',
  'example.pkg~=4.1',
])('accepts a supported package requirement: %s', value => {
  expect(validPackageRequirement(value)).toBe(true)
})

it.each([
  '',
  '-option',
  'requests; import os',
  'requests @ https://example.test/archive.whl',
  'requests[unsafe extra]',
  `${'a'.repeat(129)}>=1`,
])('rejects an invalid or executable package requirement: %s', value => {
  expect(validPackageRequirement(value)).toBe(false)
})

it('reads both older and expanded backend runtime information without using the browser platform', async () => {
  const { reason: _reason, ...legacyItem } = missingPython
  const fetcher = vi.fn().mockResolvedValueOnce(ok({ items: [legacyItem] })).mockResolvedValueOnce(ok({
    platform: 'linux', items: linuxRuntimes.items.map(item => ({ ...item, future: true })), future: true,
  }))
  vi.stubGlobal('fetch', fetcher)
  await expect(listRuntimes()).resolves.toEqual({ items: [legacyItem] })
  await expect(listRuntimes()).resolves.toMatchObject(linuxRuntimes)
  expect(fetcher.mock.calls.map(call => call[0])).toEqual(['/api/v1/runners', '/api/v1/runners'])
})

it('does not confuse a custom bind address with a host browser address', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ access: { scope: 'custom', port: 5700, local_url: 'http://127.0.0.1:5700' } }))
    .mockResolvedValueOnce(ok({ access: { scope: 'network', port: 5701, local_url: 'http://127.0.0.1:5701' } }))
    .mockResolvedValueOnce(ok({ os_name: 'Linux' })))
  await expect(readPanelAccess()).resolves.toMatchObject({ scope: 'custom', port: 5700, local_url: undefined })
  await expect(readPanelAccess()).resolves.toMatchObject({ scope: 'network', port: 5701, local_url: 'http://127.0.0.1:5701' })
  await expect(readPanelAccess()).resolves.toBeNull()
})

const chrootReference = { request_id: 'e'.repeat(32), idempotency_key: '1'.repeat(32) }

it('reads the chroot runtime environment status and tolerates future fields', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ configured: true, ready: false, state: 'absent', module_available: true, needs_rebuild: false, future: 'value' })))
  await expect(getChrootEnv()).resolves.toMatchObject({ configured: true, state: 'absent', module_available: true })
})

it('rejects malformed chroot status payloads instead of guessing', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ configured: 'yes', ready: false, state: 'absent' })))
  await expect(getChrootEnv()).rejects.toBeTruthy()
})

it('submits a chroot prepare job and validates the operation receipt', async () => {
  const job = jobFixture({ kind: 'chrootenv.prepare', resource_type: 'chroot_env', status: 'queued' })
  const operation = operationFixture({ kind: 'chrootenv.prepare', resource_type: 'chroot_env', resource_id: job.id, id: job.operation_id, request_id: chrootReference.request_id, state: 'accepted' })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ ok: true, request_id: chrootReference.request_id, data: { operation, job } }, { status: 202 })))
  await expect(prepareChrootEnv('install', chrootReference)).resolves.toMatchObject({ job: { kind: 'chrootenv.prepare' } })
})

it('refuses unsupported chroot prepare actions before any request', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(prepareChrootEnv('reset' as 'install', chrootReference)).rejects.toBeTruthy()
  expect(fetcher).not.toHaveBeenCalled()
})
