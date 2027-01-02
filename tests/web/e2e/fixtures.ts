import { spawn, type ChildProcess } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { createHash } from 'node:crypto'
import { join, resolve } from 'node:path'
import { tmpdir } from 'node:os'
import { test as base, request as playwrightRequest, type APIRequestContext } from '@playwright/test'

export const e2eUsername = process.env.FLS_GO_E2E_USERNAME ?? 'admin'
export const e2ePassword = process.env.FLS_GO_E2E_PASSWORD ?? 'synthetic-browser-credential'
const repoRoot = resolve(__dirname, '../../..')

export function e2eDataRoot(): string {
  const root = resolve(process.env.FLS_GO_E2E_ROOT ?? join(repoRoot, 'doc/verification/G05'))
  mkdirSync(root, { recursive: true, mode: 0o700 })
  return root
}

export function e2eBinaryPath(): string {
  if (process.env.FLS_GO_E2E_BINARY) return process.env.FLS_GO_E2E_BINARY
  const suffix = createHash('sha256').update(repoRoot).digest('hex').slice(0, 12)
  const name = `fls-go-e2e-${suffix}${process.platform === 'win32' ? '.exe' : ''}`
  return join(tmpdir(), name)
}

type StorageState = Awaited<ReturnType<APIRequestContext['storageState']>>

export interface E2EServer {
  baseURL: string
  dataDir: string
  storageState?: StorageState
  stop: () => Promise<void>
}

// createAdmin=false leaves a fresh instance uninitialized so the /setup page
// can be exercised in a real browser before any account exists.
export async function startServer(skipOnboarding = true, createAdmin = true): Promise<E2EServer> {
  const binary = e2eBinaryPath()
  if (!existsSync(binary)) throw new Error(`E2E binary is missing (expected globalSetup to build it): ${binary}`)
  const dataDir = mkdtempSync(join(e2eDataRoot(), 'case-'))
  const runtimeDir = join(dataDir, 'runtime')
  mkdirSync(runtimeDir, { recursive: true, mode: 0o700 })
  const child: ChildProcess = spawn(binary, ['serve', '--listen', '127.0.0.1:0', '--manual-setup', '--data-dir', runtimeDir], {
    cwd: repoRoot,
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  let logs = ''
  const capture = (chunk: Buffer) => { logs = (logs + String(chunk)).slice(-12000) }
  child.stderr?.on('data', capture)
  child.stdout?.on('data', capture)

  let baseURL = ''
  const deadline = Date.now() + 30_000
  while (!baseURL && Date.now() < deadline) {
    if (child.exitCode !== null) break
    const match = /"address":"(127\.0\.0\.1:\d+)"/.exec(logs)
    if (match) baseURL = `http://${match[1]}`
    else await new Promise(resolveWait => setTimeout(resolveWait, 25))
  }
  if (!baseURL) {
    child.kill('SIGKILL')
    rmSync(dataDir, { recursive: true, force: true })
    throw new Error(`E2E server did not report a listening address: ${logs.slice(-1500)}`)
  }

  const stop = async () => {
    if (child.exitCode === null) {
      child.kill('SIGTERM')
      await new Promise<void>(resolveExit => {
        const timer = setTimeout(() => { if (child.exitCode === null) child.kill('SIGKILL'); resolveExit() }, 5000)
        child.once('exit', () => { clearTimeout(timer); resolveExit() })
      })
    }
    rmSync(dataDir, { recursive: true, force: true })
  }

  let storageState: StorageState | undefined
  if (!createAdmin) return { baseURL, dataDir, stop }
  try {
    const api = await playwrightRequest.newContext({ baseURL, extraHTTPHeaders: { Origin: baseURL } })
    const setup = await api.post('/api/v1/auth/setup', { data: { username: e2eUsername, password: e2ePassword } })
    if (setup.status() !== 201) throw new Error(`E2E setup failed (${setup.status()})`)
    if (skipOnboarding) {
      const login = await api.post('/api/v1/auth/login', { data: { username: e2eUsername, password: e2ePassword, remember: true, mode: 'cookie' } })
      if (login.status() !== 200) throw new Error(`E2E initial login failed (${login.status()})`)
      const session = await api.get('/api/v1/auth/session')
      const csrfToken = (await session.json()).data.csrf_token as string
      let revision = 1
      for (const step of ['notification', 'bots']) {
        const skipped = await api.put('/api/v1/onboarding', {
          headers: { Origin: baseURL, 'X-CSRF-Token': csrfToken, 'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') },
          data: { step, action: 'skip', revision },
        })
        if (skipped.status() !== 200) throw new Error(`E2E onboarding skip ${step} failed (${skipped.status()}): ${await skipped.text()}`)
        revision = (await skipped.json()).data.result?.onboarding?.revision ?? revision + 1
      }
      storageState = await api.storageState()
    }
    await api.dispose()
  } catch (error) {
    await stop()
    throw error
  }
  return { baseURL, dataDir, storageState, stop }
}

type Fixtures = { e2eServer: E2EServer; freshOnboarding: boolean }

export const test = base.extend<Fixtures>({
  freshOnboarding: [false, { option: true }],
  e2eServer: async ({ freshOnboarding }, use, testInfo) => {
    const server = await startServer(!freshOnboarding)
    testInfo.annotations.push({ type: 'e2e-port', description: new URL(server.baseURL).port })
    const previousDataDir = process.env.FLS_GO_E2E_DATA_DIR
    process.env.FLS_GO_E2E_DATA_DIR = server.dataDir
    try { await use(server) } finally {
      if (previousDataDir === undefined) delete process.env.FLS_GO_E2E_DATA_DIR
      else process.env.FLS_GO_E2E_DATA_DIR = previousDataDir
      await server.stop()
    }
  },
  baseURL: async ({ e2eServer }, use) => { await use(e2eServer.baseURL) },
  storageState: async ({ e2eServer }, use) => { await use(e2eServer.storageState) },
  // Playwright's Chromium reports navigator.language = en-US. Every view suite
  // asserts the shipped Chinese copy, so pin the interface to the Chinese
  // source in each page's context before any script runs. The i18n spec clicks
  // the language switch afterwards, which this respects.
  page: async ({ page }, use) => {
    await page.addInitScript(() => { if (!localStorage.getItem('fls-go.locale')) localStorage.setItem('fls-go.locale', 'zh-CN') })
    await use(page)
  },
})

export { expect } from '@playwright/test'
