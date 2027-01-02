import { execFileSync } from 'node:child_process'
import { mkdirSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import type { Page } from '@playwright/test'
import { expect, test } from './fixtures'

function makeRepository(root: string) {
  const cwd = join(root, 'offline-repository')
  mkdirSync(cwd)
  const git = (...args: string[]) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim()
  git('init', '-q', '-b', 'main')
  writeFileSync(join(cwd, 'helper.py'), 'def helper(): return 123\n')
  writeFileSync(join(cwd, 'ignored.py'), 'print(0)\n')
  function publish(hour: number) {
    writeFileSync(join(cwd, 'daily.py'), `# name: Daily report\n# cron: 0 ${hour} * * *\nprint(${hour})\n`)
    git('add', '.')
    git('-c', 'user.name=Local fixture', '-c', 'user.email=local@example.invalid', 'commit', '--no-gpg-sign', '-qm', `schedule ${hour}`)
    return git('rev-parse', 'HEAD')
  }
  return { url: pathToFileURL(cwd).href, publish }
}

async function fits(page: Page) {
  expect(await page.evaluate(() => [document.documentElement, ...document.querySelectorAll<HTMLElement>('[role="dialog"], [role="alertdialog"], .dialog-body, .sync-history, .subscription-list')]
    .filter(node => node.scrollWidth > node.clientWidth + 1).map(node => node.className))).toEqual([])
}

for (const width of [360, 1280]) {
  test(`subscription editor, sync, lost receipt and retained tasks at ${width}px`, async ({ page, e2eServer }) => {
    test.setTimeout(90_000)
    await page.setViewportSize({ width, height: 800 })
    const repo = makeRepository(e2eServer.dataDir)
    const originalHead = repo.publish(8)
    const name = `日报-${'x'.repeat(90)}`
    const button = (name: string) => page.getByRole('button', { name, exact: true })
    const dialog = page.getByRole('dialog')
    const history = page.getByRole('region', { name: `同步历史 · ${name}` })
    await page.goto('/subscriptions')
    await expect(page.getByText(/还没有订阅/)).toBeVisible()
    await button('新建订阅').click()
    await expect(page.locator('#app')).toHaveAttribute('inert', '')
    await expect(dialog.getByRole('button', { name: '关闭' })).toBeFocused()
    await page.keyboard.press('Shift+Tab')
    await expect(button('保存')).toBeFocused()
    if (width === 360) await expect.poll(() => dialog.locator('.dialog-body').evaluate(el => el.scrollTop)).toBeGreaterThan(0)
    await page.keyboard.press('Tab')
    await expect(button('关闭')).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(button('新建订阅')).toBeFocused()
    await button('新建订阅').click()
    await dialog.getByLabel('名称', { exact: true }).fill('日报')
    await dialog.getByLabel('仓库地址').fill(repo.url)
    await dialog.getByLabel('目标目录').fill('reports')
    await dialog.getByLabel('黑名单').fill('ignored')
    await dialog.getByLabel('依赖文件').fill('^helper\\.py$')
    await dialog.getByLabel('新建任务默认启用').uncheck()
    await fits(page)
    await button('保存').click()
    await button('编辑订阅 日报').click()
    await expect(dialog.getByLabel('依赖文件')).toHaveValue('^helper\\.py$')
    await dialog.getByLabel('名称', { exact: true }).fill(name)
    await dialog.getByLabel('分支 / 引用').fill('main')
    await dialog.getByLabel('备注').fill('r'.repeat(160))
    await button('保存').click()
    await expect(page.getByRole('heading', { name, exact: true })).toBeVisible()
    await button('同步历史').click()
    await expect(history).toContainText('暂无同步记录')
    await fits(page)

    let writes = 0
    let syncRequest = ''
    let queries = 0
    let committed = false
    let prematureRead = false
    page.on('request', request => {
      if (request.method() === 'POST' && request.url().endsWith('/sync')) {
        writes++
        if (writes === 1) syncRequest = request.headers()['x-request-id']!
      }
      if (syncRequest && request.url().endsWith(`/operations/by-request/${syncRequest}`)) {
        queries++
        if (!committed) prematureRead = true
      }
    })
    await page.route('**/api/v1/subscriptions/*/sync', async route => {
      const response = await route.fetch()
      expect(response.status()).toBe(202)
      committed = true
      await route.abort('failed')
    }, { times: 1 })
    await button('立即同步').click()
    await expect.poll(() => queries).toBeGreaterThan(0)
    await expect(history).toContainText('新增 1', { timeout: 20_000 })
    await expect(history).toContainText('过滤 1，依赖文件 1')
    await history.getByText('同步明细').click()
    await expect(history).toContainText(originalHead)
    await expect(history).toContainText('helper.py')
    await expect(history).toContainText('ignored')
    await expect(history.getByRole('link', { name: '查看原请求' })).toHaveAttribute('href', `/operations?request_id=${syncRequest}`)
    await fits(page)
    expect(prematureRead).toBe(false)
    await page.reload()
    await button('同步历史').click()
    await expect(history).toContainText('新增 1')
    expect(writes).toBe(1)
    await button('托管任务').click()
    const task = dialog.getByRole('link', { name: 'Daily report' })
    await expect(task).toBeVisible()
    await expect(dialog.getByRole('link')).toHaveCount(1)
    const taskURL = await task.getAttribute('href')
    expect(taskURL).toMatch(/^\/tasks\/task_[0-9a-f]{32}\/edit$/)
    await expect(dialog).toContainText('0 8 * * *')
    await expect(dialog).not.toContainText('helper.py')
    await expect(dialog).not.toContainText('ignored.py')
    await page.keyboard.press('Shift+Tab')
    await expect(task).toBeFocused()
    await page.keyboard.press('Tab')
    await expect(button('关闭')).toBeFocused()
    await fits(page)
    await page.keyboard.press('Escape')
    await expect(button('托管任务')).toBeFocused()

    const updatedHead = repo.publish(9)
    await button('立即同步').click()
    await expect(history).toContainText('更新 1', { timeout: 20_000 })
    await history.getByText('同步明细').first().click()
    await expect(history.getByRole('listitem').first()).toContainText(updatedHead)
    await button('托管任务').click()
    await expect(task).toHaveAttribute('href', taskURL!)
    await expect(dialog).toContainText('0 9 * * *')
    await page.keyboard.press('Escape')
    await button(`删除订阅 ${name}`).click()
    const confirm = page.getByRole('alertdialog')
    await expect(confirm).toContainText('任务会保留')
    await fits(page)
    await page.keyboard.press('Escape')
    await expect(button(`删除订阅 ${name}`)).toBeFocused()
    await button(`删除订阅 ${name}`).click()
    await confirm.getByRole('button', { name: '删除订阅' }).click()
    await expect(page.getByText(/还没有订阅/)).toBeVisible()
    expect(writes).toBe(2)
    await page.goto(taskURL!)
    await expect(page.getByRole('textbox', { name: '任务名称' })).toHaveValue('Daily report')
    await fits(page)
  })

  test(`separates scheduled failures from a cancellable manual sync at ${width}px`, async ({ page, e2eServer }) => {
    test.setTimeout(90_000)
    await page.setViewportSize({ width, height: 800 })
    // Hold the loopback Git endpoint open until cancellation stops the real clone.
    const server = createServer(() => {})
    await new Promise<void>((resolve, reject) => server.once('error', reject).listen(0, '127.0.0.1', resolve))
    try {
      const address = server.address()
      if (!address || typeof address === 'string') throw new Error('Missing loopback fixture port')
      const create = async (name: string, url: string, cron: string) => {
        await page.getByRole('button', { name: '新建订阅' }).click()
        const form = page.getByRole('dialog')
        await form.getByLabel('名称', { exact: true }).fill(name)
        await form.getByLabel('仓库地址').fill(url)
        await form.getByLabel('目标目录').fill(name)
        await form.getByLabel('定时规则').fill(cron)
        await form.getByRole('button', { name: '保存' }).click()
        await expect(page.getByRole('heading', { name, exact: true })).toBeVisible()
      }
      const row = (name: string) => page.getByRole('listitem').filter({ has: page.getByRole('heading', { name, exact: true }) })
      const history = (name: string) => page.getByRole('region', { name: `同步历史 · ${name}` })
      await page.goto('/subscriptions')
      await create('missing', pathToFileURL(join(e2eServer.dataDir, 'missing.git')).href, '*/2 * * * * *')
      await create('manual', `http://127.0.0.1:${address.port}/slow.git`, '')
      await row('manual').getByRole('button', { name: '立即同步' }).click()
      await expect(history('manual')).toContainText('正在拉取仓库', { timeout: 20_000 })
      await expect(row('manual').getByRole('button', { name: '立即同步' })).toBeDisabled()
      await page.reload()
      await row('manual').getByRole('button', { name: '同步历史' }).click()
      await expect(history('manual')).toContainText('手动同步')
      await expect(history('manual')).not.toContainText('定时同步')
      await history('manual').getByRole('link', { name: /查看原请求/ }).click()
      await expect(page).toHaveURL(/\/operations\?request_id=[a-f0-9]{32}$/)
      await page.getByRole('button', { name: '取消后台任务', exact: true }).click()
      await page.getByRole('alertdialog').getByRole('button', { name: '确认取消', exact: true }).click()
      await expect(page.getByText('已取消', { exact: true }).first()).toBeVisible({ timeout: 20_000 })
      await page.goto('/subscriptions')
      await row('manual').getByRole('button', { name: '同步历史' }).click()
      await expect(history('manual')).toContainText('已取消')
      await row('missing').getByRole('button', { name: '同步历史' }).click()
      await expect(history('manual')).toHaveCount(0)
      await expect(async () => {
        await history('missing').getByRole('button', { name: '刷新同步历史' }).click()
        await expect(history('missing')).toContainText('已失败', { timeout: 1500 })
      }).toPass({ timeout: 20_000 })
      await expect(history('missing')).toContainText('定时同步')
      await expect(history('missing')).toContainText('git clone 失败')
      await expect(history('missing')).not.toContainText('手动同步')
      await expect(history('missing').getByRole('link')).toHaveCount(0)
      await fits(page)
    } finally {
      server.closeAllConnections()
      server.close()
    }
  })
}
