import { randomBytes } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

async function enter(page: Page, baseURL: string) {
  const data = { username: process.env.FLS_GO_E2E_USERNAME, password: process.env.FLS_GO_E2E_PASSWORD, remember: true, mode: 'cookie' }
  let response = await page.request.post('/api/v1/auth/login', { headers: { Origin: baseURL }, data })
  if (response.status() === 429) {
    const delay = Number(response.headers()['retry-after'])
    expect(Number.isInteger(delay) && delay > 0 && delay <= 60).toBe(true)
    await page.waitForTimeout((delay + 1) * 1000)
    response = await page.request.post('/api/v1/auth/login', { headers: { Origin: baseURL }, data })
  }
  expect(response.status()).toBe(200)
  await page.goto('/')
  await expect(page.locator('main h1')).toBeVisible()
  const onboarding = page.locator('.onboarding-title')
  if (await onboarding.isVisible()) {
    await expect(onboarding).toHaveText('通知推送')
    await page.getByRole('button', { name: '跳过并继续', exact: true }).click()
    await expect(onboarding).toHaveText('机器人接入')
    await page.getByRole('button', { name: '跳过并完成', exact: true }).click()
  }
  await expect(page.getByRole('heading', { name: '仪表盘', exact: true })).toBeVisible()
  const session = await page.request.get('/api/v1/auth/session')
  expect(session.status()).toBe(200)
  return (await session.json()).data.csrf_token as string
}

function headers(baseURL: string, csrf: string) {
  return { Origin: baseURL, 'X-CSRF-Token': csrf, 'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') }
}

async function create(page: Page, baseURL: string, csrf: string, name: string, command = 'exit 0', delay = 0) {
  const response = await page.request.post('/api/v1/tasks', { headers: headers(baseURL, csrf), data: {
    name, remark: '', command, cron: '', enabled: true, pinned: false,
    random_delay: { mode: delay ? 'custom' : 'none', seconds: delay }, retry: { attempts: 0, interval_seconds: 30 },
  } })
  expect(response.status()).toBe(201)
  return (await response.json()).data.result.task
}

async function dashboard(page: Page) {
  const response = await page.request.get('/api/v1/dashboard')
  expect(response.status()).toBe(200)
  return (await response.json()).data
}

async function run(page: Page, id: string) {
  const response = await page.request.get(`/api/v1/runs/${id}`)
  expect(response.status()).toBe(200)
  return (await response.json()).data
}

async function navigate(page: Page, name: string) {
  const open = page.getByRole('button', { name: '打开导航', exact: true })
  if (await open.isVisible()) await open.click()
  await page.getByRole('navigation').getByRole('link', { name, exact: true }).click()
}

test('dashboard renders real counts and deleted-task execution evidence without writes at six sizes', async ({ page, baseURL }, info) => {
  const csrf = await enter(page, baseURL!)
  const before = await dashboard(page)
  const marker = `dashboard-${randomBytes(6).toString('hex')}`
  const name = `${marker}-${'long-name-'.repeat(10)}`
  const task = await create(page, baseURL!, csrf, name, `printf '${marker}'; exit 7`)
  const submitted = await page.request.post(`/api/v1/tasks/${task.id}/runs`, { headers: headers(baseURL!, csrf), data: { revision: task.revision } })
  expect(submitted.status()).toBe(202)
  const submission = (await submitted.json()).data
  await expect.poll(async () => (await run(page, submission.run.id)).slot_released).toBe(true)
  const actual = await run(page, submission.run.id)
  expect(actual.status).toBe('failed')
  expect(actual.return_code).toBe(7)
  const deleted = await page.request.delete(`/api/v1/tasks/${task.id}`, { headers: headers(baseURL!, csrf), data: { revision: task.revision } })
  expect(deleted.status()).toBe(200)
  const current = await dashboard(page)
  expect(current.tasks.total).toBe(before.tasks.total)
  expect(current.runs.total).toBe(before.runs.total + 1)
  expect(current.runs.by_status.failed).toBe(before.runs.by_status.failed + 1)
  expect(current.recent_runs.find((item: { id: string }) => item.id === actual.id).task_id).toBeNull()
  let writes = 0
  page.on('request', request => { if (request.method() !== 'GET' && /^\/api\/v1\/(tasks|runs|operations|scheduler)/.test(new URL(request.url()).pathname)) writes++ })
  await page.getByRole('button', { name: '刷新仪表盘', exact: true }).first().click()
  await expect(page.locator('main')).toContainText(name)
  const detail = page.locator(`main a[href^="/runs/${actual.id}"]`)
  await expect(detail).toBeVisible()
  await expect(page.locator(`main a[href^="/tasks/${task.id}"]`)).toHaveCount(0)
  await expect(page.locator('.run-list > li').filter({ has: page.locator(`a[href="/runs/${actual.id}"]`) })).toContainText('失败')
  for (const viewport of [{ width: 1440, height: 900 }, { width: 1280, height: 800 }, { width: 1024, height: 768 }, { width: 430, height: 932 }, { width: 390, height: 844 }, { width: 360, height: 800 }]) {
    await page.setViewportSize(viewport)
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), { message: `Dashboard must fit ${viewport.width}px` }).toBe(true)
    expect(await page.locator('.metric-grid > div, .status-grid > div').evaluateAll(items => items.every(item => {
      const parent = item.getBoundingClientRect()
      return [...item.children].every(child => {
        const rect = child.getBoundingClientRect()
        return rect.left >= parent.left - 1 && rect.right <= parent.right + 1
      })
    })), `Metric text must stay within its cell at ${viewport.width}px`).toBe(true)
    await page.screenshot({ path: info.outputPath(`dashboard-${viewport.width}.png`), fullPage: true })
  }
  await detail.click()
  await expect(page.getByRole('heading', { name: '运行详情', exact: true })).toBeVisible()
  await expect(page.locator('main')).toContainText(submission.operation.id)
  await navigate(page, '仪表盘')
  await expect(page.getByRole('heading', { name: '仪表盘', exact: true })).toBeVisible()
  await expect(page.locator('main')).toContainText(name)
  expect(writes).toBe(0)
  expect(await page.evaluate(secret => Object.values(localStorage).some(value => value.includes(secret)), marker)).toBe(false)
})

test('dashboard re-reads on navigation and foreground, and shows real delaying occupancy without exit proof', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const marker = `foreground-${randomBytes(6).toString('hex')}`
  let reads = 0
  page.on('request', request => { if (new URL(request.url()).pathname === '/api/v1/dashboard') reads++ })
  await navigate(page, '任务')
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()
  const task = await create(page, baseURL!, csrf, marker, 'exit 0', 120)
  const submitted = await page.request.post(`/api/v1/tasks/${task.id}/runs`, { headers: headers(baseURL!, csrf), data: { revision: task.revision } })
  expect(submitted.status()).toBe(202)
  const occupied = (await submitted.json()).data.run
  expect(occupied.status).toBe('delaying')
  expect(occupied.start_at).toBeNull()
  expect(occupied.return_code).toBeNull()
  await navigate(page, '仪表盘')
  await expect(page.locator('main')).toContainText(marker)
  expect(reads).toBeGreaterThan(0)
  await expect(page.locator('main')).toContainText('延迟')
  await expect(page.locator(`main a[href*="/logs/${occupied.log_id}"]`)).toHaveCount(0)
  const before = reads
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
  await expect.poll(() => reads).toBeGreaterThan(before)
  const stop = await page.request.post(`/api/v1/runs/${occupied.id}/stop`, { headers: headers(baseURL!, csrf), data: {} })
  expect(stop.status()).toBe(202)
  await expect.poll(async () => (await run(page, occupied.id)).slot_released).toBe(true)
  await page.evaluate(() => window.dispatchEvent(new Event('pageshow')))
  await expect(page.locator('main')).toContainText('已停止')
  expect((await run(page, occupied.id)).return_code).toBeNull()
})

test('dashboard keeps independently readable scheduling diagnostics on 503 and recovers after network failure', async ({ page, baseURL }, info) => {
  const csrf = await enter(page, baseURL!)
  const marker = `local-error-${randomBytes(6).toString('hex')}`
  const task = await create(page, baseURL!, csrf, marker)
  const submitted = await page.request.post(`/api/v1/tasks/${task.id}/runs`, { headers: headers(baseURL!, csrf), data: { revision: task.revision } })
  expect(submitted.status()).toBe(202)
  const id = (await submitted.json()).data.run.id
  await expect.poll(async () => (await run(page, id)).slot_released).toBe(true)
  await page.getByRole('button', { name: '刷新仪表盘', exact: true }).first().click()
  await expect(page.locator('main')).toContainText(marker)
  let schedulerReads = 0
  page.on('request', request => { if (new URL(request.url()).pathname === '/api/v1/scheduler') schedulerReads++ })
  await page.route('**/api/v1/dashboard', route => route.fulfill({ status: 503, contentType: 'application/json', headers: { 'Retry-After': '5' }, body: JSON.stringify({ ok: false, error: { code: 'storage_busy', message: 'Synthetic read failure' } }) }))
  await page.getByRole('button', { name: '刷新仪表盘', exact: true }).first().click()
  await expect(page.getByRole('alert').first()).toBeVisible()
  await expect.poll(() => schedulerReads).toBeGreaterThan(0)
  await expect(page.getByRole('region', { name: '下一计划', exact: true })).toContainText('单独刷新')
  await expect(page.locator('main')).toContainText(marker)
  await expect(page.locator('main')).toContainText('可能不是最新')
  await page.screenshot({ path: info.outputPath('dashboard-partial-error-360.png'), fullPage: true })
  await page.unroute('**/api/v1/dashboard')
  await page.getByRole('button', { name: '刷新仪表盘', exact: true }).first().click()
  await expect(page.getByRole('alert')).toHaveCount(0)
  await expect(page.locator('main')).toContainText(marker)
  await page.context().setOffline(true)
  await page.getByRole('button', { name: '刷新仪表盘', exact: true }).first().click()
  await expect(page.getByRole('alert').first()).toBeVisible()
  await page.context().setOffline(false)
  await page.getByRole('button', { name: '刷新仪表盘', exact: true }).first().click()
  await expect(page.getByRole('alert')).toHaveCount(0)
  await expect(page.locator('main')).toContainText(marker)
})

test('dashboard expires through a real login and returns to the exact root route without leaking old reads', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const marker = `root-return-${randomBytes(6).toString('hex')}`
  const task = await create(page, baseURL!, csrf, marker)
  const submitted = await page.request.post(`/api/v1/tasks/${task.id}/runs`, { headers: headers(baseURL!, csrf), data: { revision: task.revision } })
  expect(submitted.status()).toBe(202)
  await expect.poll(async () => (await run(page, (await submitted.json()).data.run.id)).slot_released).toBe(true)
  await page.getByRole('button', { name: '刷新仪表盘', exact: true }).first().click()
  await expect(page.locator('main')).toContainText(marker)
  const logout = await page.request.post('/api/v1/auth/logout', { headers: { Origin: baseURL!, 'X-CSRF-Token': csrf }, data: {} })
  expect(logout.status()).toBe(200)
  await page.getByRole('button', { name: '刷新仪表盘', exact: true }).first().click()
  await expect(page.getByRole('heading', { name: '管理员登录', exact: true })).toBeVisible()
  await expect(page).toHaveURL(url => url.pathname === '/login' && url.searchParams.get('return') === '/')
  await expect(page.locator('main')).not.toContainText(marker)
  await page.getByLabel('用户名', { exact: true }).fill(process.env.FLS_GO_E2E_USERNAME!)
  await page.getByLabel('密码', { exact: true }).fill(process.env.FLS_GO_E2E_PASSWORD!)
  const loggingIn = page.waitForResponse(response => new URL(response.url()).pathname === '/api/v1/auth/login' && response.request().method() === 'POST')
  await page.getByRole('button', { name: '登录', exact: true }).click()
  const loginResponse = await loggingIn
  if (loginResponse.status() === 429) {
    const delay = Number(loginResponse.headers()['retry-after'])
    expect(Number.isInteger(delay) && delay > 0 && delay <= 60).toBe(true)
    await page.waitForTimeout((delay + 1) * 1000)
    await page.getByLabel('用户名', { exact: true }).fill(process.env.FLS_GO_E2E_USERNAME!)
    await page.getByLabel('密码', { exact: true }).fill(process.env.FLS_GO_E2E_PASSWORD!)
    const retry = page.waitForResponse(response => new URL(response.url()).pathname === '/api/v1/auth/login' && response.request().method() === 'POST')
    await page.getByRole('button', { name: '登录', exact: true }).click()
    expect((await retry).status()).toBe(200)
  } else {
    expect(loginResponse.status()).toBe(200)
  }
  await expect(page.getByRole('heading', { name: '仪表盘', exact: true })).toBeVisible()
  expect(new URL(page.url()).pathname + new URL(page.url()).search).toBe('/')
  await expect(page.locator('main')).toContainText(marker)
})
