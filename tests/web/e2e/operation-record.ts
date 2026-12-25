import { expect, type Page } from '@playwright/test'

export async function openSavedOperation(page: Page, requestID: string) {
  expect(requestID).toMatch(/^[0-9a-f]{32}$/)
  await page.goto('/settings')
  await page.getByRole('link', { name: '查看操作记录', exact: true }).click()
  const saved = page.getByRole('region', { name: '本机操作记录', exact: true })
  await saved.getByRole('button').filter({ hasText: requestID }).click()
  return page.getByRole('region', { name: '操作记录', exact: true })
}
