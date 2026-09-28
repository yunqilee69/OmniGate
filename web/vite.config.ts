import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'

// 开发期让门户页面也由 Vite 提供（保留热更新）：Vite 的 SPA 兜底只覆盖 base
// （/manage/），所以 /portal 与 /portal/* 需要显式改写为同一个 index.html。
// 仅 dev 生效；/portal/api 不改写，交给下面的 proxy 转发到后端。
function portalDevFallback(): Plugin {
  return {
    name: 'omnigate-portal-dev-fallback',
    apply: 'serve',
    configureServer(server) {
      server.middlewares.use((req, _res, next) => {
        const url = req.url ?? ''
        if ((url === '/portal' || url.startsWith('/portal/')) && !url.startsWith('/portal/api')) {
          req.url = '/manage/index.html'
        }
        next()
      })
    },
  }
}

export default defineConfig({
  plugins: [react(), portalDevFallback()],
  base: '/manage/',
  server: {
    host: '127.0.0.1',
    port: 27778,
    proxy: {
      '/api': 'http://127.0.0.1:27777',
      '/v1': 'http://127.0.0.1:27777',
      // 只代理门户 API，门户页面本身仍由 Vite 提供以保留热更新
      '/portal/api': 'http://127.0.0.1:27777',
    },
  },
  build: { outDir: '../internal/webui/dist', emptyOutDir: true },
})
