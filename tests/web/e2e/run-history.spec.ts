import { randomBytes } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import { expect, test, type Page } from '@playwright/test'

async function enter(page: Page, baseURL: string, path = '/runs') {
  let response = await page.request.post('/api/v1/auth/login', {
    headers: { Origin: baseURL },
    data: { username: process.env.FLS_GO_E2E_USERNAME, password: process.env.FLS_GO_E2E_PASSWORD, remember: true, mode: 'cookie' },
  })
  if (response.status() === 429) {
    await page.waitForTimeout(61000)
    response = await page.request.post('/api/v1/auth/login', {
      headers: { Origin: baseURL },
      data: { username: process.env.FLS_GO_E2E_USERNAME, password: process.env.FLS_GO_E2E_PASSWORD, remember: true, mode: 'cookie' },
    })
  }
  expect(response.status()).toBe(200)
  await page.goto(path)
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible()
  if (new URL(page.url()).pathname === '/onboarding') {
    await page.getByRole('button', { name: '跳过并继续', exact: true }).click()
    await page.getByRole('button', { name: '跳过并完成', exact: true }).click()
  }
  await expect(page.getByRole('heading', { name: '运行记录', exact: true })).toBeVisible()
  const session = await page.request.get('/api/v1/auth/session')
  expect(session.status()).toBe(200)
  return (await session.json()).data.csrf_token as string
}

function headers(baseURL: string, csrf: string) {
  return { Origin: baseURL, 'X-CSRF-Token': csrf, 'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') }
}

async function create(page: Page, baseURL: string, csrf: string, name: string, command = 'exit 0', retry = { attempts: 0, interval_seconds: 5 }) {
  const response = await page.request.post('/api/v1/tasks', {
    headers: headers(baseURL, csrf),
    data: { name, remark: '', command, cron: '', config_path: null, collection_id: null, proxy_id: null,
      enabled: true, pinned: false, notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry },
  })
  expect(response.status()).toBe(201)
  return (await response.json()).data.result.task
}

async function read(page: Page, id: string) {
  const response = await page.request.get(`/api/v1/runs/${id}`)
  expect(response.status()).toBe(200)
  return (await response.json()).data
}

async function run(page: Page, baseURL: string, csrf: string, task: { id: string; revision: number }) {
  const response = await page.request.post(`/api/v1/tasks/${task.id}/runs`, { headers: headers(baseURL, csrf), data: { revision: task.revision } })
  expect(response.status()).toBe(202)
  const id = (await response.json()).data.run.id
  await expect.poll(async () => (await read(page, id)).slot_released).toBe(true)
  return await read(page, id)
}

test('real history paginates and downloads every matching Run as the unchanged CSV attachment', async ({ page, baseURL }, info) => {
  const csrf = await enter(page, baseURL!)
  const marker = `history-${randomBytes(6).toString('hex')}`
  const name = `=CSV ${marker}, "quoted"\nline`
  const task = await create(page, baseURL!, csrf, name, `printf '${marker}\\n'; exit 7`)
  const ids: string[] = []
  for (let index = 0; index < 21; index++) ids.push((await run(page, baseURL!, csrf, task)).id)
  let browserWrites = 0
  page.on('request', request => { if (request.method() !== 'GET' && /^\/api\/v1\/(?:runs|tasks)/.test(new URL(request.url()).pathname)) browserWrites++ })
  await page.goto(`/runs?q=${marker}&status=failed&source=manual&slot_released=true`)
  await expect(page.locator('.run-row')).toHaveCount(20)
  await expect(page.locator('.run-row').first()).toContainText('7')
  const exported = page.getByRole('link', { name: '导出 CSV', exact: true })
  const exportURL = new URL((await exported.getAttribute('href'))!, baseURL)
  expect(exportURL.pathname).toBe('/api/v1/runs/export')
  expect(exportURL.searchParams.has('page')).toBe(false)
  expect(exportURL.searchParams.has('page_size')).toBe(false)
  const expected = await page.request.get(exportURL.toString())
  expect(expected.status()).toBe(200)
  expect(expected.headers()['content-type']).toMatch(/^text\/csv/)
  const expectedBody = await expected.body()
  for (const id of ids) expect(expectedBody.toString()).toContain(id)
  expect(expectedBody.toString()).toContain(`'=CSV ${marker}`)
  expect(expectedBody.toString()).toContain('""quoted""')
  const downloading = page.waitForEvent('download')
  await exported.click()
  const download = await downloading
  expect(download.suggestedFilename()).toBe('fls-go-runs.csv')
  expect(await download.failure()).toBeNull()
  expect(await readFile((await download.path())!)).toEqual(expectedBody)
  await expect(page).toHaveURL(/\/runs\?q=/)
  await page.getByRole('button', { name: '下一页', exact: true }).click()
  await expect.poll(() => new URL(page.url()).searchParams.get('page')).toBe('2')
  await expect(page.locator('.run-row')).toHaveCount(1)
  await page.reload()
  await expect(page.locator('.run-row')).toHaveCount(1)
  expect(new URL((await exported.getAttribute('href'))!, baseURL).searchParams.has('page')).toBe(false)
  for (const viewport of [{ width: 1440, height: 900 }, { width: 1280, height: 800 }, { width: 1024, height: 768 }, { width: 430, height: 932 }, { width: 390, height: 844 }, { width: 360, height: 800 }]) {
    await page.setViewportSize(viewport)
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), { message: `History must fit ${viewport.width}px` }).toBe(true)
    await expect(exported.locator('svg')).toBeVisible()
    await page.screenshot({ path: info.outputPath(`history-${viewport.width}.png`), fullPage: true })
  }
  expect(browserWrites).toBe(0)
  expect(await page.evaluate(secret => Object.values(localStorage).some(value => value.includes(secret)), marker)).toBe(false)
})

test('deleted tasks retain real history and logs without a fabricated task link', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const name = `deleted-history-${randomBytes(6).toString('hex')}`
  const task = await create(page, baseURL!, csrf, name, `printf '${name}\\n'; exit 3`)
  const finished = await run(page, baseURL!, csrf, task)
  const deleted = await page.request.delete(`/api/v1/tasks/${task.id}`, { headers: headers(baseURL!, csrf), data: { revision: task.revision } })
  expect(deleted.status()).toBe(200)
  await page.goto(`/runs?q=${name}`)
  const row = page.locator('.run-row').filter({ hasText: name })
  await expect(row).toBeVisible()
  await expect(row).not.toContainText(finished.id)
  await expect(row).not.toContainText(task.command)
  await expect(row).not.toContainText('结束时间')
  await expect(row.locator('.run-title-line .run-duration')).toContainText('时长')
  await row.getByRole('button', { name: `查看运行 ${finished.id} 的详情` }).click()
  const dialog = page.getByRole('dialog', { name })
  await expect(dialog).toContainText(finished.id)
  await expect(dialog).toContainText(task.command)
  await expect(dialog).toContainText('结束时间')
  await dialog.getByRole('button', { name: '关闭运行详情' }).click()
  await row.getByRole('button', { name: `查看运行 ${finished.id} 的日志` }).click()
  await expect(dialog.locator('pre')).toContainText(name)
  await dialog.getByRole('button', { name: '关闭日志' }).click()
  await expect(row.locator('a[href^="/tasks/"]')).toHaveCount(0)
  expect((await read(page, finished.id)).task_id).toBeNull()
  const log = row.locator(`a[href="/api/v1/logs/${finished.log_id}/download"]`)
  await expect(log).toBeVisible()
  const contents = await page.request.get((await log.getAttribute('href'))!)
  expect(contents.status()).toBe(200)
  expect(await contents.text()).toContain(name)
  await page.reload()
  await expect(row).toBeVisible()
})

test('invalid filters cannot silently read or export all history', async ({ page, baseURL }) => {
  await enter(page, baseURL!)
  let historyReads = 0
  let browserWrites = 0
  page.on('request', request => {
    if (new URL(request.url()).pathname === '/api/v1/runs') historyReads++
    if (request.method() !== 'GET' && /^\/api\/v1\/(?:runs|tasks)/.test(new URL(request.url()).pathname)) browserWrites++
  })
  for (const query of ['q=a&q=b', 'status=invented', 'slot_released=', 'page=1000001', 'q=%00', 'page_size=101', '__proto__=synthetic', 'q=%FF']) {
    await page.goto(`/runs?${query}`)
    await expect(page.getByRole('alert')).toBeVisible()
    await expect(page.locator('.run-row')).toHaveCount(0)
    await expect(page.locator('a[href^="/api/v1/runs/export"]')).toHaveCount(0)
  }
  expect(historyReads).toBe(0)
  expect(browserWrites).toBe(0)
})

test('read failures remain errors and a recovered session retains the selected history filters', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const name = `recover-history-${randomBytes(6).toString('hex')}`
  const task = await create(page, baseURL!, csrf, name)
  const finished = await run(page, baseURL!, csrf, task)
  const path = `/runs?q=${name}&source=manual&slot_released=true`
  let browserWrites = 0
  page.on('request', request => { if (request.method() !== 'GET' && /^\/api\/v1\/(?:runs|tasks)/.test(new URL(request.url()).pathname)) browserWrites++ })
  for (const failure of ['503', 'html', 'network']) {
    await page.route('**/api/v1/runs?*', route => failure === 'network' ? route.abort('failed') : route.fulfill(failure === 'html'
      ? { status: 200, contentType: 'text/html', body: '<html>synthetic invalid response</html>' }
      : { status: 503, contentType: 'application/json', body: JSON.stringify({ ok: false, error: { code: 'busy', message: 'Synthetic unavailable' } }) }))
    await page.goto(path)
    await expect(page.getByRole('alert')).toBeVisible()
    await expect(page.locator('.run-row')).toHaveCount(0)
    await page.unroute('**/api/v1/runs?*')
    await page.getByRole('button', { name: '刷新运行记录', exact: true }).click()
    await expect(page.getByRole('button', { name: `查看运行 ${finished.id} 的详情` })).toBeVisible()
  }
  await page.route('**/api/v1/runs?*', route => route.fulfill({ status: 401, contentType: 'application/json', body: JSON.stringify({ ok: false, error: { code: 'unauthenticated', message: 'Synthetic expired session' } }) }))
  await page.reload()
  await expect(page).toHaveURL(/\/login\?return=/)
  expect(new URL(page.url()).searchParams.get('return')).toBe(path)
  await page.unroute('**/api/v1/runs?*')
  async function login() {
    await page.getByLabel('用户名', { exact: true }).fill(process.env.FLS_GO_E2E_USERNAME!)
    await page.getByLabel('密码', { exact: true }).fill(process.env.FLS_GO_E2E_PASSWORD!)
    const response = page.waitForResponse(value => new URL(value.url()).pathname === '/api/v1/auth/login' && value.request().method() === 'POST')
    await page.getByRole('button', { name: '登录', exact: true }).click()
    return await response
  }
  let loggedIn = await login()
  if (loggedIn.status() === 429) {
    const delay = Number(loggedIn.headers()['retry-after'])
    expect(Number.isInteger(delay) && delay > 0 && delay <= 60).toBe(true)
    await page.waitForTimeout((delay + 1) * 1000)
    loggedIn = await login()
  }
  expect(loggedIn.status()).toBe(200)
  await expect(page.getByRole('button', { name: `查看运行 ${finished.id} 的详情` })).toBeVisible()
  expect(new URL(page.url()).searchParams.get('q')).toBe(name)
  expect(new URL(page.url()).searchParams.get('source')).toBe('manual')
  expect(browserWrites).toBe(0)
})

test('retry-wait history displays null process evidence and refreshes the actual stopped next Run', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const name = `retry-history-${randomBytes(6).toString('hex')}`
  const task = await create(page, baseURL!, csrf, name, 'exit 3', { attempts: 1, interval_seconds: 120 })
  const first = await run(page, baseURL!, csrf, task)
  await expect.poll(async () => (await read(page, first.id)).retry_run_id).toMatch(/^run_[0-9a-f]{32}$/)
  const nextID = (await read(page, first.id)).retry_run_id
  await page.goto(`/runs?task_id=${task.id}&source=retry`)
  const row = page.locator('.run-row').filter({ has: page.getByRole('button', { name: `查看运行 ${nextID} 的详情` }) })
  await expect(row).toBeVisible()
  await expect(row).toContainText('等待重试')
  await expect(row.locator('a[href*="/logs/"]')).toHaveCount(0)
  const next = await read(page, nextID)
  expect(next.start_at).toBeNull()
  expect(next.return_code).toBeNull()
  expect(next.duration_seconds).toBeNull()
  const stopped = await page.request.post(`/api/v1/runs/${nextID}/stop`, { headers: headers(baseURL!, csrf), data: {} })
  expect(stopped.status()).toBe(202)
  await expect.poll(async () => (await read(page, nextID)).slot_released).toBe(true)
  await page.getByRole('button', { name: '刷新运行记录', exact: true }).click()
  await expect(row).toContainText('已停止')
  expect((await read(page, first.id)).status).toBe('failed')
  expect((await read(page, first.id)).return_code).toBe(3)
})
