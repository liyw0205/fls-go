import { randomBytes } from 'node:crypto'
import { expect, test, type Locator, type Page, type Request } from '@playwright/test'

type TaskRecord = { id: string; name: string; command: string; enabled: boolean; pinned: boolean; revision: number }

async function signIn(page: Page): Promise<void> {
  await page.context().clearCookies()
  await page.goto('/login')
  const username = process.env.FLS_GO_E2E_USERNAME!, password = process.env.FLS_GO_E2E_PASSWORD!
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
    await page.getByRole('button', { name: '跳过并继续', exact: true }).click()
    await page.getByRole('button', { name: '跳过并完成', exact: true }).click()
  }
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()
}

async function createTask(page: Page, name: string): Promise<TaskRecord> {
  const session = await page.request.get('/api/v1/auth/session')
  expect(session.status()).toBe(200)
  const response = await page.request.post('/api/v1/tasks', {
    headers: {
      Origin: new URL(page.url()).origin,
      'X-CSRF-Token': (await session.json()).data.csrf_token,
      'X-Request-ID': randomBytes(16).toString('hex'),
      'Idempotency-Key': randomBytes(16).toString('hex'),
    },
    data: {
      name, remark: '隔离单项菜单验证', command: 'printf synthetic-task', cron: '', config_path: null,
      collection_id: null, proxy_id: null, enabled: true, pinned: false, env: {},
      notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 60 },
    },
  })
  expect(response.status()).toBe(201)
  return (await response.json()).data.result.task as TaskRecord
}

function rowFor(page: Page, id: string): Locator {
  return page.locator(`[data-task-id="${id}"]`).first()
}

async function readTask(page: Page, id: string): Promise<{ status: number; task?: TaskRecord }> {
  const response = await page.request.get(`/api/v1/tasks/${id}`)
  return { status: response.status(), ...(response.ok() ? { task: (await response.json()).data as TaskRecord } : {}) }
}

async function applyMenuAction(page: Page, task: TaskRecord, action: string, _previewTitle: string, _confirmLabel: string, _dialogLabel: string) {
  await page.locator(`[data-task-id=\"${task.id}\"]`).getByRole('button', { name: `更多任务操作 ${task.name}`, exact: true }).click()
  const menu = page.locator(`#task-menu-${task.id}`)
  await expect(menu).toBeVisible()
  if (action === '删除') {
    await menu.getByRole('button', { name: '删除', exact: true }).click()
    const dialog = page.getByRole('alertdialog')
    await expect(dialog).toBeVisible()
    const submission = page.waitForResponse(response => response.request().method() === 'DELETE'
      && new URL(response.url()).pathname === `/api/v1/tasks/${task.id}`)
    await dialog.getByRole('button', { name: '确认删除', exact: true }).click()
    const response = await submission
    expect(response.status()).toBe(200)
    const requestID = response.headers()['x-request-id'] ?? (await response.json()).data.request_id
    await expect.poll(async () => (await readTask(page, task.id)).status, { timeout: 30000 }).toBe(404)
    return { request_id: String(requestID) }
  }

  const expectedPath: Record<string, string> = {
    '启用': `/api/v1/tasks/${task.id}/enabled`,
    '停用': `/api/v1/tasks/${task.id}/enabled`,
    '置顶': `/api/v1/tasks/${task.id}/pinned`,
    '取消置顶': `/api/v1/tasks/${task.id}/pinned`,
    '复制': `/api/v1/tasks/${task.id}/copy`,
  }
  const writes: Request[] = []
  const listener = (request: Request) => {
    const url = new URL(request.url())
    if (url.origin === new URL(page.url()).origin && url.pathname === expectedPath[action] && request.method() === 'POST') writes.push(request)
  }
  page.on('request', listener)
  await menu.getByRole('button', { name: action, exact: true }).click()
  await expect.poll(() => writes.length, { timeout: 30000 }).toBe(1)
  page.off('request', listener)
  const write = writes[0]!
  expect(page.getByRole('alertdialog')).toHaveCount(0)
  const receiptResponse = await page.request.get(`/api/v1/operations/by-request/${write.headers()['x-request-id']}`)
  expect(receiptResponse.status()).toBe(200)
  const original = (await receiptResponse.json()).data
  const kindMap: Record<string, string> = { '启用': 'tasks.enabled', '停用': 'tasks.enabled', '置顶': 'tasks.pinned', '取消置顶': 'tasks.pinned', '复制': 'tasks.copy' }
  expect(original).toMatchObject({ kind: kindMap[action], state: 'succeeded' })
  return { request_id: write.headers()['x-request-id']! }
}

test('runs every single-task menu action through preview, confirmation and durable receipts', async ({ page }) => {
  const name = `Single ${randomBytes(6).toString('hex')}`
  await signIn(page)
  const task = await createTask(page, name)
  await page.goto('/tasks')
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(name)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await expect(rowFor(page, task.id)).toBeVisible()

  const disabled = await applyMenuAction(page, task, '停用', '停用预览', '确认停用 1 项', '确认停用')
  expect((await readTask(page, task.id)).task?.enabled).toBe(false)
  const disabledReceipt = (await (await page.request.get(`/api/v1/operations/by-request/${disabled.request_id}`)).json()).data
  expect(disabledReceipt).toMatchObject({ state: 'succeeded', kind: 'tasks.enabled', result: { task: { id: task.id, enabled: false } } })

  const enabled = await applyMenuAction(page, task, '启用', '启用预览', '确认启用 1 项', '确认启用')
  expect((await readTask(page, task.id)).task?.enabled).toBe(true)
  const enabledReceipt = (await (await page.request.get(`/api/v1/operations/by-request/${enabled.request_id}`)).json()).data
  expect(enabledReceipt).toMatchObject({ state: 'succeeded', kind: 'tasks.enabled', result: { task: { id: task.id, enabled: true } } })

  const pinned = await applyMenuAction(page, task, '置顶', '置顶预览', '确认置顶 1 项', '确认置顶')
  expect((await readTask(page, task.id)).task?.pinned).toBe(true)
  const pinReceipt = (await (await page.request.get(`/api/v1/operations/by-request/${pinned.request_id}`)).json()).data
  expect(pinReceipt).toMatchObject({ state: 'succeeded', kind: 'tasks.pinned', result: { task: { id: task.id, pinned: true } } })

  const unpinned = await applyMenuAction(page, task, '取消置顶', '取消置顶预览', '确认取消置顶 1 项', '确认取消置顶')
  expect((await readTask(page, task.id)).task?.pinned).toBe(false)
  const unpinReceipt = (await (await page.request.get(`/api/v1/operations/by-request/${unpinned.request_id}`)).json()).data
  expect(unpinReceipt).toMatchObject({ state: 'succeeded', kind: 'tasks.pinned', result: { task: { id: task.id, pinned: false } } })

  const copied = await applyMenuAction(page, task, '复制', '复制预览', '确认复制 1 项', '确认复制')
  const copyReceipt = (await (await page.request.get(`/api/v1/operations/by-request/${copied.request_id}`)).json()).data
  expect(copyReceipt.state).toBe('succeeded')
  expect(copyReceipt.kind).toBe('tasks.copy')
  const copy = copyReceipt.result.task as TaskRecord
  expect(copy).toMatchObject({ name, command: task.command, enabled: true, pinned: false })
  expect(copy.id).not.toBe(task.id)
  const list = await page.request.get('/api/v1/tasks', { params: { page: 1, page_size: 100, q: name } })
  expect(list.status()).toBe(200)
  const copies = (await list.json()).data.items as TaskRecord[]
  expect(copies).toHaveLength(2)
  expect(copies.map(value => value.id)).toEqual(expect.arrayContaining([task.id, copy.id]))

  const deleted = await applyMenuAction(page, task, '删除', '删除预览', '确认删除所选任务', '确认删除')
  const deleteReceipt = (await (await page.request.get(`/api/v1/operations/by-request/${deleted.request_id}`)).json()).data
  expect(deleteReceipt.state).toBe('succeeded')
  expect(await readTask(page, task.id)).toMatchObject({ status: 404 })
  expect((await readTask(page, copy.id)).status).toBe(200)
  await expect(rowFor(page, task.id)).toHaveCount(0)
  await page.reload()
  await expect(rowFor(page, copy.id)).toBeVisible()
})
