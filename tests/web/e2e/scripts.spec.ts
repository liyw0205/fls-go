import { randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { dirname, isAbsolute, join, relative, resolve } from 'node:path'
import { expect, test, type Page } from '@playwright/test'

function fixture() {
  const dataDir = process.env.FLS_GO_E2E_DATA_DIR
  let root = resolve(process.cwd())
  while (!existsSync(join(root, 'go.mod')) || !existsSync(join(root, 'web/package.json'))) {
    const parent = dirname(root)
    if (parent === root) throw new Error('Unable to locate repository root')
    root = parent
  }
  const location = dataDir ? relative(join(root, 'doc/verification/G05'), resolve(dataDir)) : '..'
  if (!dataDir || !location || location.startsWith('..') || isAbsolute(location)) throw new Error('File tests require the isolated E2E runtime')
  const name = `files-${randomBytes(5).toString('hex')}`
  const directory = join(dataDir, 'runtime/scripts', name)
  mkdirSync(directory, { recursive: true, mode: 0o700 })
  writeFileSync(join(directory, 'config.json'), '{}\n', { mode: 0o600 })
  writeFileSync(join(directory, 'other.json'), '{"other":true}\n', { mode: 0o600 })
  return { name, directory, path: `${name}/config.json`, other: `${name}/other.json` }
}
async function enter(page: Page) {
  await page.goto('/login')
  await page.getByLabel('用户名', { exact: true }).fill(process.env.FLS_GO_E2E_USERNAME!)
  await page.getByLabel('密码', { exact: true }).fill(process.env.FLS_GO_E2E_PASSWORD!)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await expect.poll(() => new URL(page.url()).pathname).not.toBe('/login')
  if (new URL(page.url()).pathname === '/onboarding') {
    await page.getByRole('button', { name: '跳过并继续', exact: true }).click()
    await page.getByRole('button', { name: '跳过并完成', exact: true }).click()
  }
}
async function headers(page: Page) {
  const session = await page.request.get('/api/v1/auth/session')
  expect(session.status()).toBe(200)
  return { Origin: new URL(page.url()).origin, 'X-CSRF-Token': (await session.json()).data.csrf_token as string,
    'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') }
}
async function edit(page: Page, content: string, config = false) {
  await page.getByLabel(config ? '配置文本' : '脚本文本', { exact: true }).fill(content)
  await page.getByRole('button', { name: '预览文件变更', exact: true }).click()
  await expect(page.getByRole('region', { name: '文件变更预览', exact: true })).toBeVisible()
  await page.getByRole('button', { name: '确认文件变更', exact: true }).click()
  await expect(page.getByRole('alertdialog')).toBeVisible()
}
async function screenshots(page: Page, prefix: string) {
  for (const width of [1440, 1280, 1024, 430, 390, 360]) {
    await page.setViewportSize({ width, height: 900 })
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await expect(page.locator('textarea')).toBeVisible()
    const taskConfig = new URL(page.url()).pathname.endsWith('/config')
    const nav = page.locator('.main-navigation').getByRole('link', { name: taskConfig ? '任务' : '脚本文件', exact: true, includeHidden: true })
    await expect(nav).toHaveClass(/router-link-active/)
    await expect(nav).toHaveAttribute('aria-current', 'page')
    await expect.poll(() => page.locator('textarea').evaluate(el => el.getBoundingClientRect().width >= 240)).toBe(true)
    await page.screenshot({ path: test.info().outputPath(`${prefix}-${width}.png`), fullPage: true })
  }
}

test('pages a real directory, edits and downloads the exact version across six viewports', async ({ page }) => {
  const data = fixture()
  for (let i = 0; i < 21; i++) writeFileSync(join(data.directory, `sample-${String(i).padStart(2, '0')}.txt`), 'synthetic\n')
  await enter(page)
  await page.goto(`/scripts?path=${data.name}`)
  await expect(page.getByRole('list', { name: '脚本目录', exact: true }).locator('li')).toHaveCount(20)
  await page.getByRole('button', { name: '下一页', exact: true }).click()
  await expect(page.getByRole('list', { name: '脚本目录', exact: true }).locator('li')).toHaveCount(3)
  await page.getByLabel('搜索文件', { exact: true }).fill('config')
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await page.getByRole('link', { name: 'config.json', exact: true }).click()
  const before = await page.request.get(`/api/v1/scripts/file?path=${encodeURIComponent(data.path)}`)
  const version = (await before.json()).data.version
  await expect(page.getByLabel('脚本文本', { exact: true })).toHaveValue('{}\n')
  await edit(page, '{"updated":"合成文本"}\n')
  await expect(page.getByRole('alertdialog')).toContainText(version)
  await page.getByRole('alertdialog').getByRole('button', { name: '确认保存文件', exact: true }).click()
  await expect(page.getByRole('region', { name: '文件操作回执', exact: true })).toContainText('已成功')
  expect(readFileSync(join(data.directory, 'config.json'), 'utf8')).toBe('{"updated":"合成文本"}\n')
  await page.getByRole('button', { name: '重新读取文件', exact: true }).click()
  await expect(page.getByLabel('脚本文本', { exact: true })).toBeEnabled()
  const link = page.getByRole('link', { name: '下载此版本', exact: true })
  const download = await page.request.get((await link.getAttribute('href'))!)
  expect(download.status()).toBe(200)
  expect(download.headers()['cache-control']).toBe('no-store')
  expect(download.headers()['content-type']).toBe('application/octet-stream')
  expect((await download.body()).toString()).toBe('{"updated":"合成文本"}\n')
  const stale = await page.request.get(`/api/v1/scripts/file/download?path=${encodeURIComponent(data.path)}&expected_version=${version}`)
  expect(stale.status()).toBe(409)
  await screenshots(page, 'scripts')
  const runs = await page.request.get('/api/v1/runs?page=1&page_size=20')
  expect((await runs.json()).data.total).toBe(0)
})

test('recovers a lost task config write after rebinding without rewriting the new path', async ({ page }) => {
  const data = fixture()
  await enter(page)
  const input = { name: `配置 ${data.name}`, remark: '', command: 'true', cron: '', config_path: data.path, collection_id: null, proxy_id: null,
    enabled: true, pinned: false, notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 60 } }
  const created = await page.request.post('/api/v1/tasks', { headers: await headers(page), data: input })
  expect(created.status()).toBe(201)
  const task = (await created.json()).data.result.task
  await page.goto('/tasks')
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(input.name)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await page.getByRole('link', { name: data.path, exact: true }).click()
  await expect.poll(() => new URL(page.url()).pathname).toBe(`/tasks/${task.id}/config`)
  await page.goto('/tasks')
  await page.getByRole('searchbox', { name: '搜索任务' }).fill(input.name)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await page.getByRole('link', { name: `编辑任务 ${input.name}`, exact: true }).click()
  await page.getByRole('link', { name: '配置文件', exact: true }).click()
  await expect.poll(() => new URL(page.url()).pathname).toBe(`/tasks/${task.id}/config`)
  await edit(page, '{"original":true}\n', true)
  let writes = 0
  let requestID = ''
  await page.route(`**/api/v1/tasks/${task.id}/config-file`, async route => {
    if (route.request().method() !== 'PUT') { await route.continue(); return }
    writes++
    requestID = route.request().headers()['x-request-id']!
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    expect((await response.json()).data.state).toBe('succeeded')
    await route.abort('failed')
  })
  await page.getByRole('alertdialog').getByRole('button', { name: '确认保存文件', exact: true }).click()
  await expect(page.getByText('原文件操作结果待核对，请勿重复提交', { exact: true })).toBeVisible()
  const unchanged = await page.request.get(`/api/v1/tasks/${task.id}`)
  expect((await unchanged.json()).data.revision).toBe(task.revision)
  const rebound = await page.request.put(`/api/v1/tasks/${task.id}`, { headers: await headers(page), data: { ...input, config_path: data.other, revision: task.revision } })
  expect(rebound.status()).toBe(200)
  await page.reload()
  await expect(page.getByLabel('配置文本', { exact: true })).toHaveValue('{"other":true}\n')
  await expect(page.getByLabel('配置文本', { exact: true })).toBeDisabled()
  await page.getByRole('button', { name: `查询原文件请求 ${requestID}`, exact: true }).click()
  await expect(page.getByRole('region', { name: '文件操作回执', exact: true })).toContainText(data.path)
  await page.getByRole('button', { name: '核对原文件证据', exact: true }).click()
  await expect(page.getByRole('region', { name: '文件操作回执', exact: true })).toContainText('文件核对回执')
  await expect(page.getByText('原文件操作结果待核对，请勿重复提交', { exact: true })).toHaveCount(0)
  await page.getByRole('button', { name: '重新读取文件', exact: true }).click()
  await expect(page.getByLabel('配置文本', { exact: true })).toBeEnabled()
  expect(writes).toBe(1)
  expect(readFileSync(join(data.directory, 'config.json'), 'utf8')).toBe('{"original":true}\n')
  expect(readFileSync(join(data.directory, 'other.json'), 'utf8')).toBe('{"other":true}\n')
  const original = await page.request.get(`/api/v1/operations/by-request/${requestID}`)
  expect((await original.json()).data.result).toMatchObject({ path: data.path, task_id: task.id, task_revision: task.revision })
  const stored = await page.evaluate(() => Object.values(localStorage).join('\n'))
  expect(stored).not.toContain('original')
  expect(stored).not.toContain('other.json')
  await screenshots(page, 'task-config')
})

test('preserves an in-memory draft after a stale file failure and rebinds only on explicit reread', async ({ page }) => {
  const data = fixture()
  await enter(page)
  await page.goto(`/scripts?path=${data.name}&file=${encodeURIComponent(data.path)}`)
  await edit(page, '{"draft":true}\n')
  writeFileSync(join(data.directory, 'config.json'), '{"external":true}\n')
  await page.getByRole('alertdialog').getByRole('button', { name: '确认保存文件', exact: true }).click()
  await expect(page.getByRole('region', { name: '文件操作回执', exact: true })).toContainText('已失败')
  await expect(page.getByLabel('脚本文本', { exact: true })).toHaveValue('{"draft":true}\n')
  await expect(page.getByRole('button', { name: '预览文件变更', exact: true })).toBeDisabled()
  await page.getByRole('button', { name: '重新读取文件', exact: true }).click()
  await expect(page.getByLabel('脚本文本', { exact: true })).toBeEnabled()
  await expect(page.getByLabel('脚本文本', { exact: true })).toHaveValue('{"draft":true}\n')
  expect(readFileSync(join(data.directory, 'config.json'), 'utf8')).toBe('{"external":true}\n')
})

test('reads a long UTF-8-safe path and refuses binary editing and invalid navigation', async ({ page }) => {
  const data = fixture()
  const segments = ['a'.repeat(200), 'b'.repeat(200)]
  const directory = join(data.directory, ...segments)
  mkdirSync(directory, { recursive: true })
  writeFileSync(join(directory, 'binary.bin'), Buffer.from([0, 255, 1]))
  const path = `${data.name}/${segments.join('/')}`
  const file = `${path}/binary.bin`
  await enter(page)
  await page.goto(`/scripts?${new URLSearchParams({ path, file })}`)
  await expect(page.getByText('只读文件', { exact: true })).toBeVisible()
  await expect(page.locator('textarea')).toHaveCount(0)
  const downloaded = await page.request.get((await page.getByRole('link', { name: '下载此版本', exact: true }).getAttribute('href'))!)
  expect(downloaded.status()).toBe(200)
  expect(await downloaded.body()).toEqual(Buffer.from([0, 255, 1]))
  const requests: string[] = []
  page.on('request', request => { if (request.url().includes('/api/v1/scripts/')) requests.push(request.url()) })
  await page.goto('/scripts?path=..%2Funsafe')
  await expect(page.getByRole('alert')).toContainText('请求参数不正确')
  expect(requests).toHaveLength(0)
})
