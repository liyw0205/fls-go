import { afterEach, expect, it, vi } from 'vitest'
import { listRuntimes, validPackageRequirement } from '../../../web/src/dependencies'
import { readPanelAccess } from '../../../web/src/panel-access'
import { linuxRuntimes, missingPython } from '../fixtures/runtime-fixture'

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

it('does not confuse a container port with a host browser address', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ access: { scope: 'container', port: 5700, local_url: 'http://127.0.0.1:5700' } }))
    .mockResolvedValueOnce(ok({ access: { scope: 'network', port: 5701, local_url: 'http://127.0.0.1:5701' } }))
    .mockResolvedValueOnce(ok({ os_name: 'Linux' })))
  await expect(readPanelAccess()).resolves.toMatchObject({ scope: 'container', port: 5700, local_url: undefined })
  await expect(readPanelAccess()).resolves.toMatchObject({ scope: 'network', port: 5701, local_url: 'http://127.0.0.1:5701' })
  await expect(readPanelAccess()).resolves.toBeNull()
})
