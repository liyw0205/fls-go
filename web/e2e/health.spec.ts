import { expect, test } from '@playwright/test'

test('embedded app reflects the real service and has no overflow', async ({ page, request }) => {
  const response = await request.get('/api/v1/health')
  expect(response.ok()).toBe(true)
  const health = (await response.json()).data
  await page.goto('/')
  await expect(page.getByRole('status')).toHaveText('Connected')
  await expect(page.locator('dd').filter({ hasText: health.web_sha256 })).toHaveText(health.web_sha256)
  await page.getByRole('button', { name: 'Refresh' }).click()
  await expect(page.getByRole('status')).toHaveText('Connected')
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
})

test('failed refresh is explicit and can recover', async ({ page }) => {
  await page.goto('/')
  await expect(page.getByRole('status')).toHaveText('Connected')
  await page.route('**/api/v1/health', route => route.fulfill({ status: 503, body: '{}' }))
  await page.getByRole('button', { name: 'Refresh' }).click()
  await expect(page.getByRole('alert')).toContainText('503')
  await expect(page.getByRole('status')).toHaveText('Read failed')
  await page.unroute('**/api/v1/health')
  await page.getByRole('button', { name: 'Refresh' }).click()
  await expect(page.getByRole('status')).toHaveText('Connected')
})

test('non JSON and network failure are not success', async ({ page }) => {
  await page.goto('/')
  await expect(page.getByRole('status')).toHaveText('Connected')
  await page.route('**/api/v1/health', route => route.fulfill({ status: 200, body: '<html>not json</html>', contentType: 'text/html' }))
  await page.getByRole('button', { name: 'Refresh' }).click()
  await expect(page.getByRole('alert')).toContainText('invalid response')
  await page.unroute('**/api/v1/health')
  await page.route('**/api/v1/health', route => route.abort('failed'))
  await page.getByRole('button', { name: 'Refresh' }).click()
  await expect(page.getByRole('status')).toHaveText('Offline')
  await page.unroute('**/api/v1/health')
  await page.getByRole('button', { name: 'Refresh' }).click()
  await expect(page.getByRole('status')).toHaveText('Connected')
})
