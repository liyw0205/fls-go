import type { FullConfig } from '@playwright/test'

export default async function globalSetup(config: FullConfig) {
  const baseURL = config.projects[0]?.use.baseURL
  const username = process.env.FLS_GO_E2E_USERNAME
  const password = process.env.FLS_GO_E2E_PASSWORD
  if (typeof baseURL !== 'string' || !username || !password) throw new Error('Isolated browser test configuration is incomplete')
  const response = await fetch(`${baseURL}/api/v1/auth/setup`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Origin: baseURL },
    body: JSON.stringify({ username, password }),
  })
  if (response.status !== 201) throw new Error(`Isolated browser authentication setup failed (${response.status})`)
}
