import { randomBytes } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'
import { openSavedOperation } from './operation-record'

const username = process.env.FLS_GO_E2E_USERNAME!
const password = process.env.FLS_GO_E2E_PASSWORD!
async function signIn(page: Page) {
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

async function createCollection(page: Page, name: string) {
  await page.goto('/collections')
  await page.getByRole('button', { name: '新建合集', exact: true }).click()
  await page.getByLabel('合集名称', { exact: true }).fill(name)
  await page.getByLabel('合集备注', { exact: true }).fill('定时任务\n合成测试数据')
  await page.getByRole('button', { name: '预览合集变更', exact: true }).click()
  await expect(page.getByRole('heading', { name: '合集变更预览', exact: true })).toBeVisible()
  await page.getByRole('button', { name: '新建合集确认', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: '确认新建合集', exact: true }).click()
  await expect(page).toHaveURL(/\/collections\/collection_[a-f0-9]{32}$/)
  return new URL(page.url()).pathname.split('/').at(-1)!
}
async function headers(page: Page) {
  const response = await page.request.get('/api/v1/auth/session')
  expect(response.status()).toBe(200)
  return { Origin: new URL(page.url()).origin, 'X-CSRF-Token': (await response.json()).data.csrf_token as string,
    'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') }
}
async function createTask(page: Page, name: string, collectionID: string | null = null) {
  const response = await page.request.post('/api/v1/tasks', { headers: await headers(page), data: {
    name, remark: '合成任务', command: 'true', cron: '', config_path: null, collection_id: collectionID, proxy_id: null,
    enabled: true, pinned: false, env: {}, notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 60 },
  } })
  expect(response.status()).toBe(201)
  return (await response.json()).data.result.task.id as string
}
async function bulk(page: Page, action: string) {
  const returnUrl = page.url()
  const controls = page.getByRole('region', { name: '批量任务管理' })
  await controls.getByRole('button', { name: '预览', exact: true }).click()
  await expect(controls.getByRole('heading', { name: `${action}预览`, exact: true })).toBeVisible()
  await controls.getByRole('button', { name: `确认${action} 1 项`, exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: `确认${action}`, exact: true }).click()
  await expect(controls.getByText('成功 1 项，失败 0 项，未处理 0 项', { exact: true })).toBeVisible({ timeout: 30000 })
  await page.goto(returnUrl)
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible()
}

test('creates, edits, moves members and deletes only the collection through real receipts', async ({ page }) => {
  const prefix = `合集 ${randomBytes(5).toString('hex')}`
  await signIn(page)
  const id = await createCollection(page, prefix)
  const taskID = await createTask(page, `${prefix} 成员`)
  await page.getByRole('button', { name: '编辑合集', exact: true }).click()
  await page.getByLabel('合集名称', { exact: true }).fill(`${prefix} 编辑`)
  await page.getByRole('button', { name: '预览合集变更', exact: true }).click()
  await page.getByRole('button', { name: '编辑合集确认', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: '确认编辑合集', exact: true }).click()
  await expect(page.getByRole('heading', { level: 1 })).toHaveText(`${prefix} 编辑`)
  await page.getByRole('tab', { name: '添加任务', exact: true }).click()
  await page.getByRole('button', { name: '打开搜索任务', exact: true }).click()
  await page.getByRole('dialog', { name: '搜索任务' }).getByRole('searchbox').fill(prefix)
  await page.getByRole('dialog', { name: '搜索任务' }).getByRole('button', { name: '搜索', exact: true }).click()
  await page.getByRole('checkbox', { name: `选择任务 ${prefix} 成员`, exact: true }).check()
  await bulk(page, '移动到合集')
  const moved = await page.request.get(`/api/v1/tasks/${taskID}`)
  expect((await moved.json()).data.collection_id).toBe(id)
  await page.getByRole('tab', { name: '成员', exact: true }).click()
  await expect(page.getByRole('checkbox', { name: `选择任务 ${prefix} 成员`, exact: true })).toBeVisible()
  await expect(page.getByText(/1 项成员/)).toBeVisible()
  for (const width of [1440, 1280, 1024, 430, 390, 360]) {
    await page.setViewportSize({ width, height: 900 })
    const navigation = page.locator('.main-navigation').getByRole('link', { name: '合集', exact: true, includeHidden: true })
    await expect(navigation).toHaveClass(/router-link-active/)
    await expect(navigation).toHaveAttribute('aria-current', 'page')
    await expect(page.locator('.section-tabs')).toHaveCount(0)
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await page.screenshot({ path: test.info().outputPath(`collection-members-${width}.png`), fullPage: true })
  }
  await page.getByRole('link', { name: '任务列表', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/tasks\\?collection_id=${id}$`))
  await expect(page.getByRole('heading', { name: `${prefix} 成员`, exact: true })).toBeVisible()
  await page.goto(`/collections/${id}`)
  await page.getByRole('button', { name: '删除合集', exact: true }).click()
  await page.getByRole('button', { name: '预览合集变更', exact: true }).click()
  await page.getByRole('button', { name: '删除合集确认', exact: true }).click()
  await expect(page.getByRole('alertdialog').getByText('解除 1 项任务归属，保留任务与运行记录。', { exact: true })).toBeVisible()
  await page.getByRole('alertdialog').getByRole('button', { name: '确认删除合集', exact: true }).click()
  await expect(page).toHaveURL(/\/collections$/)
  const retained = await page.request.get(`/api/v1/tasks/${taskID}`)
  expect(retained.status()).toBe(200)
  expect((await retained.json()).data.collection_id).toBeNull()
  await page.goto(`/collections/${id}`)
  await expect(page.getByText('合集已删除或不存在。', { exact: true })).toBeVisible()
})

test('selects a paginated destination from the task list then removes the same membership', async ({ page }) => {
  const prefix = `选择 ${randomBytes(5).toString('hex')}`
  await signIn(page)
  const id = await createCollection(page, prefix)
  const taskID = await createTask(page, `${prefix} 任务`)
  await page.goto(`/tasks?q=${encodeURIComponent(prefix)}`)
  await page.getByRole('checkbox', { name: `选择任务 ${prefix} 任务`, exact: true }).check()
  await page.getByRole('combobox', { name: '批量操作', exact: true }).selectOption('move')
  const picker = page.locator('.task-bulk .collection-picker')
  await picker.locator('summary').click()
  await picker.getByRole('searchbox', { name: '搜索合集', exact: true }).fill(prefix)
  await picker.getByRole('button', { name: '搜索合集', exact: true }).click()
  await picker.getByRole('radio', { name: new RegExp(prefix) }).click()
  await expect(picker.locator('summary')).toContainText(prefix)
  await bulk(page, '移动到合集')
  await page.goto(`/collections/${id}`)
  await page.getByRole('checkbox', { name: `选择任务 ${prefix} 任务`, exact: true }).check()
  await bulk(page, '移出合集')
  await page.goto(`/collections/${id}`)
  await page.getByRole('tab', { name: '成员', exact: true }).click()
  await expect(page.getByText(/该合集暂无成员|没有符合条件的成员/)).toBeVisible()
  const retained = await page.request.get(`/api/v1/tasks/${taskID}`)
  expect(retained.status()).toBe(200)
  expect((await retained.json()).data.collection_id).toBeNull()
})

test('preserves a lost create response through reload and resolves only the original operation', async ({ page }) => {
  const name = `未知 ${randomBytes(5).toString('hex')}`
  await signIn(page)
  await page.goto('/collections')
  await page.getByRole('button', { name: '新建合集', exact: true }).click()
  await page.getByLabel('合集名称', { exact: true }).fill(name)
  await page.getByRole('button', { name: '预览合集变更', exact: true }).click()
  await page.getByRole('button', { name: '新建合集确认', exact: true }).click()
  let writes = 0
  let requestID = ''
  await page.route('**/api/v1/collections', async route => {
    if (route.request().method() !== 'POST') { await route.continue(); return }
    writes++
    requestID = route.request().headers()['x-request-id']!
    const response = await route.fetch()
    expect(response.status()).toBe(201)
    await route.abort('failed')
  })
  // Hold status lookups pending so the embedded OperationPanel cannot immediately resolve the reference.
  let releaseLookups!: () => void
  const lookupGate = new Promise<void>(resolve => { releaseLookups = resolve })
  await page.route('**/api/v1/operations/by-request/**', async route => {
    await lookupGate
    await route.continue()
  })
  await page.getByRole('alertdialog').getByRole('button', { name: '确认新建合集', exact: true }).click()
  await expect(page.getByText('上次合集操作结果尚未确认，请不要重复操作', { exact: true })).toBeVisible()
  await page.reload()
  await page.getByRole('button', { name: '新建合集', exact: true }).click()
  await expect(page.getByText('上次合集操作结果尚未确认，请不要重复操作', { exact: true })).toBeVisible()
  // Read-only preview is no longer locked by an unresolved write; writes stay locked.
  await expect(page.getByRole('button', { name: '预览合集变更', exact: true })).toBeEnabled()
  await page.getByLabel('合集名称', { exact: true }).fill(`${name}-只读预览`)
  await page.getByRole('button', { name: '预览合集变更', exact: true }).click()
  await expect(page.getByRole('heading', { name: '合集变更预览' })).toBeVisible()
  await expect(page.getByRole('button', { name: '新建合集确认', exact: true })).toBeDisabled()
  expect(writes).toBe(1)
  releaseLookups()
  await page.unroute('**/api/v1/operations/by-request/**')
  const record = await openSavedOperation(page, requestID)
  await expect(record.locator('.operation-state')).toHaveText('已成功', { timeout: 30000 })
  await page.goto(`/collections?q=${encodeURIComponent(name)}`)
  await expect(page.getByRole('list', { name: '合集列表', exact: true }).getByRole('link', { name, exact: true })).toHaveCount(1)
  expect(writes).toBe(1)
})

test('searches and selects destinations beyond the first hundred collections', async ({ page }) => {
  const prefix = `分页 ${randomBytes(5).toString('hex')}`
  await signIn(page)
  const writeHeaders = await headers(page)
  for (let index = 0; index < 106; index++) {
    const response = await page.request.post('/api/v1/collections', { headers: { ...writeHeaders,
      'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') }, data: { name: `${prefix} ${index}`, remark: '' } })
    expect(response.status()).toBe(201)
  }
  const lastResponse = await page.request.get('/api/v1/collections', { params: { q: prefix, page: 6, page_size: 20 } })
  const target = (await lastResponse.json()).data.items[0] as { id: string; name: string }
  const taskID = await createTask(page, `${prefix} 任务`)
  await page.goto(`/tasks?q=${encodeURIComponent(prefix)}`)
  await page.getByRole('checkbox', { name: `选择任务 ${prefix} 任务`, exact: true }).check()
  await page.getByRole('combobox', { name: '批量操作', exact: true }).selectOption('move')
  const picker = page.locator('.task-bulk .collection-picker')
  await picker.locator('summary').click()
  await picker.getByRole('searchbox', { name: '搜索合集', exact: true }).fill(prefix)
  await picker.getByRole('button', { name: '搜索合集', exact: true }).click()
  await expect(picker.getByText('共 106 项，第 1 / 6 页', { exact: true })).toBeVisible()
  for (let pageNumber = 2; pageNumber <= 6; pageNumber++) {
    await picker.getByRole('button', { name: '下一页合集', exact: true }).click()
    await expect(picker.getByText(`共 106 项，第 ${pageNumber} / 6 页`, { exact: true })).toBeVisible()
  }
  await picker.getByRole('radio', { name: `${target.name} 0 项`, exact: true }).click()
  await expect(picker.locator('summary')).toContainText(target.name)
  await bulk(page, '移动到合集')
  const task = await page.request.get(`/api/v1/tasks/${taskID}`)
  expect((await task.json()).data.collection_id).toBe(target.id)
})
