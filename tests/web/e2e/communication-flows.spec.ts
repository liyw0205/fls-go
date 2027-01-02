import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { createServer } from 'node:http'
import type { Page } from '@playwright/test'
import { e2ePassword, e2eUsername, expect, test as base } from './fixtures'
import { coreViewports } from './viewports'

interface Receiver {
  url: string
  messages: { path: string; title: string; content: string }[]
  probes: { target: string; auth?: string }[]
  testResponse: 'accept' | 'reject' | 'hold'
}

// Each case gets its own panel and loopback receiver. The HTTP proxy terminates
// requests here too: it never forwards a probe, even if given a bad target.
const test = base.extend<{ receiver: Receiver }>({
  receiver: async ({ e2eServer }, use) => {
    expect(new URL(e2eServer.baseURL).hostname).toBe('127.0.0.1')
    const receiver: Receiver = { url: '', messages: [], probes: [], testResponse: 'accept' }
    const server = createServer((request, response) => {
      const path = request.url ?? ''
      if (path.startsWith('http://')) {
        receiver.probes.push({ target: path, auth: request.headers['proxy-authorization'] })
        response.end('local proxy response')
        return
      }
      let body = ''
      request.setEncoding('utf8')
      request.on('data', chunk => { body += chunk })
      request.on('end', () => {
        try {
          const { title, content } = JSON.parse(body)
          receiver.messages.push({ path, title, content })
          if (title === 'FLS notification test') {
            if (receiver.testResponse === 'hold') return
            if (receiver.testResponse === 'reject') response.statusCode = 422
          }
        } catch { response.statusCode = 400 }
        response.end()
      })
    })
    server.listen(0, '127.0.0.1')
    await once(server, 'listening')
    try {
      const address = server.address()
      if (!address || typeof address === 'string') throw new Error('Missing receiver port')
      receiver.url = `http://127.0.0.1:${address.port}`
      await use(receiver)
    } finally {
      const closed = once(server, 'close')
      server.close()
      server.closeAllConnections()
      await closed
    }
  },
})

async function fits(page: Page) {
  await expect.poll(() => page.evaluate(() => {
    const overflow = [...document.querySelectorAll<HTMLElement>('[role=dialog], .channel-list h2, .delivery-card h3, .proxy-info h2, .selected-channels li')]
      .filter(el => el.clientWidth && el.scrollWidth > el.clientWidth + 1).map(el => el.tagName)
    if (document.documentElement.scrollWidth > innerWidth) overflow.push('page')
    return overflow
  })).toEqual([])
}

async function privateStorage(page: Page, ...values: string[]) {
  const stored = await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]))
  for (const value of values) expect(stored).not.toContain(value)
}

async function createWebhook(page: Page, name: string, url: string) {
  await page.getByRole('button', { name: '新建渠道', exact: true }).click()
  await page.getByRole('dialog', { name: '选择渠道类型' }).getByRole('button', { name: /Webhook/ }).click()
  await page.locator('#notify-name').fill(name)
  await page.locator('#notify-WEBHOOK_URL').fill(url)
  await fits(page)
  const saved = page.waitForResponse(r => r.url().endsWith('/api/v1/notifications') && r.request().method() === 'POST')
  await page.getByRole('button', { name: '保存渠道' }).click()
  const response = await saved
  expect(response.status()).toBe(201)
  expect(await response.text()).not.toContain(url)
  await expect(page.getByRole('heading', { name, exact: true })).toBeVisible()
  return (await response.json()).data.resource_id as string
}

async function sendTest(page: Page, name: string) {
  const submitted = page.waitForResponse(r => /\/notifications\/[^/]+\/test$/.test(r.url()) && r.request().method() === 'POST')
  await page.getByRole('button', { name: `测试 ${name}`, exact: true }).click()
  const response = await submitted
  expect(response.status()).toBe(202)
  return (await response.json()).data.job.id as string
}

async function detail(page: Page, id: string) {
  await page.getByRole('button', { name: `查看发送记录 ${id}` }).click()
  const dialog = page.getByRole('dialog', { name: '发送详情' })
  await expect(dialog).toContainText(id)
  return dialog
}

// Commit the actual write, lose its response and interrupt the first recovery.
// A subsequent navigation must read this exact receipt without another write.
async function loseUpdate(page: Page, path: string) {
  let id = '', writes = 0, blocked = true
  await page.route(`**/api/v1/${path}`, async route => {
    if (route.request().method() !== 'PUT' || ++writes > 1) return route.continue()
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    id = (await response.json()).data.request_id
    await route.abort('failed')
  })
  await page.route('**/api/v1/operations/by-request/*', route =>
    blocked && id && route.request().url().endsWith(`/${id}`) ? route.abort('failed') : route.continue())
  return async () => {
    expect(id).toMatch(/^[0-9a-f]{32}$/)
    blocked = false
    const recovered = page.waitForResponse(r => r.url().endsWith(`/api/v1/operations/by-request/${id}`))
    await page.reload()
    expect((await (await recovered).json()).data).toMatchObject({ request_id: id, state: 'succeeded' })
    expect(writes).toBe(1)
  }
}

async function saveNewTask(page: Page) {
  const created = page.waitForResponse(r => r.url().endsWith('/api/v1/tasks') && r.request().method() === 'POST')
  await page.getByRole('button', { name: '保存', exact: true }).click()
  const response = await created
  expect(response.status()).toBe(201)
  const task = (await response.json()).data.result.task
  await expect(page).toHaveURL(new RegExp(`/tasks/${task.id}/edit`))
  await expect(page.locator('#task-command')).toBeEditable()
  return task
}

async function runTask(page: Page, id: string) {
  await page.goto('/tasks')
  const accepted = page.waitForResponse(r => r.url().endsWith(`/tasks/${id}/runs`) && r.request().method() === 'POST')
  await page.getByRole('button', { name: '运行任务', exact: true }).click()
  const response = await accepted
  expect(response.status()).toBe(202)
  const runID = (await response.json()).data.run.id as string
  await expect.poll(async () => (await (await page.request.get(`/api/v1/runs/${runID}`)).json()).data.status, { timeout: 30_000 }).toBe('success')
  return runID
}

async function seedChannels(page: Page, origin: string, url: string) {
  const token = (await (await page.request.get('/api/v1/auth/session')).json()).data.csrf_token
  const channels: string[] = []
  // The list is newest first. Only the two endpoints on opposite pages are enabled.
  for (let n = 1; n <= 21; n++) {
    const enabled = n === 1 || n === 21
    const result = await page.request.post('/api/v1/notifications', {
      headers: { Origin: origin, 'X-CSRF-Token': token, 'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') },
      data: { name: `通知节点${n}`, channel: 'webhook', log_mode: 'full', enabled,
        fields: { WEBHOOK_URL: { mode: 'replace', value: `${url}/node-${n}` } } },
    })
    expect(result.status()).toBe(201)
    if (enabled) channels.push((await result.json()).data.resource_id)
  }
  return channels.sort()
}

for (const viewport of coreViewports) {
  test.describe(`communication ${viewport.width}px`, () => {
    test.use({ viewport })

    test('recovers a channel edit, sets defaults and explicitly retries a rejected test', async ({ page, receiver }) => {
      await page.goto('/notifications')
      const channel = await createWebhook(page, '原渠道', `${receiver.url}/old`)
      const name = '本地通知-Webhook-长名称-0123456789'
      await page.getByRole('button', { name: '编辑 原渠道' }).click()
      await expect(page.locator('#notify-WEBHOOK_URL')).toHaveValue('')
      await page.locator('#notify-name').fill(name)
      await page.locator('#notify-WEBHOOK_URL').fill(`${receiver.url}/new`)
      await page.locator('#notify-log-mode').selectOption('trimmed')
      const recover = await loseUpdate(page, `notifications/${channel}`)
      await page.getByRole('button', { name: '保存渠道' }).click()
      await expect(page.getByText('上次通知操作结果尚未确认，请不要重复操作')).toBeVisible()
      await page.goto('/tasks')
      await page.goto('/notifications')
      await expect(page.getByRole('button', { name: '刷新结果' })).toBeVisible()
      await expect(page.getByRole('button', { name: '新建渠道' })).toBeDisabled()
      await recover()
      await page.getByRole('button', { name: `校验 ${name}` }).click()
      await expect(page.getByText(/离线校验通过/)).toBeVisible()
      const defaults = page.getByRole('checkbox', { name: '默认', exact: true })
      const update = page.waitForResponse(r => r.url().endsWith('/notifications/defaults') && r.request().method() === 'PUT')
      await defaults.click()
      expect((await (await update).json()).data.result.ids).toEqual([channel])
      await expect(defaults).toBeChecked()
      await fits(page)
      expect(receiver.messages.filter(m => m.title === 'FLS notification test')).toHaveLength(0)
      receiver.testResponse = 'reject'
      const original = await sendTest(page, name)
      await expect(page.getByText(/测试失败：接收方拒收/)).toBeVisible({ timeout: 20_000 })
      await page.getByRole('tab', { name: '发送记录' }).click()
      const failed = await detail(page, original)
      await expect(failed).toContainText('接收方拒收')
      await failed.getByRole('button', { name: '重新发送' }).click()
      const confirmation = page.getByRole('alertdialog', { name: '重新发送通知' })
      await expect(confirmation).toContainText(original)
      receiver.testResponse = 'accept'
      const retried = page.waitForResponse(r => r.url().endsWith(`/notification-deliveries/${original}/retry`))
      await confirmation.getByRole('button', { name: '确认重新发送' }).click()
      const retryID = (await (await retried).json()).data.job.id as string
      expect(retryID).not.toBe(original)
      await expect.poll(async () => (await (await page.request.get(`/api/v1/notification-deliveries/${retryID}`)).json()).data.job.status, { timeout: 15_000 }).toBe('succeeded')
      await page.reload()
      const retry = await detail(page, retryID)
      await expect(retry).toContainText('已发送成功')
      await expect(retry).toContainText(`上次发送编号：${original}`)
      await fits(page)
      expect(receiver.messages.filter(m => m.title === 'FLS notification test').map(m => m.path)).toEqual(['/new', '/new'])
      await privateStorage(page, receiver.url)
    })

    test('requests cancellation while the local test receiver has not acknowledged delivery', async ({ page, receiver }) => {
      await page.goto('/notifications')
      await createWebhook(page, '等待确认', `${receiver.url}/hold`)
      receiver.testResponse = 'hold'
      const job = await sendTest(page, '等待确认')
      await expect.poll(() => receiver.messages.some(m => m.title === 'FLS notification test')).toBe(true)
      await page.getByRole('tab', { name: '发送记录' }).click()
      const dialog = await detail(page, job)
      await dialog.getByRole('button', { name: '取消发送' }).click()
      const confirmation = page.getByRole('alertdialog', { name: '确认取消发送' })
      await expect(confirmation).toContainText(job)
      const cancelled = page.waitForResponse(r => r.url().endsWith(`/jobs/${job}/cancel`) && r.request().method() === 'POST')
      await confirmation.getByRole('button', { name: '确认取消', exact: true }).click()
      expect((await cancelled).status()).toBe(202)
      await expect(dialog).toContainText(/已请求取消|已取消|结果未知/)
      await fits(page)
      expect(receiver.messages.filter(m => m.title === 'FLS notification test')).toHaveLength(1)
    })

    test('diagnoses an unsaved proxy, rotates the password and binds the saved proxy to a real run', async ({ page, receiver }) => {
      const name = '回环代理-测试节点-0123456789'
      const oldPassword = 'synthetic-old-pass', nextPassword = 'synthetic-next-pass'
      const auth = (password: string) => `Basic ${Buffer.from(`demo:${password}`).toString('base64')}`
      const check = async (target: string, quality = false) => {
        const dialog = page.getByRole('dialog', { name: `检测 ${name}` })
        if (quality) await dialog.getByRole('radio', { name: '质量检测' }).check()
        await dialog.locator('#proxy-check-targets').fill(target)
        await dialog.getByRole('button', { name: '开始检测' }).click()
        await expect(dialog.locator('.current-result')).toContainText('检测成功', { timeout: 20_000 })
        await expect(dialog.getByText('HTTP 200')).toHaveCount(quality ? 3 : 1)
        await fits(page)
        await dialog.getByRole('button', { name: '关闭代理检测浮窗' }).click()
      }
      await page.goto('/proxies')
      await page.getByRole('tab', { name: '代理列表' }).click()
      await page.getByRole('button', { name: '新建代理' }).click()
      await page.locator('#proxy-name').fill(name)
      await page.locator('#proxy-host').fill('127.0.0.1')
      await page.locator('#proxy-port').fill(new URL(receiver.url).port)
      await page.locator('#proxy-user').fill('demo')
      await page.locator('#proxy-password-empty').uncheck()
      await page.locator('#proxy-password').fill(oldPassword)
      await page.getByRole('button', { name: '检测当前填写内容' }).click()
      await check(`${receiver.url}/draft`)
      expect(receiver.probes).toEqual([{ target: `${receiver.url}/draft`, auth: auth(oldPassword) }])
      await expect(page.locator('#proxy-password')).toHaveValue('')
      await page.locator('#proxy-password').fill(oldPassword)
      const saved = page.waitForResponse(r => r.url().endsWith('/api/v1/proxies') && r.request().method() === 'POST')
      await page.getByRole('button', { name: '保存代理' }).click()
      const proxy = (await (await saved).json()).data.result.proxy
      expect(proxy.password_set).toBe(true)
      await page.getByRole('button', { name: `编辑 ${name}` }).click()
      await expect(page.locator('#proxy-password')).toHaveValue('')
      await page.locator('#proxy-password').fill(nextPassword)
      await page.getByRole('button', { name: '保存代理' }).click()
      await expect(page.getByRole('dialog', { name: '编辑代理' })).toHaveCount(0)
      await page.getByRole('button', { name: `检测 ${name}` }).click()
      await check(`${receiver.url}/saved`, true)
      expect(receiver.probes.slice(1)).toEqual(Array(3).fill({ target: `${receiver.url}/saved`, auth: auth(nextPassword) }))
      await page.goto('/tasks/new')
      await page.locator('#task-name').fill('回环代理验证')
      await page.locator('#task-command').fill(`curl -q -fsS --max-time 5 ${receiver.url}/run`)
      const picker = page.locator('.proxy-picker .picker-trigger')
      await picker.click()
      const dialog = page.getByRole('dialog', { name: '选择代理' })
      await dialog.getByRole('searchbox').fill('回环代理')
      await dialog.getByRole('button', { name: '搜索代理' }).click()
      await dialog.getByRole('radio', { name: new RegExp(name) }).click()
      await expect(picker).toContainText(name)
      const task = await saveNewTask(page)
      expect(task.proxy_id).toBe(proxy.id)
      await expect(picker).toContainText(name)
      await runTask(page, task.id)
      await expect.poll(() => receiver.probes.at(-1), { timeout: 20_000 }).toEqual({ target: `${receiver.url}/run`, auth: auth(nextPassword) })
      await page.goto('/proxies?tab=proxies')
      const remove = page.getByRole('button', { name: `删除 ${name}` })
      await expect(page.locator('.proxy-list')).toContainText('1 项任务')
      await expect(remove).toBeDisabled()
      await fits(page)
      await page.goto(`/tasks/${task.id}/edit`)
      await expect(picker).toContainText(name)
      await picker.click()
      await dialog.getByRole('button', { name: '清除代理' }).click()
      await page.getByRole('button', { name: '保存', exact: true }).click()
      await expect(page.getByText('已保存，定时计划尚未生效').first()).toBeVisible()
      await page.goto('/proxies?tab=proxies')
      await page.getByRole('button', { name: `编辑 ${name}` }).click()
      await page.locator('#proxy-password-empty').check()
      await page.getByRole('button', { name: '保存代理' }).click()
      await expect(page.getByRole('dialog', { name: '编辑代理' })).toHaveCount(0)
      expect((await (await page.request.get(`/api/v1/proxies/${proxy.id}`)).json()).data.password_set).toBe(false)
      await remove.click()
      await page.getByRole('alertdialog').getByRole('button', { name: '确认删除' }).click()
      await expect(page.getByText('暂无代理', { exact: true })).toBeVisible()
      await privateStorage(page, oldPassword, nextPassword)
    })

    test('persists cross-page selections and distinguishes run deliveries from page events', async ({ page, receiver, e2eServer }) => {
      const ids = await seedChannels(page, e2eServer.baseURL, receiver.url)
      await page.goto('/notifications')
      const defaultNode = page.locator('.channel-list > li').filter({ has: page.getByRole('heading', { name: '通知节点21', exact: true }) })
      const defaults = defaultNode.getByRole('checkbox', { name: '默认' })
      await defaults.click()
      await expect(defaults).toBeChecked()
      await expect(defaults).toBeEnabled()
      await page.goto('/tasks/new')
      await page.locator('#task-name').fill('分页通知验证')
      await page.locator('#task-command').fill("printf 'two-local-channels\\n'")
      await page.getByRole('radio', { name: '默认策略' }).check()
      const selected = page.locator('.selected-channels')
      await expect(selected).toContainText('通知节点21')
      await page.getByRole('radio', { name: '自定义渠道' }).check()
      await page.locator('.channel-choice .picker-trigger').click()
      const dialog = page.getByRole('dialog', { name: '选择通知渠道' })
      const option = (n: number) => dialog.getByRole('checkbox', { name: `选择通知渠道 通知节点${n}`, exact: true })
      await expect(option(20)).toBeDisabled()
      await option(21).check()
      await dialog.getByRole('button', { name: '下一页通知渠道' }).click()
      await option(1).check()
      await dialog.getByRole('button', { name: '上一页通知渠道' }).click()
      await expect(option(21)).toBeChecked()
      await fits(page)
      await dialog.getByRole('button', { name: '关闭选择通知渠道' }).click()
      await expect(selected.locator('li')).toHaveCount(2)
      await privateStorage(page, ...ids, receiver.url)
      const task = await saveNewTask(page)
      expect(task.notify).toMatchObject({ mode: 'custom', ids })
      await expect(selected).toContainText('通知节点21')
      await expect(selected).toContainText('通知节点1')
      await fits(page)
      const run = await runTask(page, task.id)
      await expect.poll(() => receiver.messages.filter(m => m.content.includes('two-local-channels')).map(m => m.path).sort(), { timeout: 25_000 }).toEqual(['/node-1', '/node-21'])
      await expect.poll(() => receiver.messages.some(m => m.title === 'FLS panel opened' && m.content.includes('Page: task-new'))).toBe(true)
      type Delivery = { job: { id: string; status: string }; event?: { run_id: string }; system_event?: { page: string } }
      const deliveries = async (): Promise<Delivery[]> => (await (await page.request.get('/api/v1/notification-deliveries?page=1&page_size=100')).json()).data.items
      const forRun = (d: Delivery) => d.event?.run_id === run && d.job.status === 'succeeded'
      await expect.poll(async () => (await deliveries()).filter(forRun).length).toBe(2)
      const history = await deliveries()
      const pageEvent = history.find(d => d.system_event?.page === 'task-new' && d.job.status === 'succeeded')!
      await page.goto('/notifications?tab=deliveries')
      const system = await detail(page, pageEvent.job.id)
      await expect(system).toContainText('页面打开 · 新建任务')
      await expect(system.getByRole('link')).toHaveCount(0)
      await system.getByRole('button', { name: '关闭发送详情' }).click()
      const business = await detail(page, history.find(forRun)!.job.id)
      await expect(business.getByRole('link', { name: run })).toHaveAttribute('href', `/runs/${run}`)
      await fits(page)
      await business.getByRole('link', { name: run }).click()
      await expect(page).toHaveURL(new RegExp(`/runs/${run}$`))
      await privateStorage(page, receiver.url)
    })

    test.describe('first login', () => {
      test.use({ freshOnboarding: true })
      test('confirms the original successful delivery after losing the onboarding response', async ({ page, receiver }) => {
        await page.goto('/login')
        await page.getByLabel('用户名', { exact: true }).fill(e2eUsername)
        await page.getByLabel('密码', { exact: true }).fill(e2ePassword)
        await page.getByRole('button', { name: '登录', exact: true }).click()
        await expect(page).toHaveURL(/\/onboarding(\?|$)/)
        const name = '向导专用本地通知'
        const channel = await createWebhook(page, name, `${receiver.url}/first`)
        const job = await sendTest(page, name)
        await expect(page.getByText('已发送成功 · Webhook')).toBeVisible({ timeout: 20_000 })
        const dialog = await detail(page, job)
        await expect(dialog).toContainText('手动测试发送')
        await fits(page)
        const recover = await loseUpdate(page, 'onboarding')
        await dialog.getByRole('button', { name: '确认通知配置并继续' }).click()
        await expect(page.getByRole('button', { name: '重新加载状态' })).toBeEnabled()
        await expect(page.getByRole('button', { name: '跳过并继续' })).toBeDisabled()
        await recover()
        await expect(page.getByRole('heading', { level: 1 })).toHaveText('机器人接入')
        await expect(page.getByText('已配置', { exact: true })).toBeVisible()
        const state = (await (await page.request.get('/api/v1/onboarding')).json()).data
        expect(state).toMatchObject({ complete: false, bots: { status: 'pending' }, notification: {
          status: 'configured', configuration: { channel_id: channel, delivery_id: job },
        } })
        await page.getByRole('button', { name: '跳过并完成' }).click()
        await expect(page).not.toHaveURL(/\/onboarding/)
        expect(receiver.messages.filter(m => m.title === 'FLS notification test')).toHaveLength(1)
        await privateStorage(page, receiver.url, 'channel_revision', 'delivery_version')
      })
    })
  })
}
