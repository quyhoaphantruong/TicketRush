/// <reference types="vitest/config" />
import react from '@vitejs/plugin-react'
import { defineConfig, loadEnv } from 'vite'

// There is no API gateway yet (Phase 3+), so the dev server proxies each service itself.
// catalog and inventory both serve /api/v1/events/..., so every service gets its own
// prefix, which the proxy strips again:
//
//   /catalog-api/api/v1/events          -> catalog   /api/v1/events
//   /inventory-api/api/v1/holds         -> inventory /api/v1/holds
//   /booking-api/api/v1/bookings        -> booking   /api/v1/bookings
//   /booking-api/dev/bookings/{id}/pay  -> booking   /dev/bookings/{id}/pay (DEV_FAKE_PAYMENTS only)
//
// Targets default to the host ports in docker-compose.yml. Override them with
// CATALOG_URL / INVENTORY_URL / BOOKING_URL (shell env or web/.env.local); inside
// docker compose they point at the service names. They are read here only, never
// bundled into the browser code (no VITE_ prefix).
const defaults = {
  CATALOG_URL: 'http://localhost:8081',
  INVENTORY_URL: 'http://localhost:8080',
  BOOKING_URL: 'http://localhost:8082',
} as const

function proxyTo(target: string, prefix: string) {
  return {
    target,
    changeOrigin: true,
    rewrite: (path: string) => path.slice(prefix.length) || '/',
  }
}

export default defineConfig(({ mode }) => {
  const env = { ...loadEnv(mode, process.cwd(), ''), ...process.env }
  const target = (name: keyof typeof defaults) => env[name] || defaults[name]

  return {
    plugins: [react()],
    server: {
      port: 5173,
      strictPort: true,
      proxy: {
        '/catalog-api': proxyTo(target('CATALOG_URL'), '/catalog-api'),
        '/inventory-api': proxyTo(target('INVENTORY_URL'), '/inventory-api'),
        '/booking-api': proxyTo(target('BOOKING_URL'), '/booking-api'),
      },
    },
    test: {
      environment: 'node',
      include: ['src/**/*.test.ts'],
    },
  }
})
