import { createApiClient } from './api'
import { loadSession, notifyUnauthorized } from './auth'

const env = import.meta.env

/** Stripe publishable key (pk_test_...). Empty means Stripe is not configured. */
export const stripePublishableKey: string = (env.VITE_STRIPE_PUBLISHABLE_KEY ?? '').trim()

/** Force the dev "simulate payment" button on (it also shows for fake client secrets). */
export const devFakePayments: boolean = env.VITE_DEV_FAKE_PAYMENTS === 'true'

export const api = createApiClient({
  // Same origin by default: the Vite dev server proxies /api and /dev to the gateway.
  base: env.VITE_API_BASE ?? '',
  // Read on every request, so login and logout take effect at once.
  getToken: () => loadSession()?.token ?? null,
  onUnauthorized: notifyUnauthorized,
})
