import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue(), {
    name: 'build-identity',
    generateBundle() {
      this.emitFile({ type: 'asset', fileName: 'build.json', source: JSON.stringify({ version: process.env.VITE_APP_VERSION ?? '0.1.0-dev.0', commit: process.env.VITE_APP_COMMIT ?? 'uncommitted', node: process.versions.node, npm: process.env.npm_config_user_agent?.match(/^npm\/(\S+)/)?.[1] ?? null }) + '\n' })
    },
  }],
  build: { sourcemap: false },
  server: { proxy: { '/api': 'http://127.0.0.1:5700' } },
  test: { environment: 'jsdom', include: ['src/**/*.test.ts'], restoreMocks: true },
})
