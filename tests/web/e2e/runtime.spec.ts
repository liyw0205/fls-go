import { writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { expect, test } from './fixtures'
import { viewportMatrix } from './viewports'

test('shows server access and Windows-only script limits at desktop and phone widths', async ({ page, e2eServer }) => {
  test.skip(process.platform === 'win32', 'Exercises Windows-only compatibility on a non-Windows server')
  writeFileSync(join(e2eServer.dataDir, 'runtime', 'scripts', 'existing.ps1'), 'Write-Output "example"\n')
  for (const viewport of viewportMatrix) {
    await page.setViewportSize(viewport)
    await page.goto('/settings')
    const access = page.getByRole('region', { name: '面板访问范围' })
    await expect(access).toContainText('仅本机')
    await expect(access).toContainText(`端口 ${new URL(e2eServer.baseURL).port}`)
    const powershell = page.getByRole('checkbox', { name: '.ps1', exact: true })
    await expect(powershell).toBeDisabled()
    await expect(powershell).toHaveAccessibleDescription(/Windows/)
    await expect(page.getByRole('checkbox', { name: '.py', exact: true })).toBeEnabled()
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)

    await page.goto('/scripts')
    await page.getByRole('link', { name: 'existing.ps1', exact: true }).click()
    await expect(page.getByText(/仍可以查看和编辑这个文件/)).toBeVisible()
    await expect(page.getByRole('textbox', { name: '脚本文本' })).toBeEditable()
    await page.getByRole('button', { name: '关闭脚本操作' }).click()
    await page.getByRole('button', { name: '更多脚本操作 existing.ps1' }).click()
    await page.getByRole('button', { name: '调试', exact: true }).click()
    const start = page.getByRole('button', { name: '启动', exact: true })
    await expect(start).toBeDisabled()
    await expect(start).toHaveAccessibleDescription(/Windows/)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  }
})
