import { describe, expect, it } from 'vitest'
import {
  buildSeatMap,
  formatCountdown,
  formatMoney,
  isCancellable,
  isFinalStatus,
  msUntil,
  paymentMode,
  selectionTotal,
  toggleSeat,
} from './logic'
import type { Availability, Seat } from './types'

describe('booking statuses', () => {
  it('stops polling only on final statuses', () => {
    expect(isFinalStatus('PENDING_PAYMENT')).toBe(false)
    for (const s of ['CONFIRMED', 'CANCELLED', 'EXPIRED', 'REFUNDED']) expect(isFinalStatus(s)).toBe(true)
  })

  it('offers cancel for unpaid and paid bookings only', () => {
    expect(isCancellable('PENDING_PAYMENT')).toBe(true)
    expect(isCancellable('CONFIRMED')).toBe(true)
    expect(isCancellable('EXPIRED')).toBe(false)
    expect(isCancellable('CANCELLED')).toBe(false)
  })
})

describe('countdown', () => {
  const now = Date.parse('2026-12-20T13:00:00Z')

  it('counts down to expires_at and never goes negative', () => {
    expect(msUntil('2026-12-20T13:10:00Z', now)).toBe(600_000)
    expect(msUntil('2026-12-20T12:59:00Z', now)).toBe(0)
    expect(msUntil('not a date', now)).toBe(0)
  })

  it('formats m:ss and h:mm:ss', () => {
    expect(formatCountdown(600_000)).toBe('10:00')
    expect(formatCountdown(65_400)).toBe('1:06') // rounds partial seconds up
    expect(formatCountdown(3_723_000)).toBe('1:02:03')
    expect(formatCountdown(-5)).toBe('0:00')
  })
})

describe('money', () => {
  it('formats integer cents', () => {
    expect(formatMoney(5000, 'USD')).toBe('$50.00')
    expect(formatMoney(123456, 'USD')).toBe('$1,234.56')
  })
})

describe('seat selection', () => {
  it('toggles seats and stops at the hold limit', () => {
    expect(toggleSeat([], 'a')).toEqual(['a'])
    expect(toggleSeat(['a', 'b'], 'a')).toEqual(['b'])
    const six = ['1', '2', '3', '4', '5', '6']
    expect(toggleSeat(six, '7')).toEqual(six)
  })
})

describe('buildSeatMap', () => {
  const layout: Seat[] = [
    { id: 'b2', row_label: 'B', seat_number: '2', seat_type: 'STANDARD' },
    { id: 'a10', row_label: 'A', seat_number: '10', seat_type: 'VIP' },
    { id: 'a2', row_label: 'A', seat_number: '2', seat_type: 'VIP' },
    { id: 'x', row_label: 'B', seat_number: '1', seat_type: 'STANDARD' },
  ]
  const availability: Availability = {
    currency: 'USD',
    seats: [
      { seat_id: 'a2', price_cents: 9000, available: true },
      { seat_id: 'a10', price_cents: 9000, available: false },
      { seat_id: 'b2', price_cents: 5000, available: true },
    ],
  }

  it('groups by row, sorts seats numerically and joins availability', () => {
    const rows = buildSeatMap(layout, availability)
    expect(rows.map((r) => r.row_label)).toEqual(['A', 'B'])
    expect(rows[0].seats.map((s) => s.id)).toEqual(['a2', 'a10'])
    expect(rows[0].seats[1]).toMatchObject({ available: false, price_cents: 9000 })
    // A seat inventory doesn't know about is shown but never selectable.
    expect(rows[1].seats[0]).toMatchObject({ id: 'x', available: false, price_cents: null })
  })

  it('shows every seat as unavailable before availability loads', () => {
    expect(buildSeatMap(layout, null).flatMap((r) => r.seats).every((s) => !s.available)).toBe(true)
  })

  it('sums the displayed prices of the selection', () => {
    expect(selectionTotal(['a2', 'b2'], availability)).toBe(14000)
    expect(selectionTotal(['a2'], null)).toBe(0)
  })
})

describe('paymentMode', () => {
  it('uses the dev button for the fake payment provider', () => {
    expect(paymentMode('fake_secret_123', '', false)).toBe('fake')
    expect(paymentMode('pi_1_secret_2', 'pk_test_x', true)).toBe('fake')
  })

  it('uses Stripe Elements only with a publishable key', () => {
    expect(paymentMode('pi_1_secret_2', 'pk_test_x', false)).toBe('stripe')
    expect(paymentMode('pi_1_secret_2', '', false)).toBe('stripe-not-configured')
  })

  it('has nothing to pay without a client secret', () => {
    expect(paymentMode(undefined, 'pk_test_x', false)).toBe('none')
    expect(paymentMode('', 'pk_test_x', false)).toBe('none')
  })
})
