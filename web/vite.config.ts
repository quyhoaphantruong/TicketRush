/// <reference types="vitest/config" />
import react from '@vitejs/plugin-react'
import { defineConfig, loadEnv } from 'vite'

// Every API call goes to the gateway (services/gateway), which routes it to the right
// service and checks the login token. The dev server proxies two prefixes to it, path
// unchanged:
//
//   /api/v1/...                  -> gateway /api/v1/...
//   /dev/bookings/{id}/pay       -> gateway /dev/... (only with DEV_FAKE_PAYMENTS=true)
//
// The browser only ever talks to this dev server, so nothing needs CORS headers.
//
// GATEWAY_URL defaults to the gateway's host port in docker-compose.yml. Override it in
// the shell or web/.env.local; inside compose it is http://gateway:8080. It is read here
// only, never bundled into the browser code (no VITE_ prefix).
const DEFAULT_GATEWAY_URL = 'http://localhost:8000'

export default defineConfig(({ mode }) => {
  const env = { ...loadEnv(mode, process.cwd(), ''), ...process.env }
  const target = env.GATEWAY_URL || DEFAULT_GATEWAY_URL

  return {
    plugins: [react()],
    server: {
      port: 5173,
      strictPort: true,
      proxy: {
        '/api': { target, changeOrigin: true },
        '/dev': { target, changeOrigin: true },
      },
    },
    test: {
      environment: 'node',
      include: ['src/**/*.test.ts'],
    },
  }
})
