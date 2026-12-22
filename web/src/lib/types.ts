// JSON shapes of the TicketRush REST APIs (see docs/03-api-design.md).
// IDs are UUID strings, times are UTC ISO 8601 strings, money is integer cents.

export interface Page<T> {
  items: T[]
  next_cursor: string | null
}

// ---- catalog ----

export interface EventSummary {
  id: string
  name: string
  venue_name: string
  starts_at: string
}

export interface Venue {
  id: string
  name: string
  address: string
  city: string
}

export interface EventDetail {
  id: string
  name: string
  status: string
  starts_at: string
  sales_open_at: string
  venue: Venue
}

export interface Seat {
  id: string
  row_label: string
  seat_number: string
  seat_type: string
}

export interface SeatLayout {
  seats: Seat[]
}

// ---- inventory ----

export interface SeatAvailability {
  seat_id: string
  price_cents: number
  available: boolean
}

export interface Availability {
  currency: string
  seats: SeatAvailability[]
}

export interface CreateHoldRequest {
  event_id: string
  seat_ids: string[]
}

export interface Hold {
  hold_id: string
  seat_ids: string[]
  total_cents: number
  currency: string
  expires_at: string
}

// ---- booking ----

export const BOOKING_STATUSES = [
  'PENDING_PAYMENT',
  'CONFIRMED',
  'CANCELLED',
  'EXPIRED',
  'REFUNDED',
] as const

export type BookingStatus = (typeof BOOKING_STATUSES)[number]

export interface CreatedBooking {
  booking_id: string
  status: BookingStatus
  total_cents: number
  currency: string
  expires_at: string
  /** Empty once the booking is no longer PENDING_PAYMENT. */
  client_secret?: string
}

export interface BookingItem {
  seat_id: string
  price_cents: number
}

export interface Booking {
  booking_id: string
  event_id: string
  status: BookingStatus
  items: BookingItem[]
  total_cents: number
  currency: string
  expires_at: string
  created_at: string
}

export interface CancelledBooking {
  booking_id: string
  status: BookingStatus
}

// ---- errors ----

/** Every service answers errors in this shape. */
export interface ErrorBody {
  code: string
  message: string
  details?: Record<string, unknown>
}

// ---- user service (through the gateway) ----

export interface RegisterRequest {
  username: string
  email: string
  password: string
}

export interface LoginResponse {
  access_token: string
  token_type: 'Bearer'
  /** Seconds. */
  expires_in: number
}

export interface Me {
  user_id: string
  username: string
  email: string
}
