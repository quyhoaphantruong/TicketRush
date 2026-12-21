import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { api } from '../lib/config'
import { errorMessage } from '../lib/api'
import { formatDateTime, formatMoney, isCancellable } from '../lib/logic'
import type { Booking, Page } from '../lib/types'
import ErrorMessage from '../components/ErrorMessage'
import StatusBadge from '../components/StatusBadge'

export default function MyBookingsPage() {
  const [bookings, setBookings] = useState<Booking[]>([])
  const [cursor, setCursor] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<unknown>(null)
  const [eventNames, setEventNames] = useState<Record<string, string>>({})
  const [rowErrors, setRowErrors] = useState<Record<string, string>>({})
  const [cancelling, setCancelling] = useState<string | null>(null)

  function apply(page: Page<Booking>, append: boolean) {
    setBookings((prev) => (append ? [...prev, ...page.items] : page.items))
    setCursor(page.next_cursor)
  }

  useEffect(() => {
    let cancelled = false
    api
      .listBookings({ limit: 20 })
      .then((page) => !cancelled && apply(page, false))
      .catch((err: unknown) => !cancelled && setError(err))
      .finally(() => !cancelled && setLoading(false))
    return () => {
      cancelled = true
    }
  }, [])

  async function loadMore(after: string) {
    setLoading(true)
    setError(null)
    try {
      apply(await api.listBookings({ limit: 20, cursor: after }), true)
    } catch (err) {
      setError(err)
    } finally {
      setLoading(false)
    }
  }

  // Event names for the list: one catalog call per event we haven't named yet.
  useEffect(() => {
    const missing = [...new Set(bookings.map((b) => b.event_id))].filter((id) => !(id in eventNames))
    if (missing.length === 0) return
    let cancelled = false
    void Promise.all(
      missing.map((id) =>
        api.getEvent(id).then(
          (ev) => [id, ev.name] as const,
          () => [id, 'Unknown event'] as const,
        ),
      ),
    ).then((pairs) => !cancelled && setEventNames((prev) => ({ ...prev, ...Object.fromEntries(pairs) })))
    return () => {
      cancelled = true
    }
  }, [bookings, eventNames])

  async function onCancel(id: string) {
    setCancelling(id)
    setRowErrors((prev) => {
      const next = { ...prev }
      delete next[id]
      return next
    })
    try {
      const res = await api.cancelBooking(id)
      setBookings((prev) => prev.map((b) => (b.booking_id === id ? { ...b, status: res.status } : b)))
    } catch (err) {
      setRowErrors((prev) => ({ ...prev, [id]: errorMessage(err) }))
    } finally {
      setCancelling(null)
    }
  }

  return (
    <section>
      <h1>My bookings</h1>
      <ErrorMessage error={error} title="Could not load your bookings" />
      {!loading && !error && bookings.length === 0 && (
        <p>
          No bookings for this user yet. <Link to="/">Find an event</Link>.
        </p>
      )}
      {bookings.length > 0 && (
        <table className="bookings">
          <thead>
            <tr>
              <th scope="col">Event</th>
              <th scope="col">Booked</th>
              <th scope="col">Seats</th>
              <th scope="col">Total</th>
              <th scope="col">Status</th>
              <th scope="col">
                <span className="visually-hidden">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {bookings.map((b) => (
              <tr key={b.booking_id}>
                <td>
                  <Link to={`/bookings/${b.booking_id}`}>{eventNames[b.event_id] ?? 'Booking'}</Link>
                </td>
                <td>{formatDateTime(b.created_at)}</td>
                <td>{b.items.length}</td>
                <td>{formatMoney(b.total_cents, b.currency)}</td>
                <td>
                  <StatusBadge status={b.status} />
                </td>
                <td>
                  {isCancellable(b.status) && (
                    <button
                      type="button"
                      className="btn btn-small"
                      onClick={() => void onCancel(b.booking_id)}
                      disabled={cancelling === b.booking_id}
                      aria-label={`Cancel booking for ${eventNames[b.event_id] ?? 'this event'}, ${formatDateTime(b.created_at)}`}
                    >
                      {cancelling === b.booking_id ? 'Cancelling…' : 'Cancel'}
                    </button>
                  )}
                  {rowErrors[b.booking_id] && (
                    <span className="row-error" role="alert">
                      {rowErrors[b.booking_id]}
                    </span>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {loading && <p aria-live="polite">Loading…</p>}
      {cursor && !loading && (
        <button type="button" className="btn" onClick={() => void loadMore(cursor)}>
          Load more
        </button>
      )}
    </section>
  )
}
