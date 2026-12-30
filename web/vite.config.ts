// SPDX-License-Identifier: GPL-3.0-or-later
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'

function resolveAppVersion(): string {
  const fromEnv = (process.env.VITE_APP_VERSION || '').trim()
  if (fromEnv) {
    return fromEnv.replace(/[^A-Za-z0-9._-]/g, '')
  }
  try {
    const mk = readFileSync(resolve(__dirname, '../Makefile'), 'utf8')
    const m = mk.match(/^VERSION\s*\?=\s*([^\s#]+)/m)
    if (m?.[1]) {
      return m[1].trim().replace(/[^A-Za-z0-9._-]/g, '')
    }
  } catch {
    // Fallback when building outside repo layout
  }
  return 'dev'
}

const appVersion = resolveAppVersion()
const buildStamp = Date.now().toString(36)

function puqnasBuildMetaPlugin(): Plugin {
  return {
    name: 'puqnas-build-meta',
    transformIndexHtml(html) {
      return html.replace(
        '</head>',
        `    <meta name="puqnas-ui-version" content="${appVersion}" />\n    <meta name="puqnas-build-id" content="${appVersion}-${buildStamp}" />\n  </head>`,
      )
    },
  }
}

export default defineConfig({
  plugins: [vue(), tailwindcss(), puqnasBuildMetaPlugin()],
  define: {
    __PUQNAS_UI_VERSION__: JSON.stringify(appVersion),
    __PUQNAS_BUILD_STAMP__: JSON.stringify(buildStamp),
  },
  build: {
    target: 'es2022',
    rollupOptions: {
      output: {
        entryFileNames: `assets/[name]-v${appVersion}-${buildStamp}-[hash].js`,
        chunkFileNames: `assets/[name]-v${appVersion}-${buildStamp}-[hash].js`,
        assetFileNames: `assets/[name]-v${appVersion}-${buildStamp}-[hash].[ext]`,
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:3035',
        changeOrigin: true,
      },
      '/healthz': {
        target: 'http://127.0.0.1:3035',
        changeOrigin: true,
      },
    },
  },
})
