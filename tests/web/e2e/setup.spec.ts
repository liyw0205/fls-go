import type { Page } from '@playwright/test'
import { e2ePassword as password, e2eUsername as username, expect, startServer, test } from './fixtures'

async function fits(page: Page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
}

// /setup is the only route reached before any account exists, so it cannot use
// the shared fixture (which creates the admin). Start a bare instance instead.
for (const width of [360, 1280]) {
  test(`creates the first administrator at ${width}px without repeating the write`, async ({ page }) => {
    test.setTimeout(90_000)
    await page.setViewportSize({ width, height: 800 })
    const server = await startServer(true, false)
    try {
      await page.goto(server.baseURL)
      await expect(page).toHaveURL(/\/setup$/)
      await expect(page.getByRole('heading', { name: '初始化管理员账户' })).toBeVisible()
      await fits(page)
      // Invalid input is rejected before any request; the form does not clear.
      await page.getByLabel('用户名', { exact: true }).fill('ab')
      await page.getByLabel('密码', { exact: true }).fill('short')
      await page.getByLabel('再次输入密码', { exact: true }).fill('other')
      await page.getByRole('button', { name: '创建管理员账户' }).click()
      await expect(page.getByText('用户名需为 3 至 32 位', { exact: false })).toBeVisible()
      await expect(page.getByText('两次输入的密码不一致。')).toBeVisible()
      await expect(page.getByRole('heading', { name: '初始化管理员账户' })).toBeVisible()
      expect(await page.evaluate(async () => (await (await fetch('/api/v1/auth/setup')).json()).data.required)).toBe(true)

      // The real setup commits, then the browser loses the answer. The client
      // re-reads the server state, confirms the account exists and moves to
      // login without offering a second create.
      let writes = 0
      await page.route('**/api/v1/auth/setup', async route => {
        if (route.request().method() !== 'POST') return route.continue()
        writes++
        const response = await route.fetch()
        expect(response.status()).toBe(201)
        await route.abort('failed')
      })
      await page.getByLabel('用户名', { exact: true }).fill(username)
      await page.getByLabel('密码', { exact: true }).fill(password)
      await page.getByLabel('再次输入密码', { exact: true }).fill(password)
      await fits(page)
      await page.getByRole('button', { name: '创建管理员账户' }).click()
      await expect(page).toHaveURL(/\/login(\?|$)/)
      await expect(page.getByText('账户可能已创建，但系统没有确认成功。请直接登录，不要重复创建。')).toBeVisible()
      await expect(page.getByRole('button', { name: '创建管理员账户' })).toHaveCount(0)
      expect(writes).toBe(1)
      await fits(page)

      // The account is real: a normal login reaches the authenticated shell.
      await page.getByLabel('用户名', { exact: true }).fill(username)
      await page.getByLabel('密码', { exact: true }).fill(password)
      const login = page.waitForResponse(r => r.url().endsWith('/api/v1/auth/login') && r.request().method() === 'POST')
      await page.getByRole('button', { name: '登录', exact: true }).click()
      expect((await login).status()).toBe(200)
      await expect(page).toHaveURL(/\/onboarding(\?|$)/)
      expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]))).not.toContain(password)
      await fits(page)
    } finally {
      await server.stop()
    }
  })
}
