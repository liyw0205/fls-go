import { randomBytes } from 'node:crypto'
import { expect, test, type Page, type Response } from '@playwright/test'
import { openSavedOperation } from './operation-record'

async function enter(page: Page, baseURL: string) {
  let response = await page.request.post('/api/v1/auth/login', {
    headers: { Origin: baseURL },
    data: { username: process.env.FLS_GO_E2E_USERNAME, password: process.env.FLS_GO_E2E_PASSWORD, remember: true, mode: 'cookie' },
  })
  if (response.status() === 429) {
    await page.waitForTimeout(61000)
    response = await page.request.post('/api/v1/auth/login', {
      headers: { Origin: baseURL },
      data: { username: process.env.FLS_GO_E2E_USERNAME, password: process.env.FLS_GO_E2E_PASSWORD, remember: true, mode: 'cookie' },
    })
  }
  expect(response.status()).toBe(200)
  await page.goto('/tasks')
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible()
  if (new URL(page.url()).pathname === '/onboarding') {
    await page.getByRole('button', { name: '跳过并继续', exact: true }).click()
    await page.getByRole('button', { name: '跳过并完成', exact: true }).click()
  }
  await expect(page).toHaveURL(/\/tasks$/)
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()
  const session = await page.request.get('/api/v1/auth/session')
  expect(session.status()).toBe(200)
  return (await session.json()).data.csrf_token as string
}

async function create(page: Page, baseURL: string, csrf: string, command: string, overrides = {}) {
  const name = `E2E 运行 ${randomBytes(5).toString('hex')}`
  const response = await page.request.post('/api/v1/tasks', {
    headers: { Origin: baseURL, 'X-CSRF-Token': csrf, 'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') },
    data: { name, remark: '', command, cron: '', config_path: null, collection_id: null, proxy_id: null, enabled: true, pinned: false,
      notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 5 }, ...overrides },
  })
  expect(response.status()).toBe(201)
  const task = (await response.json()).data.result.task
  await page.goto('/tasks')
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(name)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  const row = page.locator('.task-row').filter({ has: page.getByRole('heading', { name, exact: true }) })
  await expect(row.getByRole('button', { name: '运行任务', exact: true })).toBeEnabled()
  return { task, row }
}

async function read(page: Page, id: string) {
  const response = await page.request.get(`/api/v1/runs/${id}`)
  expect(response.status()).toBe(200)
  return (await response.json()).data
}

async function readAcceptedRun(page: Page, response: Response) {
  expect(response.status()).toBe(202)
  const requestID = response.request().headers()['x-request-id']!
  expect(requestID).toMatch(/^[0-9a-f]{32}$/)
  const receipt = await page.request.get(`/api/v1/operations/by-request/${requestID}`)
  expect(receipt.status()).toBe(200)
  const operation = (await receipt.json()).data
  expect(operation.request_id).toBe(requestID)
  expect(operation.kind).toBe('tasks.run')
  expect(operation.resource_id).toMatch(/^run_[0-9a-f]{32}$/)
  return { operation, run: await read(page, operation.resource_id) }
}

test('real execution keeps exit evidence, original IDs and layouts after refresh', async ({ page, baseURL }, info) => {
  const csrf = await enter(page, baseURL!)
  const marker = `e2e-run-output-${randomBytes(6).toString('hex')}`
  const { task, row } = await create(page, baseURL!, csrf, `printf '${marker}\\n'; sleep 1; exit 7`)
  let writes = 0
  page.on('request', request => { if (request.method() === 'POST' && new URL(request.url()).pathname === `/api/v1/tasks/${task.id}/runs`) writes++ })
  const pending = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === `/api/v1/tasks/${task.id}/runs`)
  await row.getByRole('button', { name: '运行任务', exact: true }).evaluate(button => { (button as HTMLButtonElement).click(); (button as HTMLButtonElement).click() })
  const accepted = await pending
  const initial = await readAcceptedRun(page, accepted)
  await expect.poll(async () => (await read(page, initial.run.id)).slot_released).toBe(true)
  await expect(row).toContainText('程序退出码 7')
  for (let refresh = 0; refresh < 2; refresh++) {
    await page.reload()
    await expect(row).toContainText(initial.run.id)
    await expect(row).toContainText('程序退出码 7')
  }
  const finished = await read(page, initial.run.id)
  expect(finished.status).toBe('failed')
  await expect(row.locator('.last-result')).toHaveText('最近结果：失败')
  await expect(row.getByRole('link', { name: '查看操作记录' })).toHaveCount(0)
  await row.getByRole('button', { name: `更多任务操作 ${task.name}` }).click()
  await page.getByRole('button', { name: '日志', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: task.name })
  await expect(dialog.locator('pre')).toContainText(marker)
  await expect(dialog.getByRole('link', { name: '下载日志' })).toHaveAttribute('href', `/api/v1/logs/${finished.log_id}/download`)
  await dialog.getByRole('button', { name: '关闭日志' }).click()
  expect(finished.duration_seconds).toBeGreaterThan(0)
  const log = await page.request.get(`/api/v1/logs/${finished.log_id}/download`)
  expect(log.status()).toBe(200)
  expect(await log.text()).toContain(marker)
  expect(writes).toBe(1)
  expect(await page.evaluate(secret => Object.values(localStorage).some(value => value.includes(secret) || value.includes('"command"')), marker)).toBe(false)
  for (const viewport of [{ width: 1440, height: 900 }, { width: 390, height: 844 }, { width: 360, height: 800 }]) {
    await page.setViewportSize(viewport)
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await expect(row.getByRole('button', { name: '运行任务', exact: true }).locator('svg')).toBeVisible()
    await page.screenshot({ path: info.outputPath(`runs-${viewport.width}.png`), fullPage: true })
  }
})

test('long task is stopped using the real Run and a second Run remains stoppable', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const { task, row } = await create(page, baseURL!, csrf, "printf 'ready\\n'; sleep 90")
  for (let attempt = 0; attempt < 2; attempt++) {
    const pending = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === `/api/v1/tasks/${task.id}/runs`)
    await row.getByRole('button', { name: '运行任务', exact: true }).click()
    const accepted = await pending
    const initial = await readAcceptedRun(page, accepted)
    await expect.poll(async () => (await read(page, initial.run.id)).status).toBe('running')
    await page.reload()
    await expect(row).toContainText(initial.run.id)
    const stop = row.getByRole('button', { name: '停止运行', exact: true })
    await expect(stop).toBeEnabled()
    await row.getByRole('button', { name: `更多任务操作 ${task.name}` }).click()
    await page.getByRole('button', { name: '日志', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: task.name })
    await expect(dialog.locator('pre')).toContainText('ready')
    await dialog.getByRole('button', { name: '关闭日志' }).click()
    const stopped = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === `/api/v1/runs/${initial.run.id}/stop`)
    await stop.click()
    expect((await stopped).status()).toBe(202)
    await expect.poll(async () => (await read(page, initial.run.id)).slot_released).toBe(true)
    await expect(row).toContainText('已停止')
    await expect(row.getByRole('button', { name: '运行任务', exact: true })).toBeEnabled()
  }
})

test('lost submission stays attributed after refresh and read failures block duplicate writes', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const { task, row } = await create(page, baseURL!, csrf, 'sleep 60')
  let runID = ''
  let writes = 0
  page.on('request', request => { if (request.method() === 'POST' && new URL(request.url()).pathname === `/api/v1/tasks/${task.id}/runs`) writes++ })
  await page.route(`**/api/v1/tasks/${task.id}/runs`, async route => {
    const response = await route.fetch()
    expect(response.status()).toBe(202)
    runID = (await response.json()).data.run.id
    await route.abort('failed')
  })
  await row.getByRole('button', { name: '运行任务', exact: true }).click()
  await expect.poll(() => runID).toMatch(/^run_[0-9a-f]{32}$/)
  await page.unroute(`**/api/v1/tasks/${task.id}/runs`)
  await page.reload()
  await expect(row).toContainText(runID)
  await expect(row.getByRole('button', { name: '运行任务', exact: true })).toBeDisabled()
  await page.route('**/api/v1/runs?*', route => route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ ok: false, error: { code: 'busy', message: 'Synthetic unavailable' } }) }))
  await page.reload()
  await expect(row.getByRole('button', { name: '运行任务', exact: true })).toBeDisabled()
  await expect(page.locator('.run-notice')).toContainText('运行操作暂时不能继续')
  await expect(page.getByRole('link', { name: '查看操作记录' })).toHaveCount(0)
  await page.unroute('**/api/v1/runs?*')
  await page.reload()
  await expect(row.getByRole('button', { name: '停止运行', exact: true })).toBeEnabled()
  await row.getByRole('button', { name: '停止运行', exact: true }).click()
  await expect.poll(async () => (await read(page, runID)).slot_released).toBe(true)
  expect(writes).toBe(1)
})

test('retry wait is restored and stopping targets the next Run without rewriting the failure', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const { task, row } = await create(page, baseURL!, csrf, 'exit 3', { retry: { attempts: 1, interval_seconds: 30 } })
  const pending = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === `/api/v1/tasks/${task.id}/runs`)
  await row.getByRole('button', { name: '运行任务', exact: true }).click()
  const firstID = (await readAcceptedRun(page, await pending)).run.id
  await expect.poll(async () => (await read(page, firstID)).retry_run_id).toMatch(/^run_[0-9a-f]{32}$/)
  const first = await read(page, firstID)
  expect(first.status).toBe('failed')
  expect(first.return_code).toBe(3)
  const nextID = first.retry_run_id
  await expect(row).toContainText(nextID)
  await expect(row).toContainText('等待重试')
  await page.reload()
  await expect(row).toContainText(nextID)
  await expect(row).toContainText('等待重试')
  const stopped = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === `/api/v1/runs/${nextID}/stop`)
  await row.getByRole('button', { name: '停止运行', exact: true }).click()
  expect((await stopped).status()).toBe(202)
  await expect.poll(async () => (await read(page, nextID)).slot_released).toBe(true)
  const next = await read(page, nextID)
  expect(next.status).toBe('stopped')
  expect(next.return_code).toBeNull()
  expect(next.start_at).toBeNull()
  if (next.log_id !== null) expect((await page.request.get(`/api/v1/logs/${next.log_id}/download`)).status()).not.toBe(200)
  expect((await read(page, firstID)).status).toBe('failed')
  await expect(row).toContainText('已停止')
})

test('delayed Run survives a refresh and is cancelled with no fabricated process evidence', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const { task, row } = await create(page, baseURL!, csrf, 'sleep 30', { random_delay: { mode: 'custom', seconds: 120 } })
  const pending = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === `/api/v1/tasks/${task.id}/runs`)
  await row.getByRole('button', { name: '运行任务', exact: true }).click()
  const accepted = await pending
  const initial = (await readAcceptedRun(page, accepted)).run
  expect(initial.delay_seconds).toBeGreaterThanOrEqual(1)
  expect(initial.delay_seconds).toBeLessThanOrEqual(120)
  await page.reload()
  await expect(row).toContainText(initial.id)
  await expect(row.getByRole('button', { name: '运行任务', exact: true })).toBeDisabled()
  await expect(row.getByRole('button', { name: '停止运行', exact: true })).toBeEnabled()
  await row.getByRole('button', { name: '停止运行', exact: true }).click()
  await expect.poll(async () => (await read(page, initial.id)).slot_released).toBe(true)
  const finished = await read(page, initial.id)
  expect(finished.status).toBe('stopped')
  if (finished.start_at === null) {
    expect(finished.return_code).toBeNull()
    if (finished.log_id !== null) expect((await page.request.get(`/api/v1/logs/${finished.log_id}/download`)).status()).not.toBe(200)
    expect(finished.duration_seconds).toBeNull()
    await expect(row.getByRole('link', { name: '日志', exact: true })).toHaveCount(0)
  }
  await expect(row).toContainText('已停止')
})

test('401 leaves the original write recoverable and login never replays it', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const { task, row } = await create(page, baseURL!, csrf, 'sleep 60')
  let runID = ''
  let writes = 0
  page.on('request', request => { if (request.method() === 'POST' && new URL(request.url()).pathname === `/api/v1/tasks/${task.id}/runs`) writes++ })
  await page.route(`**/api/v1/tasks/${task.id}/runs`, async route => {
    const response = await route.fetch()
    expect(response.status()).toBe(202)
    runID = (await response.json()).data.run.id
    await route.fulfill({ status: 401, contentType: 'application/json', body: JSON.stringify({ ok: false, error: { code: 'unauthenticated', message: 'Synthetic expired session' } }) })
  })
  await row.getByRole('button', { name: '运行任务', exact: true }).click()
  await expect(page).toHaveURL(/\/login(?:\?|$)/)
  await page.unroute(`**/api/v1/tasks/${task.id}/runs`)
  await enter(page, baseURL!)
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(task.name)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await expect(row).toContainText(runID)
  await expect(row.getByRole('button', { name: '运行任务', exact: true })).toBeDisabled()
  await row.getByRole('button', { name: '停止运行', exact: true }).click()
  await expect.poll(async () => (await read(page, runID)).slot_released).toBe(true)
  expect(writes).toBe(1)
})

test('stale revision is a visible rejection and only a refreshed explicit action retries', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const { task, row } = await create(page, baseURL!, csrf, "printf 'revision\\n'")
  const updated = await page.request.put(`/api/v1/tasks/${task.id}`, {
    headers: { Origin: baseURL!, 'X-CSRF-Token': csrf, 'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') },
    data: { name: task.name, remark: 'updated externally', command: "printf 'revision\\n'", cron: '', config_path: null, collection_id: null, proxy_id: null, enabled: true, pinned: false,
      notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 5 }, revision: task.revision },
  })
  expect(updated.status()).toBe(200)
  let writes = 0
  page.on('request', request => { if (request.method() === 'POST' && new URL(request.url()).pathname === `/api/v1/tasks/${task.id}/runs`) writes++ })
  const rejected = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === `/api/v1/tasks/${task.id}/runs`)
  await row.getByRole('button', { name: '运行任务', exact: true }).click()
  expect((await rejected).status()).toBe(409)
  await expect(row.locator('.run-inline-notice')).toBeVisible()
  expect(writes).toBe(1)
  await page.reload()
  await expect(row.getByRole('button', { name: '运行任务', exact: true })).toBeEnabled()
  expect(writes).toBe(1)
  const accepted = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === `/api/v1/tasks/${task.id}/runs`)
  await row.getByRole('button', { name: '运行任务', exact: true }).click()
  const response = await accepted
  const id = (await readAcceptedRun(page, response)).run.id
  await expect.poll(async () => (await read(page, id)).slot_released).toBe(true)
  expect(writes).toBe(2)
})

test('unacknowledged write remains bound to its task after refresh without a second POST', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const { task, row } = await create(page, baseURL!, csrf, 'sleep 60')
  let writes = 0
  let requestID = ''
  await page.route(`**/api/v1/tasks/${task.id}/runs`, async route => {
    writes++
    requestID = route.request().headers()['x-request-id']!
    await route.abort('failed')
  })
  await row.getByRole('button', { name: '运行任务', exact: true }).click()
  await expect.poll(() => requestID).toMatch(/^[0-9a-f]{32}$/)
  await expect(row.locator('.run-inline-notice')).toBeVisible()
  await expect(row.getByRole('link', { name: '查看操作记录' })).toHaveCount(0)
  const original = await page.evaluate(id => Object.entries(localStorage).filter(([key]) => key.startsWith('fls-go.references.v1:')).flatMap(([, value]) => JSON.parse(value)).find(value => value.request_id === id), requestID)
  expect(original.target).toContain(task.id)
  await page.reload()
  await expect(row.getByRole('button', { name: '运行任务', exact: true })).toBeDisabled()
  await expect(page.locator('.run-notice')).toContainText('上次运行结果尚未确认')
  expect(writes).toBe(1)
  await openSavedOperation(page, requestID)
  await expect(page).toHaveURL(new RegExp(`/operations\\?request_id=${requestID}`))
  await expect(page.getByRole('heading', { name: '操作记录', exact: true, level: 1 })).toBeVisible()
  expect(writes).toBe(1)
})
