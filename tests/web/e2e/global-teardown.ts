import { rmSync } from 'node:fs'
import { e2eBinaryPath } from './fixtures'

export default async function globalTeardown() {
  if (!process.env.FLS_GO_E2E_BINARY) rmSync(e2eBinaryPath(), { force: true })
}
