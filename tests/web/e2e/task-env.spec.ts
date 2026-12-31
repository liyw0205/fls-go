import { randomBytes } from 'node:crypto'
import type { Page } from '@playwright/test'
import { expect, test } from './fixtures'
import { viewportMatrix } from './viewports'

// 任务环境变量的端到端闭环：界面里改的键值必须真的进入执行环境，
// 而且没有改动时不能被无关保存清掉（值是只写不回显的）。
async function csrf(page: Page): Promise<string> {
  const session = await page.request.get('/api/v1/auth/session')
  expect(session.status()).toBe(200)
  return (await session.json()).data.csrf_token as string
}

const headers = (baseURL: string, token: string) => ({ Origin: baseURL, 'X-CSRF-Token': token, 'X-Request-ID': randomBytes(16).toString('hex'), 'Idempotency-Key': randomBytes(16).toString('hex') })

async function createTask(page: Page, baseURL: string, token: string, command: string, env: Record<string, string>) {
  const name = `E2E 变量 ${randomBytes(5).toString('hex')}`
  const response = await page.request.post('/api/v1/tasks', {
    headers: headers(baseURL, token),
    data: { name, remark: '', command, cron: '', config_path: null, collection_id: null, proxy_id: null,
      enabled: true, pinned: false, env, notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 5 } },
  })
  expect(response.status()).toBe(201)
  return { name, task: (await response.json()).data.result.task as { id: string; revision: number } }
}

async function runOnce(page: Page, baseURL: string, token: string, id: string) {
  const revision = (await (await page.request.get(`/api/v1/tasks/${id}`)).json()).data.revision as number
  const response = await page.request.post(`/api/v1/tasks/${id}/runs`, { headers: headers(baseURL, token), data: { revision } })
  expect(response.status()).toBe(202)
  const requestID = (await response.json()).request_id as string
  const receipt = await page.request.get(`/api/v1/operations/by-request/${requestID}`)
  expect(receipt.status()).toBe(200)
  const runID = (await receipt.json()).data.resource_id as string
  await expect.poll(async () => {
    const detail = await page.request.get(`/api/v1/runs/${runID}`)
    if (detail.status() !== 200) return `http ${detail.status()} ${(await detail.text()).slice(0, 80)}`
    return ((await detail.json()).data ?? {}).status
  }, { timeout: 60_000 }).toBe('success')
  const run = (await (await page.request.get(`/api/v1/runs/${runID}`)).json()).data
  const log = await page.request.get(`/api/v1/logs/${run.log_id}/download`)
  expect(log.status()).toBe(200)
  return log.text()
}

async function updateViaForm(page: Page, id: string, edit: () => Promise<void>) {
  await page.goto(`/tasks/${id}/edit`)
  await expect(page.getByRole('heading', { name: '编辑任务', exact: true })).toBeVisible()
  await expect(page.locator('#task-command')).toBeEditable()
  await edit()
  await page.getByRole('button', { name: /保存/ }).first().click()
  await expect(page.getByText('已保存，定时计划尚未生效').first()).toBeVisible()
}

test('keeps untouched variables and applies edited ones to the real execution', async ({ page, baseURL }, info) => {
  test.info().annotations.push({ type: 'covers', description: info.project?.name ?? 'task environment variables' })
  const token = await csrf(page)
  const marker = randomBytes(5).toString('hex')
  const keepKey = `E2E_KEEP_${marker}`, dropKey = `E2E_DROP_${marker}`, addedKey = `E2E_ADDED_${marker}`
  const command = `printf 'keep=[%s] drop=[%s] added=[%s]\\n' "$${keepKey}" "$${dropKey}" "$${addedKey}"`
  const { task } = await createTask(page, baseURL!, token, command, { [keepKey]: `first-${marker}`, [dropKey]: `gone-${marker}` })
  expect((await (await page.request.get(`/api/v1/tasks/${task.id}`)).json()).data.env_set).toEqual({ [keepKey]: true, [dropKey]: true })

  // 原始值确实注入执行环境。
  expect(await runOnce(page, baseURL!, token, task.id)).toContain(`keep=[first-${marker}] drop=[gone-${marker}] added=[]`)

  // 只改备注的保存不得把只写变量清空，请求体里也不应出现 env 字段。
  const bodies: Record<string, unknown>[] = []
  page.on('request', request => { if (request.method() === 'PUT' && new URL(request.url()).pathname === `/api/v1/tasks/${task.id}`) bodies.push(request.postDataJSON() as Record<string, unknown>) })
  await updateViaForm(page, task.id, async () => {
    await expect(page.locator('.task-env')).toContainText(keepKey)
    await expect(page.locator('.task-env')).not.toContainText(`first-${marker}`)
    await page.locator('#task-remark').fill(`仅备注 ${marker}`)
  })
  expect(bodies.length).toBe(1)
  expect(bodies[0]).not.toHaveProperty('env')
  expect((await (await page.request.get(`/api/v1/tasks/${task.id}`)).json()).data.env_set).toEqual({ [keepKey]: true, [dropKey]: true })
  expect(await runOnce(page, baseURL!, token, task.id)).toContain(`keep=[first-${marker}] drop=[gone-${marker}]`)

  // 覆盖一个键、删除另一个键、再新增一个键，三件事都要真正生效。
  await updateViaForm(page, task.id, async () => {
    await page.getByLabel(`覆盖环境变量 ${keepKey} 的值`).fill(`second-${marker}`)
    await page.getByRole('button', { name: `删除环境变量 ${dropKey}` }).click()
    await page.getByRole('button', { name: '添加变量' }).click()
    await page.getByLabel('新环境变量名').fill(addedKey)
    await page.getByLabel('新环境变量的值').fill(`fresh-${marker}`)
    await expect(page.locator('.task-env-count')).toContainText('2 / 200 项')
  })
  expect((await (await page.request.get(`/api/v1/tasks/${task.id}`)).json()).data.env_set).toEqual({ [keepKey]: true, [addedKey]: true })
  const output = await runOnce(page, baseURL!, token, task.id)
  expect(output).toContain(`keep=[second-${marker}] drop=[] added=[fresh-${marker}]`)
})

test('the task editor navigates by sections and opens pickers as overlays', async ({ page, baseURL }) => {
  const token = await csrf(page)
  const { task } = await createTask(page, baseURL!, token, 'printf env-less', {})
  await page.goto(`/tasks/${task.id}/edit`)
  await expect(page.getByRole('heading', { name: '编辑任务', exact: true })).toBeVisible()

  // 编辑页不再提供“新建任务”跳转。
  await expect(page.locator('.form-title-row').getByRole('link', { name: '新建任务' })).toHaveCount(0)

  // 分区导航：点击后滚动到对应分区并高亮。
  const nav = page.locator('.form-nav')
  await expect(nav.getByRole('button', { name: '代理与环境变量', exact: true })).toBeVisible()
  await nav.getByRole('button', { name: '代理与环境变量', exact: true }).click()
  await expect(page.locator('#task-section-runtime .task-env')).toBeInViewport()
  await expect(nav.getByRole('button', { name: '代理与环境变量', exact: true })).toHaveClass(/active/)

  // 代理与通知选择改为浮窗：卡片内不再内联撑开列表。
  await expect(page.locator('#task-section-runtime .picker-content')).toHaveCount(0)
  await page.locator('.proxy-picker .picker-trigger').click()
  const proxyDialog = page.getByRole('dialog', { name: '选择代理' })
  await expect(proxyDialog).toBeVisible()
  await expect(proxyDialog.getByText('没有符合条件的代理')).toBeVisible()
  await proxyDialog.getByRole('button', { name: '关闭选择代理' }).click()
  await expect(proxyDialog).toHaveCount(0)

  await page.getByRole('radio', { name: '自定义渠道' }).check()
  await expect(page.locator('.notification-picker .channel-choice .picker-trigger')).toBeVisible()
  await page.locator('.notification-picker .channel-choice .picker-trigger').click()
  const channelDialog = page.getByRole('dialog', { name: '选择通知渠道' })
  await expect(channelDialog).toBeVisible()
  await channelDialog.getByRole('button', { name: '关闭选择通知渠道' }).click()

  // 任何分区都不允许把页面撑出横向滚动。
  for (const viewport of viewportMatrix) {
    await page.setViewportSize(viewport)
    for (const section of ['basic', 'command', 'schedule', 'runtime', 'notify', 'advanced', 'webhook']) {
      await page.locator(`#task-section-${section}`).scrollIntoViewIfNeeded().catch(() => undefined)
      await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), { message: `${viewport.width}px: section ${section} must not overflow` }).toBe(true)
    }
  }
  await page.setViewportSize({ width: 360, height: 800 })

  // 布局顺序：启用/置顶就在基本信息分区，不用往下翻找。
  await page.locator('.form-nav').getByRole('button', { name: '基本信息', exact: true }).click()
  const order = await page.locator('#task-section-basic :is(#task-name, #task-remark, .toggle-fields)').evaluateAll(nodes => nodes.map(node => node.classList.contains('toggle-fields') ? 'toggles' : node.id))
  expect(order).toEqual(['task-name', 'task-remark', 'toggles'])
})

test('the environment editor blocks an invalid variable name before any write', async ({ page, baseURL }) => {
  const token = await csrf(page)
  const { task } = await createTask(page, baseURL!, token, 'printf reject-me', {})
  let writes = 0
  page.on('request', request => { if (request.method() === 'PUT' && new URL(request.url()).pathname === `/api/v1/tasks/${task.id}`) writes++ })
  await page.goto(`/tasks/${task.id}/edit`)
  await page.getByRole('button', { name: '添加变量' }).click()
  await page.getByLabel('新环境变量名').fill('9 无效')
  await page.getByLabel('新环境变量的值').fill('x')
  await page.getByRole('button', { name: /保存/ }).first().click()
  await expect(page.locator('.task-env-error')).toContainText('只能使用字母、数字和下划线')
  expect(writes).toBe(0)
})
