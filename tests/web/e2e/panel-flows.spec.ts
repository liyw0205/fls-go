import { execFileSync } from 'node:child_process'
import { createHmac, randomBytes } from 'node:crypto'
import { readFileSync, unlinkSync } from 'node:fs'
import { createServer as createHTTPServer } from 'node:http'
import { createServer } from 'node:https'
import type { AddressInfo } from 'node:net'
import type { Locator, Page } from '@playwright/test'
import { e2ePassword, e2eUsername, expect, startServer, test } from './fixtures'
import { viewportMatrix } from './viewports'

async function fits(page: Page, surface: Locator) {
  await expect(surface).toBeVisible()
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await expect.poll(() => surface.evaluate(el => {
    const rect = el.getBoundingClientRect()
    return document.documentElement.scrollWidth <= innerWidth && rect.left >= -1 && rect.right <= innerWidth + 1
      && el.scrollWidth <= el.clientWidth + 1
  })).toBe(true)
}

async function writeHeaders(page: Page, origin: string) {
  const response = await page.request.get('/api/v1/auth/session')
  expect(response.status()).toBe(200)
  return { Origin: origin, 'X-CSRF-Token': (await response.json()).data.csrf_token as string,
    'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') }
}

async function noStoredSecrets(page: Page, ...secrets: string[]) {
  expect(await page.evaluate(values => {
    const storage = JSON.stringify([localStorage, sessionStorage])
    return values.some(value => storage.includes(value))
  }, secrets)).toBe(false)
}

async function loginAgain(page: Page, password: string) {
  await expect(page).toHaveURL(/\/login\?/)
  await page.getByLabel('用户名', { exact: true }).fill(e2eUsername)
  await page.getByLabel('密码', { exact: true }).fill(password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
}

// RFC 6238 authenticator for the disposable account's own enrollment URI.
function totp(secret: string, step: number) {
  const bits = Array.from(secret, c => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('')
  const key = Buffer.from(bits.match(/.{8}/g)!.map(byte => parseInt(byte, 2)))
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(step))
  const digest = createHmac('sha1', key).update(counter).digest()
  const number = digest.readUInt32BE(digest[19] & 15) & 0x7fffffff
  return String(number % 1_000_000).padStart(6, '0')
}

type LocalCatalog = { origin: string; cert: string; requests: string[] }

// The catalog requires HTTPS. Trust the ephemeral loopback certificate only in
// this test's child process, leaving the machine's trust store untouched.
const online = test.extend<{ catalog: LocalCatalog }>({
  catalog: async ({}, use, info) => {
    const cert = info.outputPath('loopback.pem')
    const key = info.outputPath('loopback.key')
    execFileSync('openssl', ['req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1',
      '-nodes', '-days', '1', '-subj', '/CN=127.0.0.1', '-addext', 'subjectAltName=IP:127.0.0.1',
      '-keyout', key, '-out', cert], { stdio: 'pipe' })
    const tls = { key: readFileSync(key), cert: readFileSync(cert) }
    unlinkSync(key)
    const requests: string[] = []
    const server = createServer(tls, (req, res) => {
      requests.push(req.url!)
      if (req.url === '/bootstrap.json') return res.end('[]')
      if (req.url === '/example.sh') return res.end('#!/bin/sh\necho local-example\n')
      if (req.url !== '/catalog.json') return res.writeHead(404).end()
      const link = `${origin}/example.sh`
      res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify([
        { id: 'local', type: 'raw', name: '本机脚本', category: '工具', link, link_name: 'example.sh',
          install: 'echo local-install-started; exec sleep 90',
          task_cron: [{ name: '本机模板任务', command: 'task example.sh' }] },
        { id: 'other', type: 'raw', name: '其他脚本', category: '其他', link, link_name: 'other.sh' },
      ]))
    })
    await new Promise<void>((resolve, reject) => server.once('error', reject).listen(0, '127.0.0.1', resolve))
    const origin = `https://127.0.0.1:${(server.address() as AddressInfo).port}`
    try { await use({ origin, cert, requests }) } finally {
      server.closeAllConnections()
      await new Promise<void>(resolve => server.close(() => resolve()))
    }
  },
  e2eServer: async ({ catalog }, use) => {
    const previous = process.env.SSL_CERT_FILE
    process.env.SSL_CERT_FILE = catalog.cert
    const server = await startServer().finally(() => {
      if (previous === undefined) delete process.env.SSL_CERT_FILE
      else process.env.SSL_CERT_FILE = previous
    })
    try { await use(server) } finally { await server.stop() }
  },
})

for (const viewport of viewportMatrix) {
  test.describe(`panel at ${viewport.width}px`, () => {
    test.use({ viewport })

    test('rejects a stale edit and recovers a lost settings response by its original request', async ({ page, e2eServer }) => {
      const endpoint = '/api/v1/settings/panel'
      await page.goto('/settings')
      const active = page.getByLabel('最多同时运行的任务数')
      const save = page.getByRole('button', { name: '保存设置', exact: true })
      await expect(active).toBeEditable()
      await fits(page, page.getByRole('region', { name: '运行容量' }))
      await active.fill('33')
      await expect(save).toBeDisabled()
      await active.fill('7')
      const settings = (await (await page.request.get(endpoint)).json()).data
      const competingEdit = await page.request.put(endpoint, {
        headers: await writeHeaders(page, e2eServer.baseURL), data: { ...settings, max_active_runs: 9 },
      })
      expect(competingEdit.status()).toBe(200)
      const conflict = page.waitForResponse(r => r.url().endsWith(endpoint) && r.request().method() === 'PUT')
      await save.click()
      expect((await conflict).status()).toBe(409)
      await expect(page.getByText(/面板设置在另一个窗口中更新过/)).toBeVisible()
      await expect(active).toHaveValue('9')

      const writes: string[] = []
      await page.route(`**${endpoint}`, async route => {
        if (route.request().method() !== 'PUT') return route.continue()
        writes.push(route.request().headers()['x-request-id'])
        const result = await route.fetch()
        expect(result.status()).toBe(200)
        await route.abort('failed')
      })
      // The inline receipt reader may start before the PUT reaches the server.
      const lookups = '**/api/v1/operations/by-request/**'
      await page.route(lookups, route => route.abort('failed'))
      await active.fill('11')
      await save.click()
      await expect(page.getByText(/还无法确认结果/)).toBeVisible()
      await page.reload()
      await expect(page.getByText(/正在确认设置是否已保存/)).toBeVisible()
      await expect(active).toBeDisabled()
      const retryLookup = page.getByRole('button', { name: '刷新结果' })
      await expect(retryLookup).toBeEnabled()
      await page.unroute(lookups)
      const receipt = page.waitForResponse(r => r.url().endsWith(`/operations/by-request/${writes[0]}`))
      await retryLookup.click()
      expect((await (await receipt).json()).data.state).toBe('succeeded')
      await expect(active).toBeEditable()
      await expect(active).toHaveValue('11')
      await expect(save).toBeDisabled()
      expect(writes).toHaveLength(1)
    })

    test('inspects local runtimes and filters installation history without installing software', async ({ page }) => {
      await page.goto('/dependencies')
      const runtimes = page.getByRole('region', { name: '脚本运行所需程序' })
      await expect(runtimes.getByRole('heading', { name: 'Python', exact: true })).toBeVisible({ timeout: 30000 })
      await fits(page, runtimes)
      await page.getByRole('tab', { name: 'Python 包' }).click()
      await expect(page.getByRole('searchbox', { name: '搜索已安装包' })).toBeVisible()
      await page.getByRole('tab', { name: '安装记录' }).click()
      const history = page.getByRole('region', { name: '安装与卸载历史' })
      const request = page.waitForResponse(r => new URL(r.url()).searchParams.get('kind') === 'runners.install')
      await history.getByRole('combobox').selectOption({ label: '运行环境' })
      expect((await request).status()).toBe(200)
      await expect(history).toContainText('暂无记录')
      await fits(page, history)
    })

    test('rotates the password and revokes the old session', async ({ page, request }) => {
      await page.goto('/security')
      const password = page.getByRole('region', { name: '密码', exact: true })
      const rotated = `synthetic-${randomBytes(8).toString('hex')}`
      await password.getByLabel('当前密码').fill(e2ePassword)
      await password.getByLabel('新密码', { exact: true }).fill(rotated)
      await password.getByLabel('确认新密码').fill('not-the-same')
      const change = password.getByRole('button', { name: '修改密码' })
      await expect(change).toBeDisabled()
      await password.getByLabel('确认新密码').fill(rotated)
      await fits(page, password)
      // The request fixture retains a separate copy of the original session cookie.
      expect((await request.get('/api/v1/settings/auth')).status()).toBe(200)
      await change.click()
      await loginAgain(page, rotated)
      await expect(page).toHaveURL(/\/security$/)
      expect((await request.get('/api/v1/settings/auth')).status()).toBe(401)
      await noStoredSecrets(page, rotated, e2ePassword)
    })

    test('enrolls a local authenticator and requires it on the next login', async ({ page }) => {
      test.setTimeout(120_000)
      const factor = page.getByRole('region', { name: '动态验证码', exact: true })
      await page.goto('/security')
      // The disposable account fixture performs setup/login. Let the real
      // per-peer auth limiter window expire instead of weakening it in tests.
      await page.waitForTimeout(61_000)
      await factor.getByLabel('当前密码').fill(e2ePassword)
      await factor.getByRole('button', { name: '开始设置' }).click()
      const uri = new URL(await factor.locator('code').filter({ hasText: /^otpauth:/ }).innerText())
      const secret = uri.searchParams.get('secret')!
      expect(uri.protocol).toBe('otpauth:')
      await fits(page, factor)
      await noStoredSecrets(page, secret, e2ePassword)
      const enrolledStep = Math.floor(Date.now() / 30000)
      await factor.getByLabel('动态验证码', { exact: true }).fill(totp(secret, enrolledStep))
      const confirmResponse = page.waitForResponse(response => response.url().endsWith('/settings/totp/confirm') && response.request().method() === 'POST')
      await factor.getByRole('button', { name: '确认并启用' }).click()
      expect((await confirmResponse).status()).toBe(200)
      await loginAgain(page, e2ePassword)
      await expect(page).toHaveURL(/\/verify\?/)
      // Confirmation consumes the first code. Use the next accepted authenticator step.
      const loginStep = Math.max(enrolledStep + 1, Math.floor(Date.now() / 30000))
      await page.getByLabel('验证码', { exact: true }).fill(totp(secret, loginStep))
      await page.getByRole('button', { name: '验证身份' }).click()
      await expect(page).toHaveURL(/\/security$/)
      await expect(factor).toContainText('状态：已启用')
      await expect(factor.locator('code')).toHaveCount(0)
      await noStoredSecrets(page, secret, e2ePassword)
    })

    test('saves Telegram verification privately and delivers one enrollment code to loopback', async ({ page }) => {
      test.setTimeout(120_000)
      const token = `12345:${randomBytes(16).toString('hex')}`
      const codes: string[] = []
      const receiver = createHTTPServer((req, res) => {
        if (req.method !== 'POST' || req.url !== `/bot${token}/sendMessage`) return res.writeHead(404).end()
        let body = ''
        req.setEncoding('utf8').on('data', chunk => { body += chunk }).on('end', () => {
          const message = JSON.parse(body)
          if (message.chat_id === '123456') codes.push(message.text.match(/\b\d{6}\b/)?.[0] ?? '')
          res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ ok: true, result: { message_id: 1 } }))
        })
      })
      await new Promise<void>((resolve, reject) => receiver.once('error', reject).listen(0, '127.0.0.1', resolve))
      try {
        await page.goto('/security')
        const telegram = page.getByRole('region', { name: 'Telegram 验证', exact: true })
        await telegram.getByLabel('Telegram 聊天 ID').fill('123456')
        await telegram.getByLabel('机器人 Token').fill(token)
        await telegram.getByLabel('API 地址（可选）').fill(`http://127.0.0.1:${(receiver.address() as AddressInfo).port}`)
        await telegram.getByLabel('当前密码').fill(e2ePassword)
        await telegram.getByRole('button', { name: '保存 Telegram 配置' }).click()
        await loginAgain(page, e2ePassword)
        const freshTelegram = page.getByRole('region', { name: 'Telegram 验证', exact: true })
        await expect(freshTelegram).toContainText('已保存（不会显示）')
        await expect(freshTelegram.getByLabel('机器人 Token')).toHaveValue('')
        expect(codes).toHaveLength(0)
        await noStoredSecrets(page, token, e2ePassword)
        // Reset only the real one-minute per-peer limiter by waiting; never
        // spoof forwarding headers or alter the production threshold.
        await page.waitForTimeout(61_000)
        const enrollment = freshTelegram.locator('form').filter({ hasText: '发送确认码' })
        await enrollment.getByLabel('当前密码').fill(e2ePassword)
        await enrollment.getByRole('button', { name: '发送确认码' }).click()
        await expect(freshTelegram).toContainText('验证码已发送')
        await fits(page, freshTelegram)
        expect(codes).toHaveLength(1)
        await telegram.getByLabel('Telegram 验证码').fill(codes[0])
        const confirmResponse = page.waitForResponse(r => r.url().endsWith('/settings/auth/notification/confirm') && r.request().method() === 'POST')
        await telegram.getByRole('button', { name: '确认并启用' }).click()
        expect((await confirmResponse).status()).toBe(200)
        await expect(page).toHaveURL(/\/login\?/)
        expect(codes).toHaveLength(1)
        await noStoredSecrets(page, token, e2ePassword)
      } finally {
        receiver.closeAllConnections()
        await new Promise<void>(resolve => receiver.close(() => resolve()))
      }
    })

    test('imports a shell script, recovers a lost debug start, tails its output and stops the same run', async ({ page }) => {
      test.skip(process.platform === 'win32', 'Uses the local POSIX shell')
      const name = 'panel-debug.sh'
      const output = 'debug-ready-' + 'x'.repeat(90)
      const script = `#!/bin/sh\necho first-line\ni=0; while [ "$i" -lt 420 ]; do echo "$i"; i=$((i+1)); done\necho ${output}\nexec sleep 90\n`
      await page.goto('/scripts')
      await page.getByRole('button', { name: '新建', exact: true }).click()
      await page.getByRole('tab', { name: '导入文件' }).click()
      await page.getByLabel('选择文件', { exact: true }).setInputFiles({ name, mimeType: 'text/plain', buffer: Buffer.from(script) })
      const upload = page.waitForResponse(r => r.url().includes('/api/v1/scripts/import') && r.request().method() === 'POST')
      await page.getByRole('button', { name: '导入', exact: true }).click()
      const imported = await upload
      expect(imported.status()).toBe(202)
      const job = (await imported.json()).data.job.id
      await expect.poll(async () => (await (await page.request.get(`/api/v1/jobs/${job}`)).json()).data.status, { timeout: 15000 }).toBe('succeeded')
      await page.reload()
      const openDebug = async () => {
        await page.getByRole('button', { name: `更多脚本操作 ${name}` }).click()
        await page.getByRole('button', { name: '调试', exact: true }).click()
      }
      await openDebug()
      const starts: string[] = []
      let runID = ''
      await page.route('**/api/v1/scripts/debug-runs', async route => {
        starts.push(route.request().headers()['x-request-id'])
        const result = await route.fetch()
        expect(result.status()).toBe(202)
        runID = (await result.json()).data.run.id
        await route.abort('failed')
      })
      const debug = page.getByRole('region', { name: '脚本调试' })
      const start = debug.getByRole('button', { name: '启动', exact: true })
      await start.click()
      await expect(page.getByText(/还无法确认结果/)).toBeVisible()
      await expect(start).toBeDisabled()
      await page.reload()
      const lookup = page.waitForResponse(r => r.url().endsWith(`/operations/by-request/${starts[0]}`))
      await openDebug()
      expect((await lookup).status()).toBe(200)
      const state = debug.getByRole('region', { name: '调试运行状态' })
      await expect(state).toContainText(runID)
      await expect(state.getByLabel('调试日志')).toContainText(output, { timeout: 20000 })
      await expect(state.getByLabel('调试日志')).not.toContainText('first-line')
      await fits(page, page.getByRole('dialog'))
      await expect(start).toBeDisabled()
      await debug.getByRole('button', { name: '停止', exact: true }).click()
      await expect(state).toContainText('已停止', { timeout: 20000 })
      await expect(state).toContainText(runID)
      await expect(start).toBeEnabled()
      expect(starts).toHaveLength(1)
      await noStoredSecrets(page, name, output)
    })

    test('searches a real log, reads the tail, cancels then confirms deletion and saves retention', async ({ page, e2eServer }) => {
      test.skip(process.platform === 'win32', 'Uses a POSIX task command')
      const headers = () => writeHeaders(page, e2eServer.baseURL)
      const name = 'panel-log-' + 'a'.repeat(70)
      const created = await page.request.post('/api/v1/tasks', { headers: await headers(), data: {
        name, remark: '', command: `printf 'local log marker\\n'`, cron: '', config_path: null, collection_id: null,
        proxy_id: null, enabled: true, pinned: false, notify: { mode: 'none', ids: [] },
        random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 5 },
      } })
      expect(created.status()).toBe(201)
      const task = (await created.json()).data.result.task
      const started = await page.request.post(`/api/v1/tasks/${task.id}/runs`, { headers: await headers(), data: { revision: task.revision } })
      expect(started.status()).toBe(202)
      const runID = (await started.json()).data.run.id
      const run = async () => (await (await page.request.get(`/api/v1/runs/${runID}`)).json()).data
      await expect.poll(async () => (await run()).status, { timeout: 20000 }).toBe('success')
      await page.goto('/logs')
      const search = async (query: string) => {
        await page.getByRole('button', { name: '打开日志搜索' }).click()
        const dialog = page.getByRole('dialog', { name: '搜索日志' })
        await dialog.getByRole('searchbox').fill(query)
        await dialog.getByRole('button', { name: '搜索', exact: true }).click()
      }
      await search('no-such-local-log')
      await expect(page.getByText('没有匹配的日志')).toBeVisible()
      await search('panel-log')
      const row = page.getByRole('article').filter({ hasText: name })
      await fits(page, row)
      await row.getByRole('button', { name: /最新日志/ }).click()
      const tail = page.getByRole('dialog', { name: '日志内容' })
      await expect(tail).toContainText('local log marker')
      await fits(page, tail)
      await page.keyboard.press('Escape')
      const remove = row.getByRole('button', { name: /^删除/ })
      await remove.click()
      const confirmation = page.getByRole('alertdialog', { name: '删除日志' })
      await confirmation.getByRole('button', { name: '返回' }).click()
      await expect(remove).toBeFocused()
      await remove.click()
      await confirmation.getByRole('button', { name: '删除日志' }).click()
      await expect(page.getByText('没有匹配的日志')).toBeVisible()
      expect((await run()).status).toBe('success')
      const policy = page.getByRole('tab', { name: '自动清理' })
      await policy.click()
      await page.getByLabel('保留天数').fill('13')
      await page.getByRole('button', { name: '保存策略' }).click()
      await expect(page.getByRole('region', { name: '自动清理' })).toContainText('更新于')
      await page.reload()
      await expect(page.getByText('暂无可管理的日志')).toBeVisible()
      await policy.click()
      await expect(page.getByLabel('保留天数')).toHaveValue('13')
    })

    online('switches a local HTTPS catalog, imports one template and recovers a cancelled install log', async ({ page, e2eServer, catalog }) => {
      // A first visit can initiate an automatic fetch. Set and verify a local
      // source before the browser ever opens the catalog route.
      const sourcePath = '/api/v1/online-scripts/source'
      const url = `${catalog.origin}/bootstrap.json`
      const bootstrap = await page.request.put(sourcePath, { headers: await writeHeaders(page, e2eServer.baseURL), data: { url } })
      expect(bootstrap.status()).toBe(202)
      const job = (await bootstrap.json()).data.submission.job.id
      await expect.poll(async () => (await (await page.request.get(`/api/v1/jobs/${job}`)).json()).data.status, { timeout: 15000 }).toBe('succeeded')
      expect((await (await page.request.get(sourcePath)).json()).data.url).toBe(url)
      await page.goto('/online-scripts')
      await expect(page.getByText('目录为空', { exact: true })).toBeVisible()
      const source = page.getByRole('dialog', { name: '脚本源设置' })
      await page.getByRole('button', { name: '脚本源设置' }).click()
      await source.getByRole('button', { name: '添加源' }).click()
      await source.getByLabel('自定义源名称').fill('本机目录')
      await source.getByLabel('自定义源目录地址').fill(`${catalog.origin}/catalog.json`)
      await fits(page, source)
      const change = page.waitForResponse(r => r.url().endsWith(sourcePath) && r.request().method() === 'PUT')
      await source.getByRole('button', { name: '保存并使用' }).click()
      expect((await change).status()).toBe(202)
      await source.getByRole('button', { name: '完成' }).click()
      const list = page.getByRole('list', { name: '在线脚本列表' })
      await expect(list.getByRole('heading')).toHaveCount(2, { timeout: 20000 })
      const refresh = page.getByRole('button', { name: '更新脚本目录' })
      await expect(refresh).toBeEnabled({ timeout: 15000 })
      expect(catalog.requests).toEqual(['/bootstrap.json', '/catalog.json'])
      const refreshed = page.waitForResponse(r => r.url().endsWith('/online-scripts/refresh'))
      await refresh.click()
      expect((await refreshed).status()).toBe(202)
      await expect(refresh).toBeEnabled({ timeout: 15000 })
      await page.getByRole('button', { name: /^工具/ }).click()
      await expect.poll(() => new URL(page.url()).searchParams.get('category')).toBe('工具')
      await expect(list.getByRole('heading')).toHaveCount(1)
      await list.getByRole('button', { name: '查看详情与安装' }).click()
      const details = page.getByRole('dialog', { name: /本机脚本/ })
      await details.getByRole('tab', { name: /任务模板/ }).click()
      await details.getByRole('checkbox', { name: '本机模板任务' }).check()
      await expect(details.getByRole('checkbox', { name: '导入后立即启用' })).not.toBeChecked()
      await fits(page, details)
      const published = (await (await page.request.get('/api/v1/online-scripts?page=1&page_size=20')).json()).data
      const selectedScript = published.items.find((item: { id: string }) => item.id === 'local')
      expect(selectedScript?.version).toMatch(/^[a-f0-9]{64}$/)
      expect(selectedScript.version).not.toBe(published.source.version)
      const importRequest = page.waitForRequest(r => r.url().endsWith('/online-scripts/tasks/import') && r.method() === 'POST')
      await details.getByRole('button', { name: '导入所选任务' }).click()
      expect((await importRequest).postDataJSON().expected_version).toBe(selectedScript.version)
      await expect(page.getByText(/已导入 1 个任务，跳过 0 个重复任务/)).toBeVisible()
      await details.getByRole('tab', { name: '安装说明' }).click()
      await details.getByRole('button', { name: '下载并执行安装命令' }).click()
      const confirm = page.getByRole('alertdialog', { name: '安装在线脚本' })
      await expect(confirm).toContainText('example.sh')
      await expect(confirm).toContainText('local-install-started')
      expect(catalog.requests).not.toContain('/example.sh')
      const installed = page.waitForResponse(r => r.url().endsWith('/online-scripts/install'))
      await confirm.getByRole('button', { name: '开始安装' }).click()
      expect((await installed).status()).toBe(202)
      await details.getByRole('button', { name: '关闭脚本详情' }).click()
      // Reopen while the command is running, using the original operation only.
      await page.reload()
      const operation = page.getByRole('region', { name: '操作记录', exact: true })
      await expect(operation.locator('pre')).toContainText('local-install-started', { timeout: 20000 })
      await operation.getByRole('button', { name: '取消后台任务' }).click()
      await page.getByRole('alertdialog').getByRole('button', { name: '确认取消', exact: true }).click()
      // The raw file is already published when the command is stopped.
      await expect(operation).toContainText('install_cancelled_partial', { timeout: 20000 })
      await page.reload()
      await page.getByRole('tab', { name: '处理历史' }).click()
      await page.getByRole('button', { name: '脚本安装', exact: true }).click()
      await page.getByRole('button', { name: /^脚本安装 · 部分完成/ }).click()
      const history = page.locator('.history-panel').filter({ has: page.getByRole('button', { name: '脚本安装', exact: true }) })
      await expect(history.getByRole('region', { name: '操作记录', exact: true }).locator('pre')).toContainText('local-install-started')
      await page.goto('/scripts?file=example.sh')
      await expect(page.getByLabel('脚本文本', { exact: true })).toHaveValue('#!/bin/sh\necho local-example\n')
      await page.goto('/tasks')
      await expect(page.getByRole('heading', { name: '本机模板任务', exact: true })).toHaveCount(1)
      expect(catalog.requests).toEqual(['/bootstrap.json', '/catalog.json', '/catalog.json', '/example.sh'])
    })
  })
}
