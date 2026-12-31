import type { Page } from '@playwright/test'
import { expect, test } from './fixtures'
import { viewportMatrix } from './viewports'

async function enter(page: Page) {
  const session = await page.request.get('/api/v1/auth/session')
  expect(session.status()).toBe(200)
  return (await session.json()).data.csrf_token as string
}

// The WebDAV handler itself is covered by Go tests against an in-memory server;
// this browser test proves the page renders both cards, saves the cleanup policy
// through the real HTTP stack and never overflows the phone viewport.
test('backup page exposes WebDAV settings and cleanup policy round-trips through the UI', async ({ page, baseURL }) => {
  await enter(page)
  void baseURL

  await page.goto('/backups')
  await expect(page.getByRole('heading', { name: '数据备份', exact: true })).toBeVisible()
  const card = page.locator('.webdav-section')
  await expect(card).toBeVisible()
  await expect(card.getByRole('heading', { name: 'WebDAV 远程备份', exact: true })).toBeVisible()

  // 保存一份 WebDAV 配置（指向不可达地址也可以保存），验证密码不回显。
  await card.getByRole('button', { name: '设置 WebDAV' }).click()
  await page.getByLabel('WebDAV 地址', { exact: true }).fill('https://dav.example.invalid/dav')
  await page.getByLabel('备份目录', { exact: true }).fill('fls-backups')
  await page.getByLabel('用户名', { exact: true }).fill('alice')
  await page.getByLabel(/^密码/).fill('synthetic-webdav-secret')
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(card.locator('.webdav-status')).toContainText('dav.example.invalid')
  await expect(card.locator('.webdav-status')).toContainText('密码已保存')
  expect(await card.textContent()).not.toContain('synthetic-webdav-secret')
  const persisted = await page.request.get('/api/v1/backups/webdav')
  expect(persisted.status()).toBe(200)
  expect((await persisted.json()).data.password_set).toBe(true)

  // 清理策略：保存天数并立即清理（当前库里没有过期记录，应返回 0 计数而不是报错）。
  await page.goto('/settings')
  const cleanup = page.locator('.cleanup-card')
  await expect(cleanup.getByRole('heading', { name: '运行历史与作业清理', exact: true })).toBeVisible()
  await cleanup.locator('#history-days').fill('30')
  await cleanup.getByRole('button', { name: '保存', exact: true }).click()
  await expect(cleanup).toContainText('超过 30 天的运行记录和后台作业会自动清理')
  const settings = await page.request.get('/api/v1/cleanup')
  expect(settings.status()).toBe(200)
  expect((await settings.json()).data.history_days).toBe(30)
  await cleanup.getByRole('button', { name: /立即清理一次/ }).click()
  await expect(cleanup).toContainText(/已清理 \d+ 条运行记录/)

  // 两个页面在窄屏下都不能横向滚动。
  for (const viewport of viewportMatrix) {
    await page.setViewportSize(viewport)
    for (const path of ['/backups', '/settings']) {
      await page.goto(path)
      await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), { message: `${viewport.width}px ${path}` }).toBe(true)
    }
  }
})
