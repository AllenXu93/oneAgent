import { defineConfig } from 'vite'
import { svelte } from '@sveltejs/vite-plugin-svelte'
import { VitePWA } from 'vite-plugin-pwa'

// The gateway serves the built files under /app/. Hash routing keeps the app
// to one HTML entry, so no server-side rewrite is needed.
export default defineConfig({
  base: '/app/',
  plugins: [
    svelte(),
    VitePWA({
      registerType: 'autoUpdate',
      includeAssets: ['icon.svg', 'icon-192.png', 'icon-512.png', 'apple-touch-icon.png'],
      manifest: {
        name: 'oneAgent',
        short_name: 'oneAgent',
        description: '查看和继续 agent 会话',
        theme_color: '#0b0e14',
        background_color: '#0b0e14',
        display: 'standalone',
        start_url: '/app/',
        scope: '/app/',
        icons: [
          { src: '/app/icon-192.png', sizes: '192x192', type: 'image/png', purpose: 'any' },
          { src: '/app/icon-512.png', sizes: '512x512', type: 'image/png', purpose: 'any' },
          { src: '/app/icon.svg', sizes: 'any', type: 'image/svg+xml', purpose: 'any' },
        ],
      },
      workbox: {
        globPatterns: ['**/*.{js,css,html,svg,png,woff2}'],
        navigateFallback: '/app/index.html',
        navigateFallbackDenylist: [/^\/v1\//, /^\/app\/terminal\.html/],
      },
    }),
  ],
  build: {
    rolldownOptions: {
      input: { main: 'index.html', terminal: 'terminal.html' },
    },
    outDir: '../../gateway/webdist',
    emptyOutDir: true,
  },
  server: {
    fs: { allow: ['.', '../../shared'] },
    proxy: {
      '/v1': { target: 'http://127.0.0.1:8787', ws: true },
      '/healthz': 'http://127.0.0.1:8787',
    },
  },
})
