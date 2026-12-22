import { useEffect, useMemo, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router-dom'
import { api } from '../lib/config'
import { isApiError } from '../lib/api'
import { formatDateTime, formatMoney, isCancellable, isFinalStatus, seatLabel } from '../lib/logic'
import { loadCreatedBooking } from '../lib/session'
import type { Booking, EventDetail, Seat } from '../lib/types'
import { useSession } from '../auth-context'
import ErrorMessage from '../components/ErrorMessage'
import StatusBadge from '../components/StatusBadge'

const POLL_MS = 2000

const EXPLANATIONS: Record<string, string> = {
  PENDING_PAYMENT: 'Waiting for the payment result. This page checks again every 2 seconds.',
  CONFIRMED: 'Paid. Your seats are booked. Enjoy the show!',
  CANCELLED: 'This booking was cancelled. If it was paid, a refund is on its way.',
  EXPIRED: 'The booking was not paid in time, so the seats were released.',
  REFUNDED: 'The money has been returned.',
}

export default function BookingStatusPage() {
  const { bookingId = '' } = useParams()
  const [search] = useSearchParams()
  const { userId } = useSession()
  const created = loadCreatedBooking(userId, bookingId)

  const [booking, setBooking] = useState<Booking | null>(null)
  const [event, setEvent] = useState<EventDetail | null>(null)
  const [seats, setSeats] = useState<Seat[]>([])
  const [error, setError] = useState<unknown>(null)
  const [stopped, setStopped] = useState(false)
  const [cancelling, setCancelling] = useState(false)
  const [cancelError, setCancelError] = useState<unknown>(null)
  const [pollToken, setPollToken] = useState(0)

  // Poll GET /bookings/{id} every 2s until the status is final. Errors keep polling
  // (the service may be restarting) except 404, which will not change.
  useEffect(() => {
    let cancelled = false
    let timer: ReturnType<typeof setTimeout> | undefined
    async function tick() {
      try {
        const b = await api.getBooking(bookingId)
        if (cancelled) return
        setBooking(b)
        setError(null)
        if (isFinalStatus(b.status)) {
          setStopped(true)
          return
        }
      } catch (err) {
        if (cancelled) return
        setError(err)
        if (isApiError(err) && err.status === 404) {
          setStopped(true)
          return
        }
      }
      timer = setTimeout(() => void tick(), POLL_MS)
    }
    void tick()
    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [bookingId, pollToken])

  const eventId = booking?.event_id
  useEffect(() => {
    if (!eventId) return
    let cancelled = false
    Promise.all([api.getEvent(eventId), api.getSeats(eventId)])
      .then(([ev, s]) => {
        if (cancelled) return
        setEvent(ev)
        setSeats(s.seats)
      })
      .catch(() => {
        /* labels are a nicety; fall back to seat IDs */
      })
    return () => {
      cancelled = true
    }
  }, [eventId])

  const seatsById = useMemo(() => new Map(seats.map((s) => [s.id, s])), [seats])

  async function onCancel() {
    setCancelling(true)
    setCancelError(null)
    try {
      const res = await api.cancelBooking(bookingId)
      setBooking((b) => (b ? { ...b, status: res.status } : b))
      // A paid booking goes CANCELLED now and REFUNDED later: keep watching.
      setStopped(false)
      setPollToken((n) => n + 1)
    } catch (err) {
      setCancelError(err)
    } finally {
      setCancelling(false)
    }
  }

  const redirectStatus = search.get('redirect_status') // set when Stripe redirects back here

  return (
    <section>
      <p>
        <Link to="/bookings">← My bookings</Link>
      </p>
      <h1>Booking status</h1>
      {redirectStatus === 'failed' && (
        <p className="alert alert-error" role="alert">
          Stripe reports that the payment failed. You can try again from the checkout page.
        </p>
      )}
      <ErrorMessage error={error} title={stopped ? 'Could not load the booking' : 'Still trying'} />
      {!booking && !error && <p aria-live="polite">Loading…</p>}

      {booking && (
        <div className="panel">
          <div aria-live="polite" aria-atomic="true">
            <p className="status-line">
              Status: <StatusBadge status={booking.status} />
              {!stopped && <span className="spinner" aria-hidden="true" />}
            </p>
            <p>{EXPLANATIONS[booking.status] ?? ''}</p>
          </div>
          {event && (
            <p>
              <Link to={`/events/${event.id}`}>{event.name}</Link> · {formatDateTime(event.starts_at)}
            </p>
          )}
          <table className="items">
            <caption className="visually-hidden">Seats in this booking</caption>
            <thead>
              <tr>
                <th scope="col">Seat</th>
                <th scope="col">Price</th>
              </tr>
            </thead>
            <tbody>
              {booking.items.map((it) => {
                const seat = seatsById.get(it.seat_id)
                return (
                  <tr key={it.seat_id}>
                    <td>{seat ? `${seatLabel(seat)} (${seat.seat_type})` : it.seat_id}</td>
                    <td>{formatMoney(it.price_cents, booking.currency)}</td>
                  </tr>
                )
              })}
            </tbody>
            <tfoot>
              <tr>
                <th scope="row">Total</th>
                <td>{formatMoney(booking.total_cents, booking.currency)}</td>
              </tr>
            </tfoot>
          </table>
          <p className="muted small">
            Booking <code>{booking.booking_id}</code> · created {formatDateTime(booking.created_at)}
          </p>

          <ErrorMessage error={cancelError} title="Could not cancel" />
          <div className="actions">
            {booking.status === 'PENDING_PAYMENT' && created?.client_secret && (
              <Link className="btn btn-primary" to={`/bookings/${booking.booking_id}/checkout`}>
                Go to payment
              </Link>
            )}
            {isCancellable(booking.status) && (
              <button type="button" className="btn" onClick={() => void onCancel()} disabled={cancelling}>
                {cancelling ? 'Cancelling…' : 'Cancel booking'}
              </button>
            )}
          </div>
        </div>
      )}
    </section>
  )
}
