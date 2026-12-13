import { randomBytes } from 'node:crypto'
import { expect, test, type Locator, type Page, type Request } from '@playwright/test'

type TaskRecord = { id: string; name: string; command: string; enabled: boolean; pinned: boolean; revision: number }

async function signIn(page: Page): Promise<void> {
  await page.goto('/login')
  await page.getByLabel('用户名', { exact: true }).fill(process.env.FLS_GO_E2E_USERNAME!)
  await page.getByLabel('密码', { exact: true }).fill(process.env.FLS_GO_E2E_PASSWORD!)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await expect.poll(() => new URL(page.url()).pathname).not.toBe('/login')
  if (new URL(page.url()).pathname === '/onboarding') {
    await page.getByRole('button', { name: '跳过并继续', exact: true }).click()
    await page.getByRole('button', { name: '跳过并完成', exact: true }).click()
  }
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
  return page.getByRole('list', { name: '任务列表' }).locator('li').filter({ hasText: id })
}

async function readTask(page: Page, id: string): Promise<{ status: number; task?: TaskRecord }> {
  const response = await page.request.get(`/api/v1/tasks/${id}`)
  return { status: response.status(), ...(response.ok() ? { task: (await response.json()).data as TaskRecord } : {}) }
}

async function applyMenuAction(page: Page, task: TaskRecord, menuLabel: string, previewTitle: string, confirmLabel: string, dialogLabel: string) {
  const row = rowFor(page, task.id)
  await expect(row).toBeVisible()
  await row.getByRole('button', { name: `更多任务操作 ${task.name}`, exact: true }).click()

  const previewResponse = page.waitForResponse(response => response.request().method() === 'POST'
    && new URL(response.url()).pathname === '/api/v1/operations/preview')
  await row.getByRole('group', { name: `${task.name}操作` }).getByRole('button', { name: menuLabel, exact: true }).click()
  const preview = await previewResponse
  expect(preview.status()).toBe(200)

  const controls = page.getByRole('region', { name: '批量任务管理' })
  await expect(controls.getByText(previewTitle, { exact: true })).toBeVisible()
  await expect(controls.getByText('提交 1 项，可应用 1 项，不可应用 0 项', { exact: true })).toBeVisible()
  await expect(controls.getByText(task.id, { exact: true })).toBeVisible()
  await expect(controls.getByText('可应用', { exact: true })).toBeVisible()
  const writes: string[] = []
  const listener = (request: Request) => {
    if (request.method() === 'POST' && new URL(request.url()).pathname === '/api/v1/tasks/bulk') {
      writes.push(request.headers()['x-request-id'] ?? '')
    }
  }
  page.on('request', listener)
  await controls.getByRole('button', { name: confirmLabel, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toBeVisible()
  const submission = page.waitForResponse(response => response.request().method() === 'POST'
    && new URL(response.url()).pathname === '/api/v1/tasks/bulk')
  await dialog.getByRole('button', { name: dialogLabel, exact: true }).click()
  const response = await submission
  page.off('request', listener)
  expect(response.status()).toBe(202)
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatch(/^[0-9a-f]{32}$/)

  const requestID = writes[0]!
  await expect.poll(async () => {
    const original = await page.request.get(`/api/v1/operations/by-request/${requestID}`)
    if (original.status() !== 200) return null
    const operation = (await original.json()).data
    return operation.state
  }, { timeout: 30000 }).toBe('succeeded')
  const original = (await (await page.request.get(`/api/v1/operations/by-request/${requestID}`)).json()).data
  expect(original).toMatchObject({ request_id: requestID, kind: 'tasks.bulk', state: 'succeeded' })
  const jobID = original.result.job_id as string
  await expect.poll(async () => {
    const response = await page.request.get(`/api/v1/jobs/${jobID}`)
    if (response.status() !== 200) return null
    const value = (await response.json()).data
    return value.status
  }, { timeout: 30000 }).toBe('succeeded')
  const completedJob = (await (await page.request.get(`/api/v1/jobs/${jobID}`)).json()).data
  expect(completedJob.result).toMatchObject({ total: 1, applied: 1, failed: 0, unprocessed: 0, items: [{ id: task.id, state: 'succeeded' }] })

  const receiptPanel = page.getByRole('region', { name: '原操作回执' })
  await expect(receiptPanel.getByText('成功 1 项，失败 0 项，未处理 0 项', { exact: true })).toBeVisible({ timeout: 30000 })
  await expect(receiptPanel.getByRole('button', { name: '查询该项回执', exact: true })).toHaveCount(1)
  await controls.getByRole('button', { name: '刷新任务列表', exact: true }).click()
  return completedJob.result.items[0] as { request_id: string }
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
  expect(deleteReceipt).toMatchObject({ state: 'succeeded', kind: 'tasks.delete', result: { task_id: task.id, deleted: true, history_retained: true } })
  expect(await readTask(page, task.id)).toMatchObject({ status: 404 })
  expect((await readTask(page, copy.id)).status).toBe(200)
  await expect(rowFor(page, task.id)).toHaveCount(0)
  await expect(rowFor(page, copy.id)).toBeVisible()
})
