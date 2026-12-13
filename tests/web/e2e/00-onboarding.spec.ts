import { expect, test, type Page } from '@playwright/test'

const username = process.env.FLS_GO_E2E_USERNAME
const password = process.env.FLS_GO_E2E_PASSWORD

function noOverflow(page: Page): Promise<boolean> {
  return page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
}

// One login for the whole acceptance flow; a 429 is retried the same way the existing suites do it.
async function signIn(page: Page): Promise<void> {
  if (!username || !password) throw new Error('FLS_GO_E2E_USERNAME and FLS_GO_E2E_PASSWORD are required')
  await page.goto('/login')
  await page.getByLabel('用户名', { exact: true }).fill(username)
  await page.getByLabel('密码', { exact: true }).fill(password)
  const submit = page.getByRole('button', { name: '登录', exact: true })
  await submit.click()
  const limited = page.getByText(/尝试次数过多|稍后再试/)
  if (await limited.isVisible().catch(() => false)) {
    await page.waitForTimeout(61_000)
    await submit.click()
  }
}

test.use({ viewport: { width: 360, height: 800 } })

test('first run skips notification and bots, then lands on the panel', async ({ page }) => {
  await signIn(page)

  await expect(page).toHaveURL(/\/onboarding(\?|$)/)
  const heading = page.getByRole('heading', { level: 1 })
  await expect(heading).toHaveText('通知推送')
  await expect(page.getByText('跳过只表示暂不配置，不会开启或测试任何推送通道。')).toBeVisible()
  await expect(page.getByRole('button', { name: '新建渠道', exact: true })).toBeVisible()
  await expect.poll(() => noOverflow(page)).toBe(true)

  await page.getByRole('button', { name: '跳过并继续' }).click()
  await expect(heading).toHaveText('机器人接入')
  await expect(page.getByText('跳过不等于已经连接或验证过任何机器人。')).toBeVisible()
  await expect.poll(() => noOverflow(page)).toBe(true)
  await page.goto('/tasks')
  await expect.poll(() => {
    const url = new URL(page.url())
    return { pathname: url.pathname, returnTo: url.searchParams.get('return') }
  }).toEqual({ pathname: '/onboarding', returnTo: '/tasks' })
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('机器人接入')

  await page.setViewportSize({ width: 1280, height: 800 })
  await expect.poll(() => noOverflow(page)).toBe(true)
  await page.getByRole('button', { name: '跳过并完成' }).click()

  await expect(page).toHaveURL(/\/tasks$/)
  const saved = await page.evaluate(() => Object.values(window.localStorage).join())
  expect(saved).toContain('onboarding.skip')
  expect(saved).not.toMatch(/csrf_token|password|channel_revision/)

  const state = await page.request.get('/api/v1/onboarding')
  expect(state.ok()).toBe(true)
  const body = await state.json()
  expect(body.data).toMatchObject({ complete: true, next_step: '', revision: 3 })
  expect(body.data.notification).toEqual({ status: 'skipped', configuration_available: true })
  expect(body.data.bots).toEqual({ status: 'skipped', configuration_available: false })

  // A completed flow never traps the admin on the onboarding page again.
  await page.goto('/onboarding')
  await expect(page).toHaveURL(/\/service$/)
})
