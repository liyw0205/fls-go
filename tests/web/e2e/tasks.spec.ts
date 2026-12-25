import { randomBytes } from 'node:crypto'
import { expect, test, type Page, type Request } from '@playwright/test'
import { viewportMatrix } from './viewports'
import { openSavedOperation } from './operation-record'

async function login(page: Page) {
  await page.goto('/login')
  for (let attempt = 0; attempt < 2; attempt++) {
    await page.getByLabel('用户名', { exact: true }).fill(process.env.FLS_GO_E2E_USERNAME!)
    await page.getByLabel('密码', { exact: true }).fill(process.env.FLS_GO_E2E_PASSWORD!)
    await page.getByLabel('保持登录').check()
    const pending = page.waitForResponse(value => value.url().endsWith('/api/v1/auth/login') && value.request().method() === 'POST')
    await page.getByRole('button', { name: '登录', exact: true }).click()
    const response = await pending
    if (response.status() === 200) {
      await expect.poll(() => new URL(page.url()).pathname).toBe('/service')
      return
    }
    if (response.status() !== 429 || attempt !== 0) throw new Error(`Synthetic login failed (${response.status()})`)
    await page.waitForTimeout(61000)
  }
}

async function receipt(page: Page, write: Request) {
  const requestID = write.headers()['x-request-id']!
  expect(requestID).toMatch(/^[0-9a-f]{32}$/)
  const response = await page.request.get(`/api/v1/operations/by-request/${requestID}`)
  expect(response.status()).toBe(200)
  const value = (await response.json()).data
  expect(value.request_id).toBe(requestID)
  expect(value.state).toBe('succeeded')
  return value
}

test('creates, edits and recovers a real task without persisting commands or repeating writes', async ({ page }, testInfo) => {
  test.setTimeout(180000)
  const name = `E2E 任务 ${randomBytes(6).toString('hex')}`
  const command = `printf e2e-${randomBytes(8).toString('hex')}`
  const writes: Request[] = []
  page.on('dialog', dialog => { if (dialog.type() === 'beforeunload') void dialog.accept(); else void dialog.dismiss() })
  page.on('request', value => {
    if (['POST', 'PUT', 'PATCH', 'DELETE'].includes(value.method()) && /^\/api\/v1\/tasks(?:\/|$)/.test(new URL(value.url()).pathname)) writes.push(value)
  })
  await login(page)
  await page.goto('/tasks/new')
  await page.getByLabel('任务名称').fill(name)
  await page.getByLabel('备注').fill('可恢复的草稿')
  await page.getByLabel('命令').fill(command)
  expect(await page.evaluate(() => Object.keys(localStorage).filter(key => key.startsWith('fls-go.task-draft.v1:')).length)).toBe(1)
  expect(await page.evaluate(value => Object.values(localStorage).some(item => item.includes(value) || item.includes('"command"')), command)).toBe(false)
  await page.reload()
  await expect(page.getByLabel('任务名称')).toHaveValue(name)
  await expect(page.getByLabel('备注')).toHaveValue('可恢复的草稿')
  await expect(page.getByLabel('命令')).toHaveValue('')
  await page.getByLabel('命令').fill(command)

  const created = page.waitForResponse(value => value.request().method() === 'POST' && new URL(value.url()).pathname === '/api/v1/tasks')
  await page.getByRole('button', { name: '保存', exact: true }).click()
  const response = await created
  expect(response.status()).toBe(201)
  const original = await receipt(page, writes[0]!)
  const id: string = original.result.task.id
  expect(id).toMatch(/^task_[0-9a-f]{32}$/)
  await expect.poll(() => new URL(page.url()).pathname).toBe(`/tasks/${id}/edit`)
  await expect(page.getByLabel('任务名称')).toHaveValue(name)
  await expect(page.getByLabel('命令')).toHaveValue(command)
  expect((await receipt(page, writes[0]!)).result.task.revision).toBe(1)
  expect(writes).toHaveLength(1)

  await page.getByLabel('备注').fill('第二次保存')
  const updated = page.waitForResponse(value => value.request().method() === 'PUT' && new URL(value.url()).pathname === `/api/v1/tasks/${id}`)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  expect((await updated).status()).toBe(200)
  await expect(page.getByRole('button', { name: '保存', exact: true })).toBeDisabled()
  expect((await receipt(page, writes[1]!)).result.task.revision).toBe(2)
  expect(writes).toHaveLength(2)

  await page.getByLabel('备注').fill('响应丢失后的备注')
  await page.route(`**/api/v1/tasks/${id}`, async route => {
    if (route.request().method() !== 'PUT') return route.continue()
    const processed = await route.fetch()
    expect(processed.status()).toBe(200)
    await route.abort('failed')
  })
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '无法确认是否保存成功' })).toBeVisible()
  expect(writes).toHaveLength(3)
  expect((await receipt(page, writes[2]!)).result.task.revision).toBe(3)
  await page.unroute(`**/api/v1/tasks/${id}`)
  await page.reload()
  await expect(page.getByLabel('备注')).toHaveValue('响应丢失后的备注')
  await expect(page.getByRole('button', { name: '保存', exact: true })).toBeDisabled()
  expect(writes).toHaveLength(3)
  await page.getByRole('button', { name: '退出登录' }).click()
  await expect.poll(() => new URL(page.url()).pathname).toBe('/login')
  await login(page)
  await page.goto(`/tasks/${id}/edit`)
  await expect(page.getByLabel('备注')).toHaveValue('响应丢失后的备注')
  await expect(page.getByRole('button', { name: '保存', exact: true })).toBeDisabled()
  const record = await openSavedOperation(page, writes[2]!.headers()['x-request-id']!)
  await expect(record.locator('.operation-state')).toHaveText('已成功')
  await expect(page.getByRole('heading', { name: '操作记录', exact: true, level: 1 })).toBeVisible()
  expect(writes).toHaveLength(3)

  await page.goto('/tasks')
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(name)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await expect(page.getByRole('link', { name: `编辑任务 ${name}`, exact: true })).toBeVisible()
  const list = await page.request.get(`/api/v1/tasks?page=1&page_size=20&q=${encodeURIComponent(name)}`)
  expect(list.status()).toBe(200)
  const result = (await list.json()).data
  expect(result.total).toBe(1)
  expect(result.items[0]).toMatchObject({ id, name, command, remark: '响应丢失后的备注', revision: 3 })
  expect(writes).toHaveLength(3)
  expect(await page.evaluate(value => Object.values(localStorage).some(item => item.includes(value) || item.includes('"command"')), command)).toBe(false)
  for (const viewport of viewportMatrix) {
    await page.setViewportSize(viewport)
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  }
  await page.setViewportSize(viewportMatrix[0])
  const icon = await page.request.get('/favicon.png')
  expect(icon.status()).toBe(200)
  expect(icon.headers()['content-type']).toContain('image/png')
  await page.screenshot({ path: testInfo.outputPath('tasks-final.png'), fullPage: true })
})
