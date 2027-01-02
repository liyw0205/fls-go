import { randomBytes } from 'node:crypto'
import { expect, test } from './fixtures'

test('switches the interface to English across shell, task domain and browser title, persisting the choice', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/tasks')
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()
  const session = await page.request.get('/api/v1/auth/session')
  const created = await page.request.post('/api/v1/tasks', {
    headers: {
      Origin: new URL(page.url()).origin,
      'X-CSRF-Token': (await session.json()).data.csrf_token,
      'X-Request-ID': randomBytes(16).toString('hex'),
      'Idempotency-Key': randomBytes(16).toString('hex'),
    },
    data: {
      name: 'Locale probe', remark: '', command: 'true', cron: '', config_path: null, collection_id: null, proxy_id: null,
      enabled: true, pinned: false, env: {}, notify: { mode: 'none', ids: [] },
      random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 60 },
    },
  })
  expect(created.status()).toBe(201)
  await page.reload()
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()

  await page.getByRole('group', { name: 'Language / 语言' }).getByRole('button', { name: 'English' }).click()
  const shell = page.getByRole('complementary', { name: 'Main navigation' })
  await expect(shell.getByRole('link', { name: 'Dashboard' })).toBeVisible()
  await expect(shell.getByRole('link', { name: 'Run history' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Tasks', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Select all filtered (≤100)' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Sign out' })).toBeVisible()
  await expect.poll(() => page.title()).toContain('Tasks | FLS Go')
  // The document language follows the interface choice.
  expect(await page.evaluate(() => document.documentElement.lang)).toBe('en-US')

  await page.reload()
  await expect(page.getByRole('heading', { name: 'Tasks', exact: true })).toBeVisible()

  // Backup is now translated rather than intentionally falling back to Chinese.
  await page.getByRole('link', { name: 'Backup & restore' }).click()
  await expect(page.getByRole('heading', { name: 'Data backups', exact: true })).toBeVisible()

  await page.getByRole('group', { name: 'Language / 语言' }).getByRole('button', { name: '中文' }).click()
  await expect(page.getByRole('heading', { name: '数据备份', exact: true })).toBeVisible()
  await page.getByRole('link', { name: '任务', exact: true }).click()
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()

  // Signing out lands on the auth page, which also carries the switcher.
  await page.getByRole('button', { name: '退出登录' }).click()
  await expect(page.getByRole('heading', { name: '管理员登录' })).toBeVisible()
  await page.getByRole('group', { name: 'Language / 语言' }).getByRole('button', { name: 'English' }).click()
  await expect(page.getByRole('heading', { name: 'Administrator sign-in' })).toBeVisible()
  await expect(page.getByLabel('Username')).toBeVisible()
  await page.reload()
  await expect(page.getByRole('heading', { name: 'Administrator sign-in' })).toBeVisible()
})
