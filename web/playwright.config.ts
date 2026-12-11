import { defineConfig } from '@playwright/test'
import { resolve } from 'node:path'

const baseURL = 'http://127.0.0.1:15700'
const chromiumExecutable = process.env.FLS_GO_PLAYWRIGHT_CHROMIUM
const dataDir = process.env.FLS_GO_E2E_DATA_DIR ?? resolve('../doc/verification/G05', `playwright-${process.pid}`)
process.env.FLS_GO_E2E_DATA_DIR = dataDir
process.env.FLS_GO_E2E_USERNAME = 'admin'
process.env.FLS_GO_E2E_PASSWORD = 'synthetic-browser-credential'

export default defineConfig({
  testDir: './e2e',
  timeout: 120000,
  retries: 0,
  fullyParallel: false,
  workers: 1,
  globalSetup: './e2e/global-setup.ts',
  use: { baseURL, browserName: 'chromium', ...(chromiumExecutable ? { launchOptions: { executablePath: chromiumExecutable } } : {}) },
  reporter: 'list',
  outputDir: process.env.CI ? 'test-results' : '../doc/verification/browser',
  webServer: {
    command: 'node ../packaging/dev-server.mjs',
    url: `${baseURL}/healthz`,
    reuseExistingServer: false,
    timeout: 120000,
    env: { ...process.env, FLS_GO_TEST_DATA_DIR: dataDir },
  },
  projects: [
    { name: '360x800', use: { viewport: { width: 360, height: 800 } } },
    { name: '390x844', use: { viewport: { width: 390, height: 844 } } },
    { name: '430x932', use: { viewport: { width: 430, height: 932 } } },
    { name: '1024x768', use: { viewport: { width: 1024, height: 768 } } },
    { name: '1280x800', use: { viewport: { width: 1280, height: 800 } } },
    { name: '1440x900', use: { viewport: { width: 1440, height: 900 } } },
  ],
})
