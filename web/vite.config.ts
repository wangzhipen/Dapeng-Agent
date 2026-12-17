import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// 开发时把 /api 和 /mock 代理到 Go 服务（默认 127.0.0.1:8080）
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:8080',
      '/mock': 'http://127.0.0.1:8080',
    },
  },
  build: { outDir: 'dist', emptyOutDir: true },
})
