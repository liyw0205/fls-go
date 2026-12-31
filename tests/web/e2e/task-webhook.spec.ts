import { randomBytes } from 'node:crypto'
import { request as playwrightRequest } from '@playwright/test'
import { e2ePassword, expect, test } from './fixtures'

test('issues a webhook from the task editor, triggers it over HTTP and revokes it', async ({ page, request }) => {
  const name = `Hook ${randomBytes(4).toString('hex')}`
  await page.goto('/tasks/new')
  await page.getByLabel(/任务名称/).fill(name)
  await page.getByLabel(/^命令/).fill('true')
  await page.getByRole('button', { name: /保存/ }).click()
  await expect(page).toHaveURL(/\/tasks\/(?:task_)?[0-9a-f]{32}\/edit/)
  const taskURL = page.url()
  const taskID = taskURL.split('/').filter(Boolean).at(-2)!

  const card = page.getByRole('region', { name: /Webhook/ }).or(page.locator('.task-webhook'))
  await expect(card).toContainText('当前未配置')
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), { message: 'Task editor must fit the phone viewport before issuing a webhook' }).toBe(true)
  const session = await request.get('/api/v1/auth/session')
  expect(session.status()).toBe(200)

  // Wrong password must be rejected without leaving a webhook behind.
  const bad = await request.post(`/api/v1/tasks/${taskID}/webhook`, {
    headers: { Origin: new URL(taskURL).origin, 'Content-Type': 'application/json' },
    data: { current_password: 'definitely-wrong-password', revision: (await session.json()).data.revision ?? 1 },
  })
  expect([401, 403].includes(bad.status())).toBeTruthy()

  // Issue through the UI with the fixture credential.
  await page.locator('#webhook-password').fill(e2ePassword)
  await page.getByRole('button', { name: '生成 Webhook' }).click()
  const urlInput = page.locator('#webhook-url')
  await expect(urlInput).toBeVisible()
  const triggerURL = await urlInput.inputValue()
  expect(triggerURL).toMatch(/\/api\/v1\/webhooks\/[0-9a-f]{64}$/)
  // The long URL and action buttons must stay inside the phone viewport.
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), { message: 'Task editor with a webhook URL must not overflow horizontally' }).toBe(true)

  // External trigger without any session cookie.
  const anonymous = await playwrightRequest.newContext()
  const fired = await anonymous.post(triggerURL, { data: { source: 'e2e' } })
  expect(fired.status()).toBe(202)
  const run = (await fired.json()).data
  expect(run.run_id).toMatch(/^run_[0-9a-f]{32}$|^[0-9a-f]{32}$/)

  // The admin can read the triggered run through the normal API.
  await expect.poll(async () => {
    const detail = await request.get(`/api/v1/runs/${run.run_id}`)
    return detail.status() === 200
  }, { timeout: 30000 }).toBe(true)

  // Rotate through the UI invalidates the old URL, revoke closes it.
  await page.locator('#webhook-password').fill(e2ePassword)
  await page.getByRole('button', { name: '重新生成' }).click()
  await expect.poll(async () => page.locator('#webhook-url').inputValue()).not.toBe(triggerURL)
  const rotated = await page.locator('#webhook-url').inputValue()
  expect((await anonymous.post(triggerURL, { data: {} })).status()).toBe(404)
  await page.locator('#webhook-password').fill(e2ePassword)
  await page.getByRole('button', { name: '删除' }).click()
  await expect(card).toContainText('当前未配置')
  expect((await anonymous.post(rotated, { data: {} })).status()).toBe(404)
})
