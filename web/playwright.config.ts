import { defineConfig } from '@playwright/test'

const chromiumExecutable = process.env.FLS_GO_PLAYWRIGHT_CHROMIUM
const workers = Number(process.env.FLS_GO_E2E_WORKERS ?? 2)

process.env.FLS_GO_E2E_USERNAME ??= 'admin'
process.env.FLS_GO_E2E_PASSWORD ??= 'synthetic-browser-credential'

export default defineConfig({
  testDir: '../tests/web/e2e',
  timeout: 120000,
  retries: 0,
  fullyParallel: true,
  workers,
  globalSetup: '../tests/web/e2e/global-setup.ts',
  globalTeardown: '../tests/web/e2e/global-teardown.ts',
  use: { browserName: 'chromium', ...(chromiumExecutable ? { launchOptions: { executablePath: chromiumExecutable } } : {}) },
  reporter: 'list',
  outputDir: process.env.CI ? 'test-results' : '../doc/verification/browser',
  projects: [
    { name: '360x800', use: { viewport: { width: 360, height: 800 } } },
  ],
})
