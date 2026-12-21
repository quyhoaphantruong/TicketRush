/// <reference types="vite/client" />

interface ImportMetaEnv {
  readonly VITE_STRIPE_PUBLISHABLE_KEY?: string
  readonly VITE_DEV_FAKE_PAYMENTS?: string
  readonly VITE_CATALOG_API_BASE?: string
  readonly VITE_INVENTORY_API_BASE?: string
  readonly VITE_BOOKING_API_BASE?: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}
