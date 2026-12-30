import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath } from 'node:url'

export default defineConfig({
  resolve: { dedupe: ['vue', 'pinia', 'vue-router', 'vitest'] },
  plugins: [vue(), {
    name: 'build-identity',
    generateBundle() {
      this.emitFile({ type: 'asset', fileName: 'build.json', source: JSON.stringify({ version: process.env.VITE_APP_VERSION ?? '0.1.1-dev.0', commit: process.env.VITE_APP_COMMIT ?? 'uncommitted', node: process.versions.node, npm: process.env.npm_config_user_agent?.match(/^npm\/(\S+)/)?.[1] ?? null }) + '\n' })
    },
  }],
  build: { sourcemap: false },
  server: { fs: { allow: [fileURLToPath(new URL('.', import.meta.url)), fileURLToPath(new URL('../tests/web', import.meta.url))] }, proxy: { '/api': 'http://127.0.0.1:5700' } },
  test: { environment: 'jsdom', setupFiles: ['../tests/web/unit/setup.ts'], include: ['../tests/web/unit/**/*.test.ts'], restoreMocks: true },
})
