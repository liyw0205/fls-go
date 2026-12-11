import { randomBytes } from 'node:crypto'
import { expect, test, type Page, type Request } from '@playwright/test'

async function login(page: Page) {
  await page.goto('/login')
  for (let attempt = 0; attempt < 2; attempt++) {
    await page.getByLabel('用户名', { exact: true }).fill(process.env.FLS_GO_E2E_USERNAME!)
    await page.getByLabel('密码', { exact: true }).fill(process.env.FLS_GO_E2E_PASSWORD!)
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

test('uses panel-local favorites, recovers an unknown write, and fits the active viewport', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== '360x800', 'Run video mutations once, then check every viewport in-page')
  test.setTimeout(180000)
  const suffix = randomBytes(8).toString('hex')
  const title = `合成视频 ${suffix}`
  const editedTitle = `${title} 已编辑`
  const pageURL = `https://missav.ai/synthetic-e2e-${suffix}`
  const writes: Request[] = []
  page.on('request', request => {
    if (['POST', 'PUT', 'PATCH', 'DELETE'].includes(request.method())
      && new URL(request.url()).pathname.startsWith('/api/v1/video/favorites')) writes.push(request)
  })

  await login(page)
  await page.goto('/videos')
  await expect(page.getByRole('heading', { name: '视频源', exact: true })).toBeVisible()
  const official = page.getByRole('link', { name: '打开官网' })
  await expect(official).toHaveAttribute('href', 'https://missav.ai/')
  await expect(official).toHaveAttribute('target', '_blank')
  await expect(official).toHaveAttribute('rel', 'noopener noreferrer')
  await expect(page.getByText('未同步到官网', { exact: true })).toBeVisible()
  await expect(page.getByText('还没有面板收藏', { exact: true })).toBeVisible()

  await page.getByLabel('标题', { exact: true }).fill(title)
  await page.getByLabel('页面链接', { exact: true }).fill(pageURL)
  const createdResponse = page.waitForResponse(response => response.request().method() === 'POST'
    && new URL(response.url()).pathname === '/api/v1/video/favorites')
  await page.getByRole('button', { name: '加入收藏', exact: true }).click()
  const created = await createdResponse
  expect(created.status()).toBe(201)
  const initialWrite = writes[0]!
  const initialRequestID = initialWrite.headers()['x-request-id']!
  const createdReceipt = await page.request.get(`/api/v1/operations/by-request/${initialRequestID}`)
  expect(createdReceipt.status()).toBe(200)
  const favorite = (await createdReceipt.json()).data.result.favorite
  expect(favorite).toMatchObject({ source_id: 'missav', url: pageURL, title, revision: 1 })
  await expect(page.getByRole('link', { name: title })).toBeVisible()

  const row = page.locator('.favorite-row').filter({ hasText: title })
  await row.getByRole('button', { name: `编辑收藏 ${title}` }).click()
  await page.getByLabel('编辑收藏标题').fill(editedTitle)
  const updatedResponse = page.waitForResponse(response => response.request().method() === 'PUT'
    && new URL(response.url()).pathname === `/api/v1/video/favorites/${favorite.id}`)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  expect((await updatedResponse).status()).toBe(200)
  const updateRequestID = writes[1]!.headers()['x-request-id']!
  const updatedReceipt = await page.request.get(`/api/v1/operations/by-request/${updateRequestID}`)
  expect((await updatedReceipt.json()).data.result.favorite).toMatchObject({ title: editedTitle, revision: 2 })
  await expect(page.getByRole('link', { name: editedTitle })).toBeVisible()

  const updatedRow = page.locator('.favorite-row').filter({ hasText: editedTitle })
  await updatedRow.getByRole('button', { name: `删除收藏 ${editedTitle}` }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  await dialog.getByRole('button', { name: '删除收藏', exact: true }).click()
  await expect(page.getByText('已从面板收藏删除', { exact: false })).toBeVisible()
  const deletionRequestID = writes[2]!.headers()['x-request-id']!
  const deletedReceipt = await page.request.get(`/api/v1/operations/by-request/${deletionRequestID}`)
  expect((await deletedReceipt.json()).data.result).toEqual({ deleted: true, id: favorite.id })

  const unknownTitle = `未知结果 ${suffix}`
  const unknownURL = `https://missav.ai/synthetic-e2e-unknown-${suffix}`
  await page.route('**/api/v1/video/favorites', async route => {
    if (route.request().method() !== 'POST') return route.continue()
    const response = await route.fetch()
    expect(response.status()).toBe(201)
    await route.abort('failed')
  })
  await page.getByLabel('标题', { exact: true }).fill(unknownTitle)
  await page.getByLabel('页面链接', { exact: true }).fill(unknownURL)
  await page.getByRole('button', { name: '加入收藏', exact: true }).click()
  await expect(page.getByRole('alert')).toContainText('写入结果不确定')
  expect(writes).toHaveLength(4)
  const unknownRequestID = writes[3]!.headers()['x-request-id']!
  const originalLink = page.getByRole('link', { name: '查询原请求' })
  await expect(originalLink).toHaveAttribute('href', `/operations?request_id=${unknownRequestID}`)
  const originalReceipt = await page.request.get(`/api/v1/operations/by-request/${unknownRequestID}`)
  expect((await originalReceipt.json()).data).toMatchObject({ state: 'succeeded', request_id: unknownRequestID })

  await page.unroute('**/api/v1/video/favorites')
  await page.getByRole('button', { name: '刷新当前页面' }).click()
  await expect(page.getByRole('link', { name: unknownTitle })).toBeVisible()
  await expect(page.locator('.write-error')).toHaveCount(0)
  expect(writes).toHaveLength(4)

  const recovered = page.locator('.favorite-row').filter({ hasText: unknownTitle })
  await recovered.getByRole('button', { name: `删除收藏 ${unknownTitle}` }).click()
  await page.getByRole('dialog').getByRole('button', { name: '删除收藏', exact: true }).click()
  await expect(page.getByRole('link', { name: unknownTitle })).toHaveCount(0)
  expect(writes).toHaveLength(5)

  const stored = await page.evaluate(() => [...Object.values(localStorage), ...Object.values(sessionStorage)].join('\n'))
  expect(stored).not.toContain(pageURL)
  expect(stored).not.toContain(unknownURL)
  for (const viewport of [
    { width: 360, height: 800 },
    { width: 390, height: 844 },
    { width: 430, height: 932 },
    { width: 1024, height: 768 },
    { width: 1280, height: 800 },
    { width: 1440, height: 900 },
  ]) {
    await page.setViewportSize(viewport)
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await page.screenshot({ path: testInfo.outputPath(`video-${viewport.width}x${viewport.height}.png`), fullPage: true })
  }
})
