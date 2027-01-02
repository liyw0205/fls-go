import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { api } from '../../../web/src/api'
import { setLocale } from '../../../web/src/i18n'
import { useSessionStore } from '../../../web/src/session'
import { installManifest, listManifests, type Manifest } from '../../../web/src/subscription-manifests'
import Manifests from '../../../web/src/components/SubscriptionManifests.vue'
import { jobFixture, operationFixture, requestId } from '../fixtures/operation-fixture'

const id = `sub_${'a'.repeat(32)}`
const item: Manifest = { path: 'scripts/requirements.txt', digest: 'b'.repeat(64), runtime: 'python', packages: ['demo==2'],
  installed: false, changed: true, issue: '', job: null }
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })
const ref = { request_id: requestId, idempotency_key: 'f'.repeat(32) }
const job = jobFixture({ kind: 'subscriptions.install', resource_type: 'subscription', resource_id: id })
const operation = operationFixture({ kind: job.kind, resource_type: job.resource_type, resource_id: job.id })

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession(); localStorage.clear(); setLocale('zh-CN') })

it('previews by GET and only posts the approved path, snapshot, and target environment', async () => {
  const fetch = vi.fn().mockResolvedValueOnce(ok({ items: [{ ...item, future: true }], environment: 'proot' }))
    .mockResolvedValueOnce(ok({ job, operation }, 202))
    .mockResolvedValueOnce(ok({ job: { ...job, resource_id: 'other' }, operation }, 202))
  vi.stubGlobal('fetch', fetch)
  await expect(listManifests(id)).resolves.toMatchObject({ items: [item] })
  expect(fetch.mock.calls[0]![1].method).toBe('GET')
  await expect(installManifest(id, item, 'proot', ref)).resolves.toMatchObject({ job })
  expect(JSON.parse(fetch.mock.calls[1]![1].body)).toEqual({ confirmed: true, path: item.path, digest: item.digest, environment: 'proot' })
  await expect(installManifest(id, item, 'proot', ref)).rejects.toMatchObject({ kind: 'unknown' })
})

it('reviews changes in both languages and recovers a failed attempt after a lost response without resending', async () => {
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(Manifests, { subscriptionId: id, name: 'Demo' })
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: Manifests }, { path: '/operations', component: Manifests }] })
  await router.push('/')
  app.use(router).use(createPinia())
  const session = useSessionStore()
  session.instanceId = 'test'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'token', expires_at: '2099-01-01T00:00:00Z' }
  let writes = 0
  let request = ''
  vi.stubGlobal('fetch', vi.fn(async (_url: string, opts: RequestInit) => {
    if (opts.method === 'POST') {
      writes++
      request = (opts.headers as Headers).get('X-Request-ID')!
      throw new Error('response lost')
    }
    return ok({ environment: 'host', items: [{ ...item, job: !request ? null : {
      ...job, status: 'failed', progress: null, digest: item.digest, request_id: request, code: 'install_nonzero_exit',
    } }] })
  }))
  const button = (label: string) => Array.from(document.querySelectorAll('button')).find(b => b.textContent?.trim() === label)
  setLocale('zh-CN')
  app.mount(root)
  try {
    button('依赖清单')!.click()
    await vi.waitFor(() => expect(button('安装依赖')).toBeTruthy())
    expect(document.body.textContent).toContain('上次安装后有变更')
    setLocale('en-US'); await nextTick()
    expect(document.body.textContent).toContain('Changed since the last installation')
    button('Install dependencies')!.click(); await nextTick()
    expect(writes).toBe(0)
    expect(document.body.textContent).toContain('demo==2')
    button('Confirm installation')!.click()
    await vi.waitFor(() => expect(button('Retry installation')).toBeTruthy())
    expect(writes).toBe(1)
    expect(document.querySelector('a')?.getAttribute('href')).toBe(`/operations?request_id=${request}`)
    expect(JSON.stringify(localStorage)).not.toContain('demo==2')
  } finally { app.unmount(); root.remove() }
})
