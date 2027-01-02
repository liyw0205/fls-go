import { randomBytes } from 'node:crypto'
import type { Page } from '@playwright/test'
import { expect, test } from './fixtures'
import { openSavedOperation } from './operation-record'
import { responsiveWidths } from './viewports'

async function signIn(page: Page): Promise<void> {
  await page.goto('/tasks')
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
  for (const width of responsiveWidths) {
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
  await expect(controls.getByText('无法处理：任务内容已变化，请刷新页面后再试。', { exact: true })).toBeVisible()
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

test('keeps the selection across pages and selects all filtered tasks in one bulk run', async ({ page }) => {
  const prefix = `CrossPage ${randomBytes(4).toString('hex')}`
  await signIn(page)
  const names = Array.from({ length: 21 }, (_, index) => `${prefix} ${String(index + 1).padStart(2, '0')}`)
  await Promise.all(names.map(name => createTask(page, name)))
  await page.goto('/tasks')
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(prefix)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await expect(page.getByRole('status').filter({ hasText: `共 ${names.length} 项` })).toBeVisible()

  const summary = page.locator('.selected-summary')
  const rowChecks = page.locator('.task-row input[type="checkbox"]')
  await rowChecks.first().check()
  await rowChecks.nth(1).check()
  await expect(summary).toHaveText('已选 2 项')
  await page.getByRole('button', { name: '下一页' }).click()
  await expect(summary).toHaveText('已选 2 项（含其他页 2 项）')
  await rowChecks.first().check()
  await expect(summary).toHaveText('已选 3 项（含其他页 2 项）')

  await page.getByRole('button', { name: /全选筛选结果/ }).click()
  await expect(summary).toHaveText('已选 21 项（含其他页 20 项）')

  const controls = page.getByRole('region', { name: '批量任务管理' })
  await controls.getByRole('button', { name: '预览', exact: true }).click()
  await expect(controls.getByText('共 21 项，可处理 21 项，不能处理 0 项', { exact: true })).toBeVisible()
  let writes = 0
  page.on('request', request => { if (request.method() === 'POST' && new URL(request.url()).pathname === '/api/v1/tasks/bulk') writes++ })
  const submission = page.waitForResponse(response => response.request().method() === 'POST' && response.url().endsWith('/api/v1/tasks/bulk'))
  await controls.getByRole('button', { name: '确认停用 21 项', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: '确认停用', exact: true }).click()
  expect((await submission).status()).toBe(202)
  await expect.poll(async () => {
    const response = await page.request.get('/api/v1/tasks', { params: { page: 1, page_size: 100, q: prefix } })
    const items = (await response.json()).data.items as Array<{ enabled: boolean }>
    return items.filter(task => !task.enabled).length
  }, { timeout: 30000 }).toBe(21)
  expect(writes).toBe(1)

  // Changing the filter clears the retained cross-page selection.
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(`${prefix} 0`)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await expect(summary).toHaveCount(0)
  await expect(page.getByRole('region', { name: '批量任务管理' })).toHaveCount(0)
})
