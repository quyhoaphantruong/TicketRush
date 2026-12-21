// Pure helpers, kept free of React and fetch so they are easy to unit test.
import type { Availability, BookingStatus, Seat } from './types'

/** Statuses after which GET /bookings/{id} never changes again (stop polling). */
export const FINAL_STATUSES: ReadonlySet<BookingStatus> = new Set([
  'CONFIRMED',
  'CANCELLED',
  'EXPIRED',
  'REFUNDED',
])

export function isFinalStatus(status: string): boolean {
  return FINAL_STATUSES.has(status as BookingStatus)
}

/** Only an unpaid or paid booking can be cancelled (expired ones answer NOT_CANCELLABLE). */
export function isCancellable(status: string): boolean {
  return status === 'PENDING_PAYMENT' || status === 'CONFIRMED'
}

export function formatMoney(cents: number, currency: string): string {
  try {
    return new Intl.NumberFormat('en-US', { style: 'currency', currency }).format(cents / 100)
  } catch {
    return `${(cents / 100).toFixed(2)} ${currency}`
  }
}

export function formatDateTime(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
}

/** Milliseconds left until `expiresAt`, never negative. */
export function msUntil(expiresAt: string, now: number): number {
  const t = Date.parse(expiresAt)
  if (Number.isNaN(t)) return 0
  return Math.max(0, t - now)
}

/** "9:05" for 545s; "1:02:03" past an hour. */
export function formatCountdown(ms: number): string {
  const total = Math.max(0, Math.ceil(ms / 1000))
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  const ss = String(s).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
}

export const MAX_SEATS_PER_HOLD = 6

/** Adds or removes a seat; refuses to go past the hold limit. */
export function toggleSeat(selected: readonly string[], seatId: string, max = MAX_SEATS_PER_HOLD): string[] {
  if (selected.includes(seatId)) return selected.filter((id) => id !== seatId)
  if (selected.length >= max) return [...selected]
  return [...selected, seatId]
}

export interface SeatView extends Seat {
  /** Unknown to inventory: shown, but not selectable. */
  price_cents: number | null
  available: boolean
}

export interface SeatRow {
  row_label: string
  seats: SeatView[]
}

function compareSeatNumber(a: string, b: string): number {
  const na = Number.parseInt(a, 10)
  const nb = Number.parseInt(b, 10)
  if (!Number.isNaN(na) && !Number.isNaN(nb) && na !== nb) return na - nb
  return a.localeCompare(b)
}

/** Joins catalog's fixed layout with inventory's live availability, grouped into sorted rows. */
export function buildSeatMap(layout: readonly Seat[], availability: Availability | null): SeatRow[] {
  const byId = new Map(availability?.seats.map((s) => [s.seat_id, s]) ?? [])
  const rows = new Map<string, SeatView[]>()
  for (const seat of layout) {
    const a = byId.get(seat.id)
    const view: SeatView = { ...seat, price_cents: a?.price_cents ?? null, available: a?.available ?? false }
    const row = rows.get(seat.row_label)
    if (row) row.push(view)
    else rows.set(seat.row_label, [view])
  }
  return [...rows.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([row_label, seats]) => ({ row_label, seats: seats.sort((x, y) => compareSeatNumber(x.seat_number, y.seat_number)) }))
}

export function seatLabel(seat: Pick<Seat, 'row_label' | 'seat_number'>): string {
  return `${seat.row_label}${seat.seat_number}`
}

/** Sum of the prices inventory shows for the selected seats (the server's total is what counts). */
export function selectionTotal(selected: readonly string[], availability: Availability | null): number {
  if (!availability) return 0
  const prices = new Map(availability.seats.map((s) => [s.seat_id, s.price_cents]))
  return selected.reduce((sum, id) => sum + (prices.get(id) ?? 0), 0)
}

export type PaymentMode = 'stripe' | 'fake' | 'stripe-not-configured' | 'none'

/**
 * How the checkout page can collect the money:
 * - 'fake': booking runs with DEV_FAKE_PAYMENTS (its client secrets start with "fake_"),
 *   or VITE_DEV_FAKE_PAYMENTS=true: show the dev "simulate payment" button.
 * - 'stripe': a real Stripe client secret and a publishable key: show Stripe Elements.
 * - 'stripe-not-configured': a real secret but no publishable key.
 * - 'none': no client secret (the booking is no longer PENDING_PAYMENT).
 */
export function paymentMode(clientSecret: string | undefined, publishableKey: string, devFlag: boolean): PaymentMode {
  if (!clientSecret) return devFlag ? 'fake' : 'none'
  if (devFlag || clientSecret.startsWith('fake_')) return 'fake'
  return publishableKey ? 'stripe' : 'stripe-not-configured'
}
