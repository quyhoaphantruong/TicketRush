import { describe, expect, it, vi } from 'vitest'
import { ApiError, createApiClient, errorMessage, toApiError } from './api'

const USER = '11111111-1111-4111-8111-111111111111'

function jsonResponse(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  })
}

function client(fetchFn: typeof fetch) {
  return createApiClient({
    catalogBase: '/catalog-api',
    inventoryBase: '/inventory-api',
    bookingBase: '/booking-api',
    getUserId: () => USER,
    fetchFn,
  })
}

function lastCall(fetchFn: ReturnType<typeof vi.fn>) {
  const [url, init] = fetchFn.mock.calls.at(-1) as [string, RequestInit]
  return { url, init, headers: init.headers as Record<string, string> }
}

describe('api client', () => {
  it('routes catalog and inventory reads to their own prefix, without X-User-ID', async () => {
    const fetchFn = vi.fn(async () => jsonResponse(200, { items: [], next_cursor: null }))
    const api = client(fetchFn)

    await api.listEvents(20, 'abc')
    expect(lastCall(fetchFn).url).toBe('/catalog-api/api/v1/events?limit=20&cursor=abc')
    expect(lastCall(fetchFn).headers['X-User-ID']).toBeUndefined()

    await api.getAvailability('e1')
    expect(lastCall(fetchFn).url).toBe('/inventory-api/api/v1/events/e1/availability')
  })

  it('sends X-User-ID, Idempotency-Key and the JSON body when creating a hold', async () => {
    const hold = { hold_id: 'h1', seat_ids: ['s1'], total_cents: 5000, currency: 'USD', expires_at: '2026-12-20T13:10:00Z' }
    const fetchFn = vi.fn(async () => jsonResponse(201, hold))
    const res = await client(fetchFn).createHold({ event_id: 'e1', seat_ids: ['s1'] }, 'key-1')

    expect(res).toEqual(hold)
    const { url, init, headers } = lastCall(fetchFn)
    expect(url).toBe('/inventory-api/api/v1/holds')
    expect(init.method).toBe('POST')
    expect(headers['X-User-ID']).toBe(USER)
    expect(headers['Idempotency-Key']).toBe('key-1')
    expect(headers['Content-Type']).toBe('application/json')
    expect(JSON.parse(init.body as string)).toEqual({ event_id: 'e1', seat_ids: ['s1'] })
  })

  it('sends only hold_id when creating a booking (prices are the server’s job)', async () => {
    const fetchFn = vi.fn(async () => jsonResponse(201, { booking_id: 'b1', status: 'PENDING_PAYMENT' }))
    await client(fetchFn).createBooking('h1', 'key-2')
    const { url, init, headers } = lastCall(fetchFn)
    expect(url).toBe('/booking-api/api/v1/bookings')
    expect(JSON.parse(init.body as string)).toEqual({ hold_id: 'h1' })
    expect(headers['Idempotency-Key']).toBe('key-2')
  })

  it('builds the booking query string and skips empty filters', async () => {
    const fetchFn = vi.fn(async () => jsonResponse(200, { items: [], next_cursor: null }))
    const api = client(fetchFn)
    await api.listBookings({ limit: 5, eventId: 'e1' })
    expect(lastCall(fetchFn).url).toBe('/booking-api/api/v1/bookings?limit=5&event_id=e1')
    await api.listBookings()
    expect(lastCall(fetchFn).url).toBe('/booking-api/api/v1/bookings')
  })

  it('calls the dev pay endpoint outside /api/v1', async () => {
    const fetchFn = vi.fn(async () => jsonResponse(200, { booking_id: 'b1', status: 'CONFIRMED' }))
    await client(fetchFn).devPayBooking('b1')
    expect(lastCall(fetchFn).url).toBe('/booking-api/dev/bookings/b1/pay')
  })

  it('treats 204 as success with no body', async () => {
    const fetchFn = vi.fn(async () => new Response(null, { status: 204 }))
    await expect(client(fetchFn).releaseHold('h1')).resolves.toBeUndefined()
    expect(lastCall(fetchFn).init.method).toBe('DELETE')
  })

  it('turns the shared error body into an ApiError with code and details', async () => {
    const fetchFn = vi.fn(async () =>
      jsonResponse(409, { code: 'SEAT_TAKEN', message: 'Some seats are no longer available', details: { seat_ids: ['s2'] } }),
    )
    const err = await client(fetchFn)
      .createHold({ event_id: 'e1', seat_ids: ['s1', 's2'] }, 'k')
      .catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status: 409, code: 'SEAT_TAKEN', details: { seat_ids: ['s2'] } })
    expect(errorMessage(err)).toBe('Some seats are no longer available (SEAT_TAKEN)')
  })

  it('reports a network failure as status 0', async () => {
    const fetchFn = vi.fn(async () => {
      throw new TypeError('Failed to fetch')
    })
    await expect(client(fetchFn).getBooking('b1')).rejects.toMatchObject({ status: 0, code: 'NETWORK_ERROR' })
  })
})

describe('toApiError', () => {
  it('explains a bare 5xx from the proxy and reads Retry-After', () => {
    const err = toApiError('booking', 503, undefined, '2')
    expect(err.code).toBe('HTTP_503')
    expect(err.message).toMatch(/booking service/)
    expect(err.retryAfter).toBe(2)
  })

  it('ignores a non-numeric Retry-After', () => {
    expect(toApiError('booking', 503, undefined, 'soon').retryAfter).toBeUndefined()
  })
})
