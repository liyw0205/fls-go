import { readFileSync } from 'node:fs'
import type { FullConfig } from '@playwright/test'

export default async function globalSetup(config: FullConfig) {
  const baseURL = config.projects[0]?.use.baseURL
  const dataDir = process.env.FLS_GO_E2E_DATA_DIR
  const adminToken = process.env.FLS_GO_E2E_ADMIN_TOKEN
  if (typeof baseURL !== 'string' || !dataDir || !adminToken) throw new Error('Isolated browser test configuration is incomplete')
  const bootstrap = readFileSync(`${dataDir}/runtime/secrets/bootstrap.token`, 'utf8').trim()
  const response = await fetch(`${baseURL}/api/v1/auth/setup`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Origin: baseURL },
    body: JSON.stringify({ bootstrap_token: bootstrap, admin_token: adminToken }),
  })
  if (response.status !== 201) throw new Error(`Isolated browser authentication setup failed (${response.status})`)
}
