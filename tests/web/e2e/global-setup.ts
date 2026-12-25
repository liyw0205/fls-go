import { spawnSync } from 'node:child_process'
import { resolve } from 'node:path'
import { e2eBinaryPath, e2eDataRoot } from './fixtures'

const repoRoot = resolve(__dirname, '../../..')

export default async function globalSetup() {
  process.env.FLS_GO_E2E_USERNAME ??= 'admin'
  process.env.FLS_GO_E2E_PASSWORD ??= 'synthetic-browser-credential'
  const binary = e2eBinaryPath()
  const build = spawnSync(process.env.GO || 'go', ['build', '-trimpath', '-o', binary, './cmd/fls-go'], {
    cwd: repoRoot,
    stdio: 'inherit',
    env: { ...process.env },
  })
  if (build.status !== 0) throw new Error('Failed to build shared e2e fls-go binary')
  e2eDataRoot()
}
