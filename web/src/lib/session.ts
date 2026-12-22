// The browser keeps what the APIs don't let it read back:
// - a hold (there is no GET /holds), so a reload keeps the countdown and the "release" button;
// - a created booking's client_secret (GET /bookings/{id} doesn't return it).
// sessionStorage: per tab, gone when the tab closes. Keyed by user, so another account starts clean.
import type { CreatedBooking, Hold } from './types'

export interface StoredHold extends Hold {
  event_id: string
  /** Reused if "continue to payment" is retried, so a retry never makes a second booking. */
  booking_key: string
}

function holdKey(userId: string, eventId: string) {
  return `ticketrush.hold.${userId}.${eventId}`
}
function bookingKey(userId: string, bookingId: string) {
  return `ticketrush.booking.${userId}.${bookingId}`
}

function read<T>(key: string): T | null {
  try {
    const raw = sessionStorage.getItem(key)
    return raw ? (JSON.parse(raw) as T) : null
  } catch {
    return null
  }
}

export function saveHold(userId: string, hold: StoredHold) {
  sessionStorage.setItem(holdKey(userId, hold.event_id), JSON.stringify(hold))
}

/** The stored hold, unless it has already expired. */
export function loadHold(userId: string, eventId: string, now = Date.now()): StoredHold | null {
  const hold = read<StoredHold>(holdKey(userId, eventId))
  if (!hold) return null
  if (Date.parse(hold.expires_at) <= now) {
    clearHold(userId, eventId)
    return null
  }
  return hold
}

export function clearHold(userId: string, eventId: string) {
  sessionStorage.removeItem(holdKey(userId, eventId))
}

export interface StoredBooking extends CreatedBooking {
  event_id: string
  seat_labels: string[]
}

export function saveCreatedBooking(userId: string, b: StoredBooking) {
  sessionStorage.setItem(bookingKey(userId, b.booking_id), JSON.stringify(b))
}

export function loadCreatedBooking(userId: string, bookingId: string): StoredBooking | null {
  return read<StoredBooking>(bookingKey(userId, bookingId))
}
