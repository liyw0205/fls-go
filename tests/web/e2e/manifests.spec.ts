import { execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmdirSync, unlinkSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { e2eDataRoot, expect, test } from './fixtures'

// Only the child panel in this spec inherits the offline installer. No package
// registry, host interpreter, or global Python environment is modified.
const previous = process.env.FLS_PYTHON
let tools: string
test.beforeAll(() => {
  tools = mkdtempSync(join(e2eDataRoot(), 'manifest-tools-'))
  const python = join(tools, 'python-fixture')
  writeFileSync(python, `#!/bin/sh
set -eu
case "$*" in
  --version) echo 'Python 3.12.0'; exit 0 ;;
  *demo==1) echo 'demo==1' >> fixture-calls; test -f retry || { touch retry; exit 8; } ;;
  *demo==2) echo 'demo==2' >> fixture-calls; exec sleep 30 ;;
  *) exit 9 ;;
esac
`, { mode: 0o700 })
  process.env.FLS_PYTHON = python
})
test.afterAll(() => {
  if (previous === undefined) delete process.env.FLS_PYTHON
  else process.env.FLS_PYTHON = previous
  if (tools) {
    unlinkSync(join(tools, 'python-fixture'))
    rmdirSync(tools)
  }
})

for (const width of [360, 1280]) {
  test(`manifest review, retry, deduplication and cancellation at ${width}px`, async ({ page, e2eServer }) => {
    test.setTimeout(90_000)
    const cwd = join(e2eServer.dataDir, 'manifest-source')
    mkdirSync(join(cwd, 'scripts'), { recursive: true })
    const git = (...args: string[]) => execFileSync('git', args, { cwd })
    git('init', '-q', '-b', 'main')
    const publish = (version: number) => {
      writeFileSync(join(cwd, 'requirements.txt'), `demo==${version}\n`)
      writeFileSync(join(cwd, 'scripts', 'package.json'), JSON.stringify({ dependencies: { ['long-' + 'a'.repeat(120)]: '^1.0.0' }, scripts: { install: 'exit 7' } }))
      git('add', '.')
      git('-c', 'user.name=Local fixture', '-c', 'user.email=local@example.invalid', 'commit', '--no-gpg-sign', '-qm', `manifest ${version}`)
    }
    publish(1)
    const calls = join(e2eServer.dataDir, 'runtime', 'fixture-calls')
    const button = (name: string) => page.getByRole('button', { name, exact: true })
    const dialog = page.getByRole('dialog')
    const python = dialog.getByRole('article', { name: 'requirements.txt' })
    const node = dialog.getByRole('article', { name: 'scripts/package.json' })
    const fits = async () => expect(await dialog.evaluate(el => [el, ...el.querySelectorAll('.dialog-body, article, code')]
      .every(item => item.scrollWidth <= item.clientWidth + 1))).toBe(true)
    await page.setViewportSize({ width, height: 800 })
    await page.goto('/subscriptions')
    await button('新建订阅').click()
    await dialog.getByLabel('名称', { exact: true }).fill('Offline')
    await dialog.getByLabel('仓库地址').fill(pathToFileURL(cwd).href)
    await dialog.getByLabel('目标目录').fill('offline')
    await button('保存').click()
    await button('依赖清单').click()
    await expect(dialog).toContainText('同步后会在仓库根目录')
    await page.keyboard.press('Escape')
    await expect(button('依赖清单')).toBeFocused()
    await button('立即同步').click()
    await expect(button('立即同步')).toBeEnabled({ timeout: 20_000 })
    await button('依赖清单').click()
    await expect(python).toBeVisible()
    await node.getByRole('button', { name: '安装依赖' }).click()
    await expect(node).toContainText('禁用安装脚本')
    await fits()
    await node.getByRole('button', { name: '取消', exact: true }).click()
    await python.getByRole('button', { name: '安装依赖' }).click()
    await expect(python).toContainText('demo==1')
    expect(existsSync(calls)).toBe(false)
    await button('确认安装').click()
    await button('重试安装').click({ timeout: 15_000 })
    await button('确认安装').click()
    await expect(python).toContainText('此版本已安装', { timeout: 15_000 })
    await expect(python.getByRole('button', { name: '安装依赖' })).toHaveCount(0)
    await page.reload()
    await button('依赖清单').click()
    await expect(python).toContainText('此版本已安装')
    await page.keyboard.press('Escape')
    publish(2)
    await button('立即同步').click()
    await expect(button('立即同步')).toBeEnabled({ timeout: 20_000 })
    await button('依赖清单').click()
    await expect(python).toContainText('上次安装后有变更')
    await python.getByRole('button', { name: '安装依赖' }).click()
    await button('确认安装').click()
    await expect(python).toContainText('正在安装依赖', { timeout: 15_000 })
    await fits()
    await button('取消安装').click()
    await expect(python).toContainText('安装中止', { timeout: 15_000 })
    await expect(button('重试安装')).toBeVisible()
    expect(readFileSync(calls, 'utf8')).toBe('demo==1\ndemo==1\ndemo==2\n')
  })
}
