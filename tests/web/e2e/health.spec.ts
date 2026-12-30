import type { Page } from '@playwright/test'
import { expect, test } from './fixtures'
import { viewportMatrix } from './viewports'

const username = process.env.FLS_GO_E2E_USERNAME!
const password = process.env.FLS_GO_E2E_PASSWORD!
const requestId = 'a'.repeat(32)

async function login(page: Page) {
  await page.context().clearCookies()
  await page.goto('/login')
  await submitLogin(page)
  await expect(page).toHaveURL(/\/service$/)
  await expect(page.getByRole('status')).toHaveText('已连接')
}

async function submitLogin(page: Page) {
  await page.getByLabel('用户名', { exact: true }).fill(username)
  await page.getByLabel('密码', { exact: true }).fill(password)
  await page.getByLabel('保持登录').check()
  const result = page.waitForResponse(response => response.url().endsWith('/api/v1/auth/login') && response.request().method() === 'POST')
  await page.getByRole('button', { name: '登录' }).click()
  expect((await result).status()).toBe(200)
}

async function openOperations(page: Page) {
  const menu = page.getByRole('button', { name: '打开导航' })
  if (await menu.isVisible()) await menu.click()
  await page.goto(`/operations?request_id=${requestId}`)
  await expect(page).toHaveURL(/\/login\?return=/)
  expect(new URL(page.url()).searchParams.get('return')).toBe(`/operations?request_id=${requestId}`)
}

test('logs into the isolated service, displays live health, and logs out', async ({ page }, testInfo) => {
  await page.context().clearCookies()
  await page.goto('/login')
  await submitLogin(page)
  await expect(page).toHaveURL(/\/service$/)
  await expect(page.getByRole('status')).toHaveText('已连接')
  const cookie = (await page.context().cookies()).find(value => value.name === 'fls_session')
  expect(cookie).toMatchObject({ httpOnly: true, sameSite: 'Lax', path: '/api/v1' })
  // Auth material must stay out of browser storage; the i18n locale choice and
  // operation references are intentional local preferences.
  expect(await page.evaluate(() => Object.keys(localStorage).filter(key => !key.startsWith('fls-go.references.v1:') && key !== 'fls-go.locale'))).toEqual([])
  expect(await page.evaluate(() => Object.keys(sessionStorage).every(key => key === 'vue-router:scroll'))).toBe(true)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)

  const menu = page.getByRole('button', { name: '打开导航' })
  if (await menu.isVisible()) {
    await menu.click()
    const drawer = page.getByRole('dialog', { name: '主导航' })
    await expect(drawer).toBeVisible()
    await expect(page.locator('.workspace')).toHaveAttribute('inert', '')
    await page.keyboard.press('Escape')
    await expect(menu).toBeFocused()
  }

  for (const viewport of viewportMatrix) {
    await page.setViewportSize(viewport)
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await page.screenshot({ path: testInfo.outputPath(`viewports/${viewport.width}x${viewport.height}/authenticated.png`), fullPage: true })
  }
  await page.setViewportSize(viewportMatrix[0])
  await page.getByRole('button', { name: '退出登录' }).click()
  await expect(page).toHaveURL(/\/login$/)
  await expect.poll(async () => (await page.context().cookies()).some(value => value.name === 'fls_session')).toBe(false)
})

test('expires a cookie session, preserves a safe original request reference, and requires manual login', async ({ page, request }) => {
  await login(page)
  const mutations: string[] = []
  page.on('request', value => { if (['POST', 'PUT', 'PATCH', 'DELETE'].includes(value.method())) mutations.push(new URL(value.url()).pathname) })
  await page.context().clearCookies()
  await openOperations(page)
  await expect(page).toHaveURL(/\/login\?return=/)
  expect(new URL(page.url()).searchParams.get('return')).toBe(`/operations?request_id=${requestId}`)

  await submitLogin(page)
  await expect.poll(() => new URL(page.url()).pathname + new URL(page.url()).search).toBe(`/operations?request_id=${requestId}`)
  await expect(page.getByRole('alert')).toContainText('没有找到对应的操作或内容')
  expect(mutations.filter(path => path.includes('/operations') || path.includes('/jobs'))).toEqual([])
  const setup = await request.get('/api/v1/auth/setup')
  expect((await setup.json()).data).toEqual({ required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
})

test('retains the last service record while making a failed refresh explicit', async ({ page }) => {
  await page.goto('/service')
  await expect(page.getByRole('status')).toHaveText('已连接')
  const instance = await page.locator('dd').nth(3).textContent()
  await page.route('**/api/v1/health', route => route.fulfill({ status: 503, body: '{}' }))
  await page.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(page.getByRole('alert')).toContainText('503')
  await expect(page.getByRole('status')).toContainText('加载失败')
  await expect(page.locator('dd').nth(3)).toHaveText(instance!)
  await page.unroute('**/api/v1/health')
  await page.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(page.getByRole('status')).toHaveText('已连接')
})

test('rejects non JSON and disconnected health responses and recovers without business writes', async ({ page }) => {
  await page.goto('/service')
  await expect(page.getByRole('status')).toHaveText('已连接')
  await page.route('**/api/v1/health', route => route.fulfill({ status: 200, body: '<html>not json</html>', contentType: 'text/html' }))
  await page.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(page.getByRole('alert')).toContainText('服务返回的内容无法识别')
  await expect(page.getByRole('status')).toHaveText('加载失败')
  await page.unroute('**/api/v1/health')
  await page.route('**/api/v1/health', route => route.abort('failed'))
  await page.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(page.getByRole('status')).toHaveText('离线')
  await page.unroute('**/api/v1/health')
  await page.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(page.getByRole('status')).toHaveText('已连接')
})
