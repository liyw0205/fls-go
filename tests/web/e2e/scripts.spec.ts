import { randomBytes } from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { createReadStream, existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { dirname, isAbsolute, join, relative, resolve, sep } from 'node:path'
import { expect, test, type Page } from '@playwright/test'
import { openSavedOperation } from './operation-record'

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
  await page.context().clearCookies()
  await page.goto('/login')
  for (let attempt = 0; attempt < 2; attempt++) {
    const res = await page.request.post('/api/v1/auth/login', { headers: { Origin: new URL(page.url()).origin }, data: { username: process.env.FLS_GO_E2E_USERNAME, password: process.env.FLS_GO_E2E_PASSWORD, remember: false, mode: 'cookie' } })
    if (res.status() === 200) break
    if (res.status() !== 429 || attempt === 1) throw new Error(`Login failed: ${res.status()}`)
    const delay = Math.max(1, Math.min(60, Number(res.headers()['retry-after'] ?? 60)))
    await page.waitForTimeout((delay + 1) * 1000)
  }
  await page.goto('/tasks')
  await page.locator('h1').filter({ hasText: /^(任务|通知推送)$/ }).first().waitFor({ timeout: 15000 })
  if (new URL(page.url()).pathname === '/onboarding') {
    await page.getByRole('button', { name: '跳过并继续' }).click()
    await page.getByRole('button', { name: '跳过并完成' }).click()
    await expect(page).toHaveURL(/\/tasks$/)
  }
  await expect(page.getByRole('heading', { name: '任务', exact: true })).toBeVisible()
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
    const taskConfig = new URL(page.url()).pathname.endsWith('/config')
    const editorText = page.getByLabel(taskConfig ? '配置文本' : '脚本文本', { exact: true })
    await expect(editorText).toBeVisible()
    const nav = page.locator('.main-navigation').getByRole('link', { name: taskConfig ? '任务' : '脚本文件', exact: true, includeHidden: true })
    await expect(nav).toHaveClass(/router-link-active/)
    await expect(nav).toHaveAttribute('aria-current', 'page')
    await expect.poll(() => editorText.evaluate(el => el.getBoundingClientRect().width >= 240)).toBe(true)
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
  await page.getByRole('button', { name: '打开文件搜索', exact: true }).click()
  await page.getByRole('dialog', { name: '搜索文件' }).getByRole('searchbox').fill('config')
  await page.getByRole('dialog', { name: '搜索文件' }).getByRole('button', { name: '搜索', exact: true }).click()
  await page.getByRole('link', { name: 'config.json', exact: true }).click()
  const before = await page.request.get(`/api/v1/scripts/file?path=${encodeURIComponent(data.path)}`)
  const version = (await before.json()).data.version
  await expect(page.getByLabel('脚本文本', { exact: true })).toHaveValue('{}\n')
  const runsBefore = (await (await page.request.get('/api/v1/runs?page=1&page_size=20')).json()).data.total
  await edit(page, '{"updated":"合成文本"}\n')
  await page.getByRole('alertdialog').getByRole('button', { name: '确认保存文件', exact: true }).click()
  await expect(page.getByRole('region', { name: '文件操作结果', exact: true })).toContainText('已成功')
  expect(readFileSync(join(data.directory, 'config.json'), 'utf8')).toBe('{"updated":"合成文本"}\n')
  await page.getByRole('button', { name: '重新加载文件', exact: true }).click()
  await expect(page.getByLabel('脚本文本', { exact: true })).toBeEnabled()
  const link = page.getByRole('link', { name: '下载文件', exact: true })
  const download = await page.request.get((await link.getAttribute('href'))!)
  expect(download.status()).toBe(200)
  expect(download.headers()['cache-control']).toBe('no-store')
  expect(download.headers()['content-type']).toBe('application/octet-stream')
  expect((await download.body()).toString()).toBe('{"updated":"合成文本"}\n')
  const stale = await page.request.get(`/api/v1/scripts/file/download?path=${encodeURIComponent(data.path)}&expected_version=${version}`)
  expect(stale.status()).toBe(409)
  await screenshots(page, 'scripts')
  const runs = await page.request.get('/api/v1/runs?page=1&page_size=20')
  expect((await runs.json()).data.total).toBe(runsBefore)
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
  await page.getByRole('button', { name: `查看任务 ${input.name} 的详情`, exact: true }).click()
  await page.getByRole('dialog').getByRole('link', { name: data.path, exact: true }).click()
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
  await expect(page.getByText('上次文件操作结果尚未确认，请不要重复操作', { exact: true })).toBeVisible()
  const unchanged = await page.request.get(`/api/v1/tasks/${task.id}`)
  expect((await unchanged.json()).data.revision).toBe(task.revision)
  const rebound = await page.request.put(`/api/v1/tasks/${task.id}`, { headers: await headers(page), data: { ...input, config_path: data.other, revision: task.revision } })
  expect(rebound.status()).toBe(200)
  await page.reload()
  await expect(page.getByLabel('配置文本', { exact: true })).toHaveValue('{"other":true}\n')
  await expect(page.getByLabel('配置文本', { exact: true })).toBeDisabled()
  await page.getByRole('button', { name: `查看文件操作记录 ${requestID}`, exact: true }).click()
  await expect(page.getByRole('region', { name: '文件操作结果', exact: true })).toContainText(data.path)
  await page.getByRole('button', { name: '查看上次操作结果', exact: true }).click()
  await expect(page.getByRole('region', { name: '文件操作结果', exact: true })).toContainText('文件确认结果')
  await expect(page.getByText('上次文件操作结果尚未确认，请不要重复操作', { exact: true })).toHaveCount(0)
  await page.getByRole('button', { name: '重新加载文件', exact: true }).click()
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

test('renames a real directory, recovers its lost receipt, updates the selected config path, and deletes another directory', async ({ page }) => {
  const data = fixture()
  await enter(page)
  const deletedPath = `${data.name}-delete`
  const deletedDirectory = join(process.env.FLS_GO_E2E_DATA_DIR!, 'runtime/scripts', deletedPath)
  mkdirSync(deletedDirectory, { recursive: true, mode: 0o700 })
  writeFileSync(join(deletedDirectory, 'nested.txt'), 'delete fixture\n', { mode: 0o600 })
  const destination = `${data.name}-renamed`
  const input = { name: `Rename ${data.name}`, remark: '', command: 'task unrelated.py', cron: '', config_path: data.path, collection_id: null, proxy_id: null,
    enabled: true, pinned: false, notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 60 } }
  const created = await page.request.post('/api/v1/tasks', { headers: await headers(page), data: input })
  expect(created.status()).toBe(201)
  const task = (await created.json()).data.result.task

  // Isolate from opaque commands left by earlier E2E specs (the reference inspector blocks renames when opaque tasks exist).
  const existingTasks = await page.request.get('/api/v1/tasks?page=1&page_size=100')
  for (const item of (await existingTasks.json()).data.items as Array<{ id: string; revision: number }>) {
    if (item.id === task.id) continue
    const del = await page.request.delete(`/api/v1/tasks/${item.id}`, { headers: await headers(page), data: { revision: item.revision } })
    expect([200, 409]).toContain(del.status())
  }
  await page.goto(`/scripts?q=${encodeURIComponent(data.name)}`)
  await page.getByRole('button', { name: `更多脚本操作 ${data.name}`, exact: true }).click()
  await page.getByRole('button', { name: '重命名', exact: true }).click()
  const editor = page.getByRole('region', { name: '脚本重命名与删除', exact: true })
  await expect(editor.getByLabel('原路径', { exact: true })).toHaveValue(data.name)
  await editor.getByLabel('新路径', { exact: true }).fill(destination)
  await editor.getByLabel('我已检查无法自动识别的任务命令', { exact: true }).check()
  await editor.getByRole('button', { name: '预览变更', exact: true }).click()
  const preview = editor.getByRole('region', { name: '文件变更预览', exact: true })
  await expect(preview).toContainText(data.name)
  await expect(preview).toContainText(destination)
  await expect(preview).toContainText(input.name)

  let renamePosts = 0
  let renameRequestID = ''
  await page.route('**/api/v1/scripts/change', async route => {
    if (route.request().method() !== 'POST') { await route.continue(); return }
    renamePosts++
    renameRequestID = route.request().headers()['x-request-id']!
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    await route.abort('failed')
  })
  await editor.getByRole('button', { name: '确认变更', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: '执行变更', exact: true }).click()
  await expect(editor).toContainText('上次变更结果尚未确认，请不要重复操作')
  expect(renamePosts).toBe(1)
  await expect.poll(() => existsSync(data.directory)).toBe(false)
  expect(readFileSync(join(dirname(data.directory), destination, 'config.json'), 'utf8')).toBe('{}\n')

  await page.reload()
  await page.goto(`/scripts?q=${encodeURIComponent(destination)}`)
  await page.getByRole('button', { name: `更多脚本操作 ${destination}`, exact: true }).click()
  await page.getByRole('button', { name: '重命名', exact: true }).click()
  await editor.getByRole('button', { name: `查看变更操作 ${renameRequestID}`, exact: true }).click()
  await expect(editor.getByRole('region', { name: '变更结果', exact: true })).toContainText('已成功')
  const taskAfterRename = await page.request.get(`/api/v1/tasks/${task.id}`)
  expect((await taskAfterRename.json()).data.config_path).toBe(data.path)
  const references = editor.getByRole('region', { name: '任务配置路径变更', exact: true })
  await references.getByLabel(input.name, { exact: true }).check()
  await expect(references.getByLabel('更新后的配置路径', { exact: true })).toHaveValue(`${destination}/config.json`)
  await references.getByRole('button', { name: '预览配置变更', exact: true }).click()
  await expect(references).toContainText('将更新 1 个任务')
  await references.getByRole('button', { name: '确认配置变更', exact: true }).click()
  await expect(references.getByRole('status')).toContainText('配置路径变更：已成功')
  const taskAfterReferenceUpdate = await page.request.get(`/api/v1/tasks/${task.id}`)
  expect((await taskAfterReferenceUpdate.json()).data).toMatchObject({ config_path: `${destination}/config.json`, command: 'task unrelated.py' })
  expect(await page.evaluate(() => Object.values(localStorage).join('\n'))).not.toContain(`${destination}/config.json`)
  expect(renamePosts).toBe(1)
  await page.unroute('**/api/v1/scripts/change')

  await page.goto(`/scripts?q=${deletedPath}`)
  await page.getByRole('button', { name: `更多脚本操作 ${deletedPath}`, exact: true }).click()
  await page.getByRole('button', { name: '删除', exact: true }).click()
  const freshEditor = page.getByRole('region', { name: '脚本重命名与删除', exact: true })
  await expect(freshEditor.getByLabel('原路径', { exact: true })).toHaveValue(deletedPath)
  await freshEditor.getByLabel('我已检查无法自动识别的任务命令', { exact: true }).check()
  await freshEditor.getByRole('button', { name: '预览变更', exact: true }).click()
  await expect(freshEditor.getByRole('region', { name: '文件变更预览', exact: true })).toContainText(deletedPath)
  await freshEditor.getByRole('button', { name: '确认删除', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: '执行变更', exact: true }).click()
  await expect(freshEditor.getByRole('region', { name: '变更结果', exact: true })).toContainText('已成功')
  await expect.poll(() => existsSync(deletedDirectory)).toBe(false)

  for (const width of [360, 1280]) {
    await page.setViewportSize({ width, height: 900 })
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await expect(freshEditor.getByRole('button', { name: '预览变更', exact: true })).toBeVisible()
    await page.screenshot({ path: test.info().outputPath(`scripts-change-${width}.png`), fullPage: true })
  }
})

test('copies a script from its menu and shows the localized operation in settings', async ({ page }) => {
  const data = fixture()
  await enter(page)
  await page.goto(`/scripts?path=${data.name}`)
  await page.getByRole('button', { name: '更多脚本操作 config.json', exact: true }).click()
  await page.getByRole('button', { name: '复制', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'config.json', exact: true })
  const destination = dialog.getByLabel('复制后的新路径')
  await destination.fill(data.path)
  const copy = dialog.getByRole('button', { name: '复制', exact: true })
  await expect(copy).toBeDisabled()
  await destination.fill(`${data.name}/copy.json`)
  const submitted = page.waitForRequest(r => r.method() === 'POST' && r.url().endsWith('/api/v1/scripts/copy'))
  await copy.click()
  await expect(dialog.getByRole('status')).toHaveText('复制完成。')
  await expect(page.getByRole('link', { name: 'copy.json', exact: true })).toBeVisible()
  for (const name of ['config.json', 'copy.json']) {
    expect(readFileSync(join(data.directory, name), 'utf8')).toBe('{}\n')
  }
  const record = await openSavedOperation(page, (await submitted).headers()['x-request-id']!)
  await expect(record.getByText('复制脚本', { exact: true })).toBeVisible()
  await expect(record.locator('.operation-state')).toHaveText('已成功')
})

test('pulls a real local Git repository, shows progress, and recovers its lost receipt without storing the URL', async ({ page }) => {
  const data = fixture()
  const dataRoot = resolve(process.env.FLS_GO_E2E_DATA_DIR!)
  const repositoryName = `repo-${randomBytes(5).toString('hex')}`
  const repositoryRoot = join(dataRoot, 'repositories', repositoryName)
  const workingTree = join(repositoryRoot, 'working')
  const bareRepository = join(repositoryRoot, `${repositoryName}.git`)
  mkdirSync(repositoryRoot, { recursive: true })
  execFileSync('git', ['init', '--initial-branch=main', workingTree], { stdio: 'ignore' })
  execFileSync('git', ['-C', workingTree, 'config', 'user.name', 'FLS Go E2E'], { stdio: 'ignore' })
  execFileSync('git', ['-C', workingTree, 'config', 'user.email', 'e2e@example.test'], { stdio: 'ignore' })
  const repositoryContent = 'pulled from a real local Git repository\n'
  writeFileSync(join(workingTree, 'README.txt'), repositoryContent)
  execFileSync('git', ['-C', workingTree, 'add', 'README.txt'], { stdio: 'ignore' })
  execFileSync('git', ['-C', workingTree, 'commit', '-m', 'E2E fixture'], { stdio: 'ignore' })
  execFileSync('git', ['init', '--bare', '--initial-branch=main', bareRepository], { stdio: 'ignore' })
  execFileSync('git', ['-C', workingTree, 'remote', 'add', 'origin', bareRepository], { stdio: 'ignore' })
  execFileSync('git', ['-C', workingTree, 'push', 'origin', 'main'], { stdio: 'ignore' })
  execFileSync('git', ['--git-dir', bareRepository, 'update-server-info'], { stdio: 'ignore' })
  const expectedHead = execFileSync('git', ['-C', workingTree, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim()

  const serverRoot = resolve(repositoryRoot)
  const server = createServer((request, response) => {
    if (request.method !== 'GET') { response.writeHead(405).end(); return }
    const pathname = decodeURIComponent(new URL(request.url ?? '/', 'http://e2e.local').pathname)
    const file = resolve(serverRoot, `.${pathname}`)
    if (!file.startsWith(`${serverRoot}${sep}`)) { response.writeHead(403).end(); return }
    const send = () => createReadStream(file).on('error', () => {
      if (!response.headersSent) response.writeHead(404)
      response.end()
    }).pipe(response)
    if (pathname.endsWith('/info/refs')) setTimeout(send, 4_000)
    else send()
  })
  await new Promise<void>((resolveListen, rejectListen) => {
    server.once('error', rejectListen)
    server.listen(0, '127.0.0.1', resolveListen)
  })
  const address = server.address() as AddressInfo
  const repositoryURL = `http://127.0.0.1:${address.port}/${repositoryName}.git`
  const targetName = `pulled-${randomBytes(5).toString('hex')}`
  const targetPath = `${data.name}/${targetName}`
  try {
    await enter(page)
    await page.goto(`/scripts?path=${data.name}`)
    await page.getByRole('button', { name: '新建', exact: true }).click()
    await page.getByRole('tab', { name: '从仓库拉取', exact: true }).click()
    const puller = page.getByRole('region', { name: '从 Git 仓库下载', exact: true })
    await expect(puller).toBeVisible()
    for (const width of [360, 1280]) {
      await page.setViewportSize({ width, height: 900 })
      await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    }
    await puller.getByLabel('Git 仓库地址（HTTPS 或 HTTP）', { exact: true }).fill(repositoryURL)
    await puller.getByLabel('目标目录名', { exact: true }).fill(targetName)
    await puller.getByLabel('分支或标签', { exact: true }).fill('main')

    let submissions = 0
    let requestID = ''
    await page.route('**/api/v1/scripts/repo-pull', async route => {
      if (route.request().method() !== 'POST') { await route.continue(); return }
      submissions++
      requestID = route.request().headers()['x-request-id']!
      const response = await route.fetch()
      expect(response.status()).toBe(202)
      await route.abort('failed')
    })
    await puller.getByRole('button', { name: '开始下载', exact: true }).click()
    await expect(puller.getByText('无法确认是否保存成功，请先查看操作记录，不要重复操作。', { exact: true })).toBeVisible()
    expect(submissions).toBe(1)
    expect(requestID).toMatch(/^[0-9a-f]{32}$/)

    await page.reload()
    await page.getByRole('button', { name: '新建', exact: true }).click()
    await page.getByRole('tab', { name: '从仓库拉取', exact: true }).click()
    const receipt = page.getByRole('region', { name: '操作记录', exact: true })
    await expect(receipt.getByText(`连接中 · ${targetPath}`, { exact: true })).toBeVisible({ timeout: 15_000 })
    await expect(receipt.locator('.operation-state')).toHaveText('已成功', { timeout: 30_000 })
    await expect(receipt.locator('.repo-result')).toContainText('已发布')
    expect(readFileSync(join(data.directory, targetName, 'README.txt'), 'utf8')).toBe(repositoryContent)

    const operationResponse = await page.request.get(`/api/v1/operations/by-request/${requestID}`)
    expect(operationResponse.status()).toBe(200)
    const operation = (await operationResponse.json()).data
    expect(operation).toMatchObject({ kind: 'scripts.repo_pull', state: 'succeeded' })
    expect(JSON.stringify(operation)).not.toContain(repositoryURL)
    const jobResponse = await page.request.get(`/api/v1/jobs/${operation.result.job_id}`)
    expect((await jobResponse.json()).data.result).toMatchObject({ path: targetPath, ref: 'main', head: expectedHead, outcome: 'applied' })
    expect(await page.evaluate(() => Object.values(localStorage).join('\n'))).not.toContain(repositoryURL)
    expect(submissions).toBe(1)
  } finally {
    await new Promise<void>((resolveClose, rejectClose) => server.close(error => error ? rejectClose(error) : resolveClose()))
  }
})

test('preserves an in-memory draft after a stale file failure and rebinds only on explicit reread', async ({ page }) => {
  const data = fixture()
  await enter(page)
  await page.goto(`/scripts?path=${data.name}&file=${encodeURIComponent(data.path)}`)
  await edit(page, '{"draft":true}\n')
  writeFileSync(join(data.directory, 'config.json'), '{"external":true}\n')
  await page.getByRole('alertdialog').getByRole('button', { name: '确认保存文件', exact: true }).click()
  await expect(page.getByRole('region', { name: '文件操作结果', exact: true })).toContainText('已失败')
  await expect(page.getByLabel('脚本文本', { exact: true })).toHaveValue('{"draft":true}\n')
  await expect(page.getByRole('button', { name: '预览文件变更', exact: true })).toBeDisabled()
  await page.getByRole('button', { name: '重新加载文件', exact: true }).click()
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
  const downloaded = await page.request.get((await page.getByRole('link', { name: '下载文件', exact: true }).getAttribute('href'))!)
  expect(downloaded.status()).toBe(200)
  expect(await downloaded.body()).toEqual(Buffer.from([0, 255, 1]))
  const requests: string[] = []
  page.on('request', request => { if (request.url().includes('/api/v1/scripts/')) requests.push(request.url()) })
  await page.goto('/scripts?path=..%2Funsafe')
  await expect(page.getByRole('alert')).toContainText('填写内容有误')
  expect(requests).toHaveLength(0)
})
