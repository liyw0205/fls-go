import { afterEach, beforeEach, expect, it } from 'vitest'
import { clonePanelSettings, isPanelSettings, type PanelSettings } from '../../../web/src/panel-settings'
import { listReferences, saveReference } from '../../../web/src/references'
import { safeReturnPath } from '../../../web/src/router'

const base = {
  revision: 1,
  timezone_offset_hours: 8,
  panel_time_offset_seconds: 0,
  task_timeout_seconds: 1800,
  random_delay_seconds: 0,
  max_active_runs: 4,
  max_queued_runs: 100,
  enabled_types: Object.fromEntries(['py', 'sh', 'js', 'ts', 'ps1', 'bat', 'php', 'rb', 'pl', 'lua', 'jar'].map(type => [type, true])),
}

beforeEach(() => localStorage.clear())
afterEach(() => localStorage.clear())

it('validates server limits and accepts the settings recovery target', () => {
  expect(safeReturnPath('/settings')).toBe('/settings')
  expect(safeReturnPath('/settings?discard=1')).toBe('/settings')
  expect(safeReturnPath('/security')).toBe('/security')
  expect(safeReturnPath('/security?discard=1')).toBe('/security')
  expect(isPanelSettings(base)).toBe(true)
  expect(isPanelSettings({ ...base, enabled_types: { ...base.enabled_types, js: false } })).toBe(true)
  expect(isPanelSettings({ ...base, enabled_types: { js: false } })).toBe(false)
  expect(isPanelSettings({ ...base, enabled_types: null })).toBe(false)
  expect(isPanelSettings({ ...base, enabled_types: { ...base.enabled_types, js: null } })).toBe(false)
  expect(isPanelSettings({ ...base, enabled_types: { ...base.enabled_types, js: 'false' } })).toBe(false)
  expect(isPanelSettings({ ...base, enabled_types: { ...base.enabled_types, unknown: false } })).toBe(false)
  expect(isPanelSettings({ ...base, random_delay_seconds: 121 })).toBe(false)
  expect(isPanelSettings({ ...base, max_active_runs: 0 })).toBe(false)
  expect(isPanelSettings({ ...base, extra: 1 })).toBe(false)

  saveReference('panel-instance', 'admin', {
    request_id: 'a'.repeat(32),
    idempotency_key: 'b'.repeat(32),
    target: 'settings.panel.update',
    status: 'unknown',
  })
  expect(listReferences('panel-instance', 'admin')[0]?.target).toBe('settings.panel.update')
})

it('clones script policy maps independently for drafts and immutable snapshots', () => {
  expect(isPanelSettings(base)).toBe(true)
  const source = base as PanelSettings
  const draft = clonePanelSettings(source)
  const saved = clonePanelSettings(source)
  draft.enabled_types.js = false
  expect(source.enabled_types.js).toBe(true)
  expect(saved.enabled_types.js).toBe(true)
  expect(draft.enabled_types).not.toBe(source.enabled_types)
  expect(saved.enabled_types).not.toBe(source.enabled_types)
})
