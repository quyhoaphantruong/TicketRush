import { createApiClient } from './api'
import { loadUserId } from './user'

const env = import.meta.env

/** Stripe publishable key (pk_test_...). Empty means Stripe is not configured. */
export const stripePublishableKey: string = (env.VITE_STRIPE_PUBLISHABLE_KEY ?? '').trim()

/** Force the dev "simulate payment" button on (it also shows for fake client secrets). */
export const devFakePayments: boolean = env.VITE_DEV_FAKE_PAYMENTS === 'true'

export const api = createApiClient({
  catalogBase: env.VITE_CATALOG_API_BASE || '/catalog-api',
  inventoryBase: env.VITE_INVENTORY_API_BASE || '/inventory-api',
  bookingBase: env.VITE_BOOKING_API_BASE || '/booking-api',
  // Read on every request, so "switch user" takes effect at once.
  getUserId: () => loadUserId(),
})
