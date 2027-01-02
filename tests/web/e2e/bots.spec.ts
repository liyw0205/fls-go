import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import type { Page } from '@playwright/test'
import { expect, test } from './fixtures'

interface Telegram {
  token: string
  url: string
  replies: string[]
  push: (text: string, user?: string, chat?: string) => void
  polls: () => number
  close: () => Promise<void>
}

// A local stand-in for the Bot API. It is the only Telegram endpoint this test
// talks to, so no real token or network is involved.
async function fakeTelegram(): Promise<Telegram> {
  const token = `12345:${randomBytes(16).toString('hex')}`
  const replies: string[] = []
  let queued: unknown[] = []
  let polls = 0
  let nextUpdate = 0
  const server = createServer((request, response) => {
    let body = ''
    request.setEncoding('utf8')
    request.on('data', chunk => { body += chunk })
    request.on('end', async () => {
      const path = new URL(request.url ?? '/', 'http://127.0.0.1').pathname
      if (!path.startsWith(`/bot${token}/`)) {
        response.writeHead(404).end()
        return
      }
      const method = path.slice(`/bot${token}/`.length)
      if (method === 'getMe') {
        response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
          ok: true, result: { id: 12345, is_bot: true, first_name: 'FLS', username: 'fls_test_bot' },
        }))
        return
      }
      if (method === 'getUpdates') {
        polls++
        await new Promise(resolveWait => setTimeout(resolveWait, 100))
        const batch = queued
        queued = []
        response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ ok: true, result: batch }))
        return
      }
      if (method === 'sendMessage') {
        replies.push(body)
        response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ ok: true, result: { message_id: 1 } }))
        return
      }
      response.writeHead(404).end()
    })
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const address = server.address() as AddressInfo
  return {
    token,
    url: `http://127.0.0.1:${address.port}`,
    replies,
    polls: () => polls,
    close: async () => {
      server.closeAllConnections()
      await new Promise<void>(resolveClose => server.close(() => resolveClose()))
    },
    push: (text, user = '7', chat = '10') => {
      queued.push({ update_id: ++nextUpdate, message: {
        message_id: nextUpdate, date: Math.floor(Date.now() / 1000), text,
        from: { id: Number(user), is_bot: false, first_name: 'Synthetic' },
        chat: { id: Number(chat), type: 'private' },
      } })
    },
  }
}

async function fits(page: Page) {
  expect(await page.evaluate(() => [document.documentElement, ...document.querySelectorAll<HTMLElement>('[role="dialog"], [role="alertdialog"], .bot-dialog-body')]
    .filter(node => node.scrollWidth > node.clientWidth + 1).map(node => node.className))).toEqual([])
}

for (const width of [360, 1280]) {
  test(`configures a Telegram bot, binds through a real /bind message and revokes it at ${width}px`, async ({ page }) => {
    test.setTimeout(150_000)
    await page.setViewportSize({ width, height: 800 })
    const telegram = await fakeTelegram()
    try {
      const write = (path: string) => `**/api/v1/${path}`
      let lost = 0
      // The first save commits on the server, then the browser loses the answer.
      await page.route(write('bots/telegram'), async route => {
        if (route.request().method() !== 'PUT' || lost++ > 0) return route.continue()
        const response = await route.fetch()
        expect(response.status()).toBe(200)
        await route.abort('failed')
      })
      await page.goto('/bots')
      await expect(page.getByRole('heading', { name: '机器人', exact: true })).toBeVisible()
      await expect(page.getByRole('tab', { name: 'Telegram', exact: true })).toHaveAttribute('aria-selected', 'true')
      await expect(page.getByRole('tab', { name: 'QQ 官方机器人', exact: true })).toBeEnabled()
      await page.locator('#bot-token').fill(telegram.token)
      await page.locator('#bot-api-base').fill(telegram.url)
      await page.locator('#bot-users').fill('7')
      await page.locator('#bot-chats').fill('10')
      await fits(page)
      await page.getByRole('button', { name: '保存配置', exact: true }).click()
      await expect(page.getByText('上次机器人操作结果尚未确认，请不要重复操作')).toBeVisible()
      await expect(page.getByRole('button', { name: '保存配置', exact: true })).toBeDisabled()
      // A reload must read the original receipt instead of writing again.
      await page.reload()
      await expect(page.getByText('上次机器人操作结果尚未确认，请不要重复操作')).toHaveCount(0)
      await expect(page.locator('#bot-token')).toHaveValue('')
      await expect(page.getByText('机器人 Token（已设置）')).toBeVisible()
      expect(lost).toBe(1)
      await expect(page.locator('#bot-api-base')).toHaveValue(telegram.url)
      await expect(page.locator('#bot-users')).toHaveValue('7')
      await expect(page.locator('#bot-chats')).toHaveValue('10')

      // Enabling starts the real poller against the local Bot API.
      await page.getByRole('switch', { name: '启用 Telegram', exact: true }).click()
      await expect.poll(async () => (await (await page.request.get('/api/v1/bots')).json()).data[0].runtime_state, { timeout: 20_000 }).toBe('running')

      // The identity check uses a real getMe call and is read back by its own job.
      const tested = page.waitForResponse(r => r.url().endsWith('/api/v1/bots/telegram/test') && r.request().method() === 'POST')
      await page.getByRole('button', { name: '检测身份', exact: true }).click()
      expect((await tested).status()).toBe(202)
      const findJob = async () => (await (await page.request.get('/api/v1/jobs?kind=bots.telegram.test&page=1&page_size=50')).json()).data.items[0]?.id as string | undefined
      await expect.poll(findJob, { timeout: 20_000 }).toBeTruthy()
      const jobID = (await findJob())!
      await expect.poll(async () => (await (await page.request.get(`/api/v1/jobs/${jobID}`)).json()).data.status, { timeout: 20_000 }).toBe('succeeded')
      await page.getByRole('button', { name: '刷新检测', exact: true }).click()
      await expect(page.getByRole('region', { name: '身份检测', exact: true })).toContainText('身份已确认')

      // A real /bind message from the bound chat completes the identity.
      const bindTrigger = page.getByRole('button', { name: '身份绑定', exact: true })
      await bindTrigger.click()
      const dialog = page.getByRole('dialog', { name: '身份绑定' })
      await expect(dialog).toBeVisible()
      await expect(page.locator('#app')).toHaveAttribute('inert', '')
      await expect(dialog.getByRole('button', { name: '关闭身份绑定', exact: true })).toBeFocused()
      await page.keyboard.press('Shift+Tab')
      await expect(dialog.getByRole('button', { name: '不知道 ID？生成自动识别绑定码', exact: true })).toBeFocused()
      await page.keyboard.press('Tab')
      await expect(dialog.getByRole('button', { name: '关闭身份绑定', exact: true })).toBeFocused()
      await page.keyboard.press('Escape')
      await expect(dialog).toHaveCount(0)
      await expect(bindTrigger).toBeFocused()
      await expect(page.locator('#app')).not.toHaveAttribute('inert', '')
      await bindTrigger.click()
      await expect(dialog).toBeVisible()
      await fits(page)
      await dialog.locator('#bot-bind-user').selectOption('7')
      await dialog.locator('#bot-bind-chat').selectOption('10')
      await dialog.getByRole('button', { name: '生成绑定码', exact: true }).click()
      const code = (await dialog.locator('.binding-code code').textContent())!.trim()
      expect(code).toMatch(/^\/bind [0-9a-f]{32}$/)
      await page.getByRole('button', { name: '关闭身份绑定', exact: true }).click()
      await expect(dialog).toHaveCount(0)
      telegram.push(code)
      await expect.poll(() => telegram.replies.length, { timeout: 30_000 }).toBeGreaterThan(0)
      expect(telegram.replies.join()).toContain('FLS Go identity bound.')
      await page.getByRole('button', { name: '刷新机器人', exact: true }).click()
      await page.getByRole('button', { name: '身份绑定', exact: true }).click()
      const bound = page.getByRole('dialog', { name: '身份绑定' })
      await expect(bound).toContainText('7 · 10')
      await fits(page)

      // Revoking is a confirmed, receipt-backed delete of that exact binding.
      await bound.getByRole('button', { name: '撤销绑定 7', exact: true }).click()
      const confirm = page.getByRole('alertdialog', { name: '撤销机器人身份' })
      await expect(confirm).toContainText('7 · 10')
      await confirm.getByRole('button', { name: '确认撤销', exact: true }).click()
      await expect(bound).toContainText('暂无身份绑定')
      await expect(bound).not.toContainText('7 · 10')
      await page.getByRole('button', { name: '关闭身份绑定', exact: true }).click()

      // The token and the binding code never reach browser storage.
      const stored = await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]))
      expect(stored).not.toContain(telegram.token)
      expect(stored).not.toContain(code.slice('/bind '.length))
      expect(telegram.polls()).toBeGreaterThan(0)
      await fits(page)
    } finally {
      await telegram.close()
    }
  })
}
