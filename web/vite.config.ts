import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [vue(), tailwindcss()],
  build: {
    target: 'es2022',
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
