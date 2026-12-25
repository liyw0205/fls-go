import { randomBytes } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'
import { openSavedOperation } from './operation-record'

const username = process.env.FLS_GO_E2E_USERNAME!
const password = process.env.FLS_GO_E2E_PASSWORD!

async function signIn(page: Page): Promise<void> {
  await page.context().clearCookies()
  await page.goto('/login')
  for (let attempt = 0; attempt < 2; attempt++) {
    const res = await page.request.post('/api/v1/auth/login', { headers: { Origin: new URL(page.url()).origin }, data: { username, password, remember: false, mode: 'cookie' } })
    if (res.status() === 200) break
    if (res.status() !== 429 || attempt === 1) throw new Error(`Login failed: ${res.status()}`)
    const delay = Math.max(1, Math.min(60, Number(res.headers()['retry-after'] ?? 60)))
    await page.waitForTimeout((delay + 1) * 1000)
  }
  await page.goto('/tasks')
  await page.locator('h1').filter({ hasText: /^(任务|通知推送)$/ }).first().waitFor({ timeout: 15000 })
  if (new URL(page.url()).pathname === '/onboarding') {
    await page.getByRole('button', { name: '跳过并继续' }).click()
    await page.getByRole('button', { name: '跳过并完成' }).click()
    await expect(page).toHaveURL(/\/tasks$/)
  }
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()
}

async function createTask(page: Page, name: string): Promise<string> {
  const sessionResponse = await page.request.get('/api/v1/auth/session')
  expect(sessionResponse.status()).toBe(200)
  const csrf = (await sessionResponse.json()).data.csrf_token as string
  const response = await page.request.post('/api/v1/tasks', {
    headers: {
      Origin: new URL(page.url()).origin,
      'X-CSRF-Token': csrf,
      'X-Request-ID': randomBytes(16).toString('hex'),
      'Idempotency-Key': randomBytes(16).toString('hex'),
    },
    data: {
      name, remark: '', command: 'true', cron: '', config_path: null, collection_id: null, proxy_id: null,
      enabled: true, pinned: false, env: {}, notify: { mode: 'none', ids: [] },
      random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 60 },
    },
  })
  expect(response.status()).toBe(201)
  return (await response.json()).data.result.task.id as string
}

async function selectTasks(page: Page, prefix: string, names: string[]): Promise<void> {
  await page.goto('/tasks')
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(prefix)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  for (const name of names) await page.getByRole('checkbox', { name: `选择任务 ${name}`, exact: true }).check()
  await expect(page.getByLabel('批量操作')).toHaveValue('disable')
}

test('previews, confirms and reads every result from a real bulk task job', async ({ page }) => {
  const prefix = `Bulk ${randomBytes(5).toString('hex')}`
  const names = [`${prefix} A`, `${prefix} B`]
  await signIn(page)
  const ids = await Promise.all(names.map(name => createTask(page, name)))
  await selectTasks(page, prefix, names)

  const preview = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === '/api/v1/operations/preview')
  await page.getByRole('button', { name: '预览', exact: true }).click()
  expect((await preview).status()).toBe(200)
  await expect(page.getByText('共 2 项，可处理 2 项，不能处理 0 项')).toBeVisible()
  const controls = page.getByRole('region', { name: '批量任务管理' })
  for (const name of names) await expect(controls.getByText(name, { exact: true })).toBeVisible()

  await page.getByRole('button', { name: '确认停用 2 项', exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toBeVisible()
  const submitted = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === '/api/v1/tasks/bulk')
  await dialog.getByRole('button', { name: '确认停用', exact: true }).click()
  const response = await submitted
  expect(response.status()).toBe(202)

  await expect(controls.getByText('成功 2 项，失败 0 项，未处理 0 项')).toBeVisible({ timeout: 30000 })
  await expect(controls.getByRole('link', { name: '查看操作记录' })).toHaveCount(0)
  const record = await openSavedOperation(page, response.request().headers()['x-request-id']!)
  await expect(record.getByRole('button', { name: '查看该项记录', exact: true })).toHaveCount(2)
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  const pageData = await page.request.get('/api/v1/tasks', { params: { page: 1, page_size: 100, q: prefix } })
  expect(pageData.status()).toBe(200)
  const tasks = (await pageData.json()).data.items as Array<{ id: string; enabled: boolean }>
  expect(tasks).toHaveLength(2)
  expect(tasks.map(task => [task.id, task.enabled]).sort()).toEqual(ids.map(id => [id, false]).sort())
  for (const width of [1440, 1280, 1024, 430, 390, 360]) {
    await page.setViewportSize({ width, height: 900 })
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await page.screenshot({ path: test.info().outputPath(`task-bulk-results-${width}.png`), fullPage: true })
  }
  await page.goto('/tasks')
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(prefix)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await page.getByRole('checkbox', { name: `选择任务 ${names[0]}`, exact: true }).check()
  await page.getByRole('button', { name: `更多任务操作 ${names[0]}`, exact: true }).click()
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.screenshot({ path: test.info().outputPath('task-single-menu-360.png'), fullPage: true })
  await page.keyboard.press('Escape')
  const singleControls = page.getByRole('region', { name: '批量任务管理' })
  await singleControls.getByRole('combobox', { name: '批量操作' }).selectOption('enable')
  await singleControls.getByRole('button', { name: '预览', exact: true }).click()
  await expect(singleControls.getByRole('combobox', { name: '批量操作' })).toHaveValue('enable')
  await expect(singleControls.getByText('启用预览', { exact: true })).toBeVisible()
  await expect(singleControls.getByText('共 1 项，可处理 1 项，不能处理 0 项', { exact: true })).toBeVisible()
  for (const width of [1440, 360]) {
    await page.setViewportSize({ width, height: 900 })
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await page.screenshot({ path: test.info().outputPath(`task-single-preview-${width}.png`), fullPage: true })
  }
  await page.setViewportSize({ width: 360, height: 900 })
  let singleWrites = 0
  page.on('request', request => { if (request.method() === 'POST' && new URL(request.url()).pathname === '/api/v1/tasks/bulk') singleWrites++ })
  await singleControls.getByRole('button', { name: '确认启用 1 项', exact: true }).click()
  const singleSubmission = page.waitForResponse(response => response.request().method() === 'POST' && new URL(response.url()).pathname === '/api/v1/tasks/bulk')
  await page.getByRole('alertdialog').getByRole('button', { name: '确认启用', exact: true }).click()
  expect((await singleSubmission).status()).toBe(202)
  await expect(singleControls.getByText('成功 1 项，失败 0 项，未处理 0 项')).toBeVisible({ timeout: 30000 })
  expect(singleWrites).toBe(1)
  const stored = await page.request.get(`/api/v1/tasks/${ids[0]}`)
  expect(stored.status()).toBe(200)
  expect((await stored.json()).data.enabled).toBe(true)
})

test('preserves stale-revision failures alongside the successful item receipt', async ({ page }) => {
  const prefix = `Partial ${randomBytes(5).toString('hex')}`
  const names = [`${prefix} A`, `${prefix} B`]
  await signIn(page)
  const ids = await Promise.all(names.map(name => createTask(page, name)))
  await selectTasks(page, prefix, names)
  const taskResponse = await page.request.get(`/api/v1/tasks/${ids[0]}`)
  const task = (await taskResponse.json()).data as { revision: number }
  const sessionResponse = await page.request.get('/api/v1/auth/session')
  const changed = await page.request.post(`/api/v1/tasks/${ids[0]}/pinned`, {
    headers: {
      Origin: new URL(page.url()).origin,
      'X-CSRF-Token': (await sessionResponse.json()).data.csrf_token,
      'X-Request-ID': randomBytes(16).toString('hex'),
      'Idempotency-Key': randomBytes(16).toString('hex'),
    },
    data: { revision: task.revision, pinned: true },
  })
  expect(changed.status()).toBe(200)
  const controls = page.getByRole('region', { name: '批量任务管理' })
  await controls.getByRole('button', { name: '预览', exact: true }).click()
  await expect(controls.getByText('无法处理：stale_revision', { exact: true })).toBeVisible()
  await controls.getByRole('button', { name: '确认停用 2 项', exact: true }).click()
  const submission = page.waitForRequest(request => request.method() === 'POST' && request.url().endsWith('/api/v1/tasks/bulk'))
  await page.getByRole('alertdialog').getByRole('button', { name: '确认停用', exact: true }).click()
  await expect(controls.getByText('成功 1 项，失败 1 项，未处理 0 项')).toBeVisible({ timeout: 30000 })
  const opRegion = await openSavedOperation(page, (await submission).headers()['x-request-id']!)
  await expect(opRegion.getByText('成功 1 项，失败 1 项，未处理 0 项', { exact: true })).toBeVisible({ timeout: 30000 })
  await expect(opRegion.getByText('失败 · stale_revision', { exact: true })).toBeVisible()
  await expect(opRegion.getByRole('button', { name: '查看该项记录', exact: true })).toHaveCount(2)
  await page.goto('/tasks')
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(prefix)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  for (const name of names) await page.getByRole('checkbox', { name: `选择任务 ${name}`, exact: true }).check()
  const stale = await page.request.get(`/api/v1/tasks/${ids[0]}`)
  const applied = await page.request.get(`/api/v1/tasks/${ids[1]}`)
  expect((await stale.json()).data.enabled).toBe(true)
  expect((await applied.json()).data.enabled).toBe(false)
})

test('locks a lost-response submission across remount until its original request is read', async ({ page }) => {
  const prefix = `Unknown ${randomBytes(5).toString('hex')}`
  await signIn(page)
  await createTask(page, prefix)
  await selectTasks(page, prefix, [prefix])
  let writes = 0
  let requestID = ''
  await page.route('**/api/v1/tasks/bulk', async route => {
    writes++
    requestID = route.request().headers()['x-request-id']!
    const response = await route.fetch()
    expect(response.status()).toBe(202)
    await route.abort('failed')
  })
  const controls = page.getByRole('region', { name: '批量任务管理' })
  await controls.getByRole('button', { name: '预览', exact: true }).click()
  await controls.getByRole('button', { name: '确认停用 1 项', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: '确认停用', exact: true }).click()
  await expect(controls.getByText('上次批量操作结果尚未确认，请不要重复操作', { exact: true })).toBeVisible()
  await expect(controls.getByRole('link', { name: '查看操作记录' })).toHaveCount(0)
  await selectTasks(page, prefix, [prefix])
  // Read-only preview remains usable while replacement writes are blocked.
  await expect(controls.getByRole('button', { name: '预览', exact: true })).toBeEnabled()
  await controls.getByRole('button', { name: '预览', exact: true }).click()
  await expect(controls.getByRole('heading', { name: /预览/ })).toBeVisible()
  await expect(controls.getByText('上次批量操作结果尚未确认，请不要重复操作')).toBeVisible()
  expect(writes).toBe(1)
  const record = await openSavedOperation(page, requestID)
  await expect(record.getByRole('status').filter({ hasText: '已成功' })).toBeVisible({ timeout: 30000 })
  await selectTasks(page, prefix, [prefix])
  await expect(controls.getByRole('button', { name: '预览', exact: true })).toBeEnabled()
  expect(writes).toBe(1)
})

test('expires an open confirmation and restores focus without submitting', async ({ page }) => {
  const prefix = `Expiry ${randomBytes(5).toString('hex')}`
  await signIn(page)
  await createTask(page, prefix)
  await selectTasks(page, prefix, [prefix])
  await page.clock.install()
  let writes = 0
  page.on('request', request => { if (request.method() === 'POST' && new URL(request.url()).pathname === '/api/v1/tasks/bulk') writes++ })
  let expiresAt = ''
  await page.route('**/api/v1/operations/preview', async route => {
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    expiresAt = (await response.json()).data.expires_at as string
    await route.fulfill({ response })
  })
  const controls = page.getByRole('region', { name: '批量任务管理' })
  await controls.getByRole('button', { name: '预览', exact: true }).click()
  await controls.getByRole('button', { name: '确认停用 1 项', exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toBeVisible()
  await page.clock.setSystemTime(new Date(Date.parse(expiresAt) + 2000))
  await page.clock.runFor(1100)
  await expect(dialog.getByRole('button', { name: '确认停用', exact: true })).toBeDisabled()
  await dialog.getByRole('button', { name: '返回', exact: true }).click()
  await expect(dialog).not.toBeVisible()
  expect(await page.locator('#app').getAttribute('inert')).toBeNull()
  expect(writes).toBe(0)
})
