import { randomBytes } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import { expect, test, type Page } from '@playwright/test'

async function enter(page: Page, baseURL: string) {
  let response = await page.request.post('/api/v1/auth/login', { headers: { Origin: baseURL }, data: {
    username: process.env.FLS_GO_E2E_USERNAME, password: process.env.FLS_GO_E2E_PASSWORD, remember: true, mode: 'cookie',
  } })
  if (response.status() === 429) {
    const delay = Number(response.headers()['retry-after'])
    expect(Number.isInteger(delay) && delay > 0 && delay <= 60).toBe(true)
    await page.waitForTimeout((delay + 1) * 1000)
    response = await page.request.post('/api/v1/auth/login', { headers: { Origin: baseURL }, data: {
      username: process.env.FLS_GO_E2E_USERNAME, password: process.env.FLS_GO_E2E_PASSWORD, remember: true, mode: 'cookie',
    } })
  }
  expect(response.status()).toBe(200)
  await page.goto('/runs')
  // `goto` can finish before the async auth/onboarding route guard redirects.
  await expect(page.locator('main h1')).toBeVisible()
  const onboardingHeading = page.locator('.onboarding-title')
  if (await onboardingHeading.isVisible()) {
    await expect(onboardingHeading).toHaveText('通知推送')
    await page.getByRole('button', { name: '跳过并继续', exact: true }).click()
    await expect(onboardingHeading).toHaveText('机器人接入')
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

async function createAndRun(page: Page, baseURL: string, csrf: string, name: string, command: string, attempts = 0) {
  const created = await page.request.post('/api/v1/tasks', { headers: headers(baseURL, csrf), data: {
    name, remark: '', command, cron: '', config_path: null, collection_id: null, proxy_id: null, enabled: true, pinned: false,
    notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts, interval_seconds: 120 },
  } })
  expect(created.status()).toBe(201)
  const task = (await created.json()).data.result.task
  const submitted = await page.request.post(`/api/v1/tasks/${task.id}/runs`, { headers: headers(baseURL, csrf), data: { revision: task.revision } })
  expect(submitted.status()).toBe(202)
  const submission = (await submitted.json()).data
  await expect.poll(async () => (await read(page, submission.run.id)).slot_released).toBe(true)
  return { task, submission, run: await read(page, submission.run.id) }
}

async function read(page: Page, id: string) {
  const response = await page.request.get(`/api/v1/runs/${id}`)
  expect(response.status()).toBe(200)
  return (await response.json()).data
}

test('real detail retains the original receipt, downloads logs and returns to the selected history page', async ({ page, baseURL }, info) => {
  const csrf = await enter(page, baseURL!)
  const marker = `detail-${randomBytes(6).toString('hex')}`
  const command = `printf '${marker} stdout\\n'; printf '${marker} stderr\\n' >&2\n# ${'long-command-'.repeat(100)}\nexit 7`
  const { task, run, submission } = await createAndRun(page, baseURL!, csrf, `${marker}-${'long-name-'.repeat(10)}`, command)
  const originalResponse = await page.request.get(`/api/v1/runs/${run.id}/operation`)
  expect(originalResponse.status()).toBe(200)
  const original = (await originalResponse.json()).data
  expect(original.id).toBe(submission.operation.id)
  expect(original.state).toBe('failed')
  const back = `/runs?q=${marker}&status=failed&source=manual&slot_released=true&page_size=1`
  let writes = 0
  page.on('request', request => { if (request.method() !== 'GET' && /^\/api\/v1\/(runs|tasks)/.test(new URL(request.url()).pathname)) writes++ })
  await page.goto(back)
  const details = page.getByRole('button', { name: `查看运行 ${run.id} 的详情` })
  await details.click()
  const link = page.getByRole('dialog').getByRole('link', { name: '打开运行详情页' })
  await expect(link).toBeVisible()
  await link.click()
  await expect(page).toHaveURL(url => url.pathname === `/runs/${run.id}` && url.searchParams.get('return') === back)
  expect(new URL(page.url()).searchParams.get('return')).toBe(back)
  await expect(page.getByRole('heading', { name: '运行详情', exact: true })).toBeVisible()
  await expect(page.locator('main')).toContainText(original.id)
  await expect(page.locator('main')).toContainText(original.request_id)
  await expect(page.locator('main')).toContainText(original.code || original.message || original.version.slice(0, 8))
  await expect(page.locator('main')).toContainText(marker)
  await page.getByRole('tab', { name: '操作记录', exact: true }).click()
  await expect(page.locator(`a[href="/operations/${original.id}"]`)).toBeVisible()
  const log = page.locator(`a[href="/api/v1/logs/${run.log_id}/download"]`)
  await expect(log).toBeVisible()
  const expectedLog = await page.request.get((await log.getAttribute('href'))!)
  expect(expectedLog.status()).toBe(200)
  const expectedBytes = await expectedLog.body()
  expect(expectedBytes.toString()).toContain(`${marker} stdout`)
  expect(expectedBytes.toString()).toContain(`${marker} stderr`)
  const downloading = page.waitForEvent('download')
  await log.click()
  const download = await downloading
  expect(await download.failure()).toBeNull()
  expect(await readFile((await download.path())!)).toEqual(expectedBytes)
  await page.reload()
  await page.getByRole('tab', { name: '操作记录', exact: true }).click()
  await expect(page.locator('main')).toContainText(original.id)
  const deleted = await page.request.delete(`/api/v1/tasks/${task.id}`, { headers: headers(baseURL!, csrf), data: { revision: task.revision } })
  expect(deleted.status()).toBe(200)
  await page.reload()
  await expect(page.locator('main')).toContainText(original.id)
  expect((await read(page, run.id)).task_id).toBeNull()
  expect((await (await page.request.get(`/api/v1/runs/${run.id}/operation`)).json()).data).toEqual(original)
  await expect(page.locator('main a[href^="/tasks/"]')).toHaveCount(0)
  for (const viewport of [{ width: 1440, height: 900 }, { width: 1280, height: 800 }, { width: 1024, height: 768 }, { width: 430, height: 932 }, { width: 390, height: 844 }, { width: 360, height: 800 }]) {
    await page.setViewportSize(viewport)
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), { message: `Detail must fit ${viewport.width}px` }).toBe(true)
    await page.screenshot({ path: info.outputPath(`detail-${viewport.width}.png`), fullPage: true })
  }
  await page.locator(`a[href="${back}"]`).click()
  await expect(page.getByRole('heading', { name: '运行记录', exact: true })).toBeVisible()
  expect(new URL(page.url()).pathname + new URL(page.url()).search).toBe(back)
  await expect(details).toBeVisible()
  expect(writes).toBe(0)
  expect(await page.evaluate(secret => Object.values(localStorage).some(value => value.includes(secret)), marker)).toBe(false)
})

test('retry detail preserves null start evidence and never substitutes the previous failure or stop receipt', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const { run } = await createAndRun(page, baseURL!, csrf, `retry-detail-${randomBytes(6).toString('hex')}`, 'exit 3', 1)
  expect(run.retry_run_id).toMatch(/^run_[a-f0-9]{32}$/)
  const next = await read(page, run.retry_run_id)
  expect(next.status).toBe('retry_wait')
  expect(next.start_at).toBeNull()
  expect(next.return_code).toBeNull()
  await page.goto(`/runs/${next.id}`)
  await expect(page.locator('main')).toContainText('tasks.retry')
  await expect(page.locator('main')).toContainText('等待重试')
  await expect(page.locator('a[href*="/logs/"]')).toHaveCount(0)
  const original = (await (await page.request.get(`/api/v1/runs/${next.id}/operation`)).json()).data
  const stopped = await page.request.post(`/api/v1/runs/${next.id}/stop`, { headers: headers(baseURL!, csrf), data: {} })
  expect(stopped.status()).toBe(202)
  expect((await stopped.json()).data.operation.id).not.toBe(original.id)
  await expect.poll(async () => (await read(page, next.id)).slot_released).toBe(true)
  await page.getByRole('button', { name: '刷新', exact: true }).first().click()
  await expect(page.locator('main')).toContainText('已停止')
  await expect(page.locator('main')).toContainText(original.id)
  expect((await read(page, run.id)).status).toBe('failed')
})

test('detail keeps local read errors and returns through a real login after session expiry', async ({ page, baseURL }) => {
  const csrf = await enter(page, baseURL!)
  const marker = `recover-detail-${randomBytes(6).toString('hex')}`
  const { run } = await createAndRun(page, baseURL!, csrf, marker, `printf '${marker}'; exit 0`)
  const back = `/runs?q=${marker}&source=manual`
  const path = `/runs/${run.id}?return=${encodeURIComponent(back)}`
  for (const failure of ['503', 'html', 'network']) {
    await page.route(`**/api/v1/runs/${run.id}/operation`, route => failure === 'network' ? route.abort('failed') : route.fulfill(failure === 'html'
      ? { status: 200, contentType: 'text/html', body: '<html>synthetic invalid response</html>' }
      : { status: 503, contentType: 'application/json', body: JSON.stringify({ ok: false, error: { code: 'maintenance_required', message: 'Synthetic failure' } }) }))
    await page.goto(path)
    await page.getByRole('tab', { name: '操作记录', exact: true }).click()
    await expect(page.getByRole('alert')).toBeVisible()
    await expect(page.locator('main')).toContainText(marker)
    await expect(page.locator('main a[href^="/operations/op_"]')).toHaveCount(0)
    await page.unroute(`**/api/v1/runs/${run.id}/operation`)
    await page.getByRole('button', { name: '刷新', exact: true }).first().click()
    await expect(page.locator('main a[href^="/operations/op_"]')).toBeVisible()
  }
  await page.route(`**/api/v1/runs/${run.id}`, route => route.fulfill({ status: 401, contentType: 'application/json', body: JSON.stringify({ ok: false, error: { code: 'unauthenticated', message: 'Synthetic expiry' } }) }))
  await page.goto(path)
  await expect(page).toHaveURL(/\/login\?return=/)
  expect(new URL(page.url()).searchParams.get('return')).toBe(path)
  await page.unroute(`**/api/v1/runs/${run.id}`)
  await page.getByLabel('用户名', { exact: true }).fill(process.env.FLS_GO_E2E_USERNAME!)
  await page.getByLabel('密码', { exact: true }).fill(process.env.FLS_GO_E2E_PASSWORD!)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await expect(page).toHaveURL(url => url.pathname === `/runs/${run.id}` && url.searchParams.get('return') === back)
  await expect(page.locator('main')).toContainText(run.id)
  const recovered = new URL(page.url())
  expect(recovered.pathname).toBe(`/runs/${run.id}`)
  expect(recovered.searchParams.get('return')).toBe(back)
})
