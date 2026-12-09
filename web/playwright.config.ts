import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: './e2e',
  retries: 0,
  use: { baseURL: process.env.FLS_GO_TEST_URL ?? 'http://127.0.0.1:15700', browserName: 'chromium' },
  reporter: 'list',
  outputDir: process.env.CI ? 'test-results' : '../doc/verification/browser',
  webServer: process.env.FLS_GO_TEST_URL ? undefined : {
    command: 'node ../packaging/dev-server.mjs',
    url: 'http://127.0.0.1:15700/healthz',
    reuseExistingServer: false,
    timeout: 120000,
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
